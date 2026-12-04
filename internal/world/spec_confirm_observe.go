package world

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"codenerd/internal/specs"
	"codenerd/internal/tools"
	"codenerd/internal/types"
	"codenerd/internal/workspace"
	"codenerd/internal/world/codemodel"
)

type specConfirmationSource struct{ ref, file, fingerprint string }

type specConfirmationPair struct{ section, code specConfirmationSource }

type specConfirmationRead struct{ path, digest string }

type specConfirmationObservation struct {
	section specConfirmationRead
	code    map[string]specConfirmationRead
}

func (pair specConfirmationPair) observe(ctx context.Context, root string, index *StructureIndex) (specConfirmationObservation, error) {
	elements, _, _, stats, err := index.SpecSnapshot(ctx, nil)
	if err != nil {
		return specConfirmationObservation{}, err
	}
	if len(stats.Deficits) > 0 {
		return specConfirmationObservation{}, fmt.Errorf("unobserved code path %q", stats.Deficits[0].Path)
	}
	if file := index.files[pair.code.file]; file == nil || !file.parsed {
		return specConfirmationObservation{}, fmt.Errorf("missing or malformed code source %q", pair.code.file)
	}
	if !slices.ContainsFunc(elements, func(element specs.Element) bool {
		return element.Ref == pair.code.ref && element.File == pair.code.file && element.Fingerprint == pair.code.fingerprint
	}) {
		return specConfirmationObservation{}, fmt.Errorf("the named code element %q no longer matches its measured source", pair.code.ref)
	}

	doc, found, err := readSpecConfirmationDoc(ctx, root, pair.section.file)
	if err != nil {
		return specConfirmationObservation{}, err
	}
	if !slices.ContainsFunc(doc.Sections, func(section specs.Section) bool {
		return section.Ref == pair.section.ref && section.Fingerprint == pair.section.fingerprint
	}) {
		return specConfirmationObservation{}, fmt.Errorf("the named section %q no longer matches its measured source", pair.section.ref)
	}
	code := make(map[string]specConfirmationRead, len(index.files))
	for canonical, f := range index.files {
		code[canonical] = specConfirmationRead{path: f.sourcePath, digest: fingerprintDigest(f.fingerprint)}
	}
	return specConfirmationObservation{section: found, code: code}, nil
}

// The ordinary index's walk and parser still decide admission, raw digests
// and refs. Its walk is confined to the selected file or that file's parent
// directory, where Go/script declaration keys can become ambiguous.
func scopedSpecConfirmationIndex(ctx context.Context, root string, source specConfirmationSource) *StructureIndex {
	index := NewStructureIndex(root)
	index.forceContentRead = true
	index.walkDir = func(_ string, visit fs.WalkDirFunc) error {
		path, err := confirmationLexicalPath(ctx, root, source.file)
		if err != nil {
			return err
		}
		lang := codemodel.LanguageOf(source.file)
		if dirRefs(lang) && source.ref != source.file+":"+codemodel.HeaderKey {
			dir := filepath.Dir(path)
			entries, err := os.ReadDir(dir)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if !entry.IsDir() {
					if err := visitConfirmationFile(ctx, root, filepath.Join(dir, entry.Name()), entry, visit); err != nil {
						return err
					}
				}
			}
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		return visitConfirmationFile(ctx, root, path, fs.FileInfoToDirEntry(info), visit)
	}
	return index
}

// A bounded reviewer must never try to read pipes or devices as source.
func visitConfirmationFile(ctx context.Context, root, path string, entry fs.DirEntry, visit fs.WalkDirFunc) error {
	canonical := types.CanonicalPath(root, path)
	if codemodel.LanguageOf(canonical) == "" || tools.IsSecretPath(canonical) {
		return nil
	}
	if entry.Type().IsRegular() {
		return visit(path, entry, nil)
	}
	if entry.Type()&fs.ModeSymlink != 0 {
		if codemodel.NamedDeclarationByteLimit(codemodel.LanguageOf(canonical)) > 0 {
			return nil
		}
		resolved, err := tools.ResolveWorkspacePath(ctx, root, path)
		if err != nil || tools.IsSecretPath(types.CanonicalPath(root, resolved)) {
			return nil
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if info.Mode().IsRegular() {
			return visit(path, entry, nil)
		}
	}
	return fmt.Errorf("code source %q is not a regular file", canonical)
}

func readSpecConfirmationDoc(ctx context.Context, root, file string) (*specs.DocScan, specConfirmationRead, error) {
	path, err := confirmationLexicalPath(ctx, root, file)
	if err != nil {
		return nil, specConfirmationRead{}, err
	}
	resolved, err := tools.ResolveWorkspacePath(ctx, root, path)
	if err != nil {
		return nil, specConfirmationRead{}, err
	}
	target := types.CanonicalPath(root, resolved)
	if tools.IsSecretPath(file) || tools.IsSecretPath(target) || !codemodel.IsMarkdownPath(file) {
		return nil, specConfirmationRead{}, fmt.Errorf("unavailable spec document %q", file)
	}
	membership, err := workspace.For(root)
	if err != nil {
		return nil, specConfirmationRead{}, err
	}
	for _, candidate := range []string{path, resolved} {
		admitted, err := membership.Admit(candidate, false)
		if err != nil {
			return nil, specConfirmationRead{}, err
		}
		if !admitted {
			return nil, specConfirmationRead{}, fmt.Errorf("excluded spec document %q", file)
		}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, specConfirmationRead{}, err
	}
	if !info.Mode().IsRegular() {
		return nil, specConfirmationRead{}, fmt.Errorf("spec document %q is not a regular file", file)
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, specConfirmationRead{}, err
	}
	return specs.ScanDoc(file, string(data), specs.CodeLexer(nil)), specConfirmationRead{path: resolved, digest: contentDigest(data)}, nil
}

func confirmationLexicalPath(ctx context.Context, root, file string) (string, error) {
	filePath := filepath.FromSlash(file)
	if !filepath.IsLocal(filePath) || strings.Contains(file, "\\") || filepath.ToSlash(filepath.Clean(filePath)) != file {
		return "", fmt.Errorf("invalid measured source path %q", file)
	}
	path := filepath.Join(root, filePath)
	parent := filepath.Dir(path)
	resolved, err := tools.ResolveWorkspacePath(ctx, root, parent)
	if err != nil {
		return "", err
	}
	if !sameConfirmationPath(parent, resolved) {
		return "", fmt.Errorf("the measured source directory for %q is now aliased", file)
	}
	return path, nil
}

func sameConfirmationPath(left, right string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(left, right)
	}
	return left == right
}
