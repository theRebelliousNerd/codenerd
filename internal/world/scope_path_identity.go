package world

import (
	"os"
	"path/filepath"
	"strings"

	"codenerd/internal/tools"
	"codenerd/internal/types"
)

// scopePathIdentity retains the caller's root for lexical and virtual paths.
// The physical root is used only when the lexical label would be outside.
type scopePathIdentity struct {
	projectRoot  string
	physicalRoot string
}

func newScopePathIdentity(root string) scopePathIdentity {
	paths := scopePathIdentity{projectRoot: root}
	if root != "" {
		paths.physicalRoot = nativeScopeRoot(root)
		if paths.physicalRoot == "" {
			paths.physicalRoot, _ = tools.CanonicalWorkspaceRoot(root)
		}
	}
	return paths
}

// relativePath preserves the legacy parser convention for outside paths and
// applies physical recognition only when the absolute input actually exists.
func (p scopePathIdentity) relativePath(path string) string {
	rel, err := filepath.Rel(p.projectRoot, path)
	if err == nil && staysUnderRoot(rel) {
		return filepath.ToSlash(rel)
	}
	// A physical root spelling can contain a lexical file link. Preserve
	// that registered filename before considering aliases from outside.
	if p.physicalRoot != "" && filepath.IsAbs(path) {
		if physical, err := filepath.Rel(p.physicalRoot, path); err == nil && staysUnderRoot(physical) {
			if _, err := os.Stat(path); err == nil {
				return filepath.ToSlash(physical)
			}
		}
	}
	if physical, ok := p.existingPhysicalRelativePath(path); ok {
		return physical
	}
	if err != nil {
		// The input can already be relative to this workspace. Format an
		// existing source label without changing virtual path spellings.
		slashed := filepath.ToSlash(path)
		if slashed != path && p.physicalRoot != "" && filepath.IsLocal(path) {
			if info, statErr := os.Stat(filepath.Join(p.physicalRoot, path)); statErr == nil && info.Mode().IsRegular() {
				return slashed
			}
		}
		return path
	}
	return filepath.ToSlash(rel)
}

// canonicalPath preserves the world convention for outside paths and accepts
// the physical spelling of a known workspace root even for virtual files.
func (p scopePathIdentity) canonicalPath(path string) string {
	canonical := types.CanonicalPath(p.projectRoot, path)
	if p.physicalRoot == "" || !filepath.IsAbs(canonical) {
		return canonical
	}
	if relative := types.CanonicalPath(p.physicalRoot, path); !filepath.IsAbs(relative) {
		return relative
	}
	if physical, ok := p.existingPhysicalRelativePath(path); ok {
		return physical
	}
	return canonical
}

func (p scopePathIdentity) existingPhysicalRelativePath(path string) (string, bool) {
	if p.physicalRoot == "" || !filepath.IsAbs(path) {
		return "", false
	}
	physical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	relative, err := filepath.Rel(p.physicalRoot, physical)
	return filepath.ToSlash(relative), err == nil && staysUnderRoot(relative)
}

func staysUnderRoot(relative string) bool {
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}
