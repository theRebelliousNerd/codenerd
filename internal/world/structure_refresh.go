package world

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"codenerd/internal/logging"
	"codenerd/internal/tools"
	"codenerd/internal/types"
	"codenerd/internal/workspace"
	"codenerd/internal/world/codemodel"

	"golang.org/x/mod/modfile"
)

// =============================================================================
// STRUCTURE INDEX REFRESH AND ITS OBSERVATION RECORD
// =============================================================================
// A refresh is an observation of the tree, and an observation can fail: a
// directory that cannot be listed, a file that cannot be stat'ed or read. A
// failed observation is not evidence that the file is gone. Before 2026-10-27
// the walk skipped those paths and then deleted every entry it had not seen,
// so an unreadable caller directory made callers_of answer "no call site
// anywhere" and let delete_element remove a used declaration
// (Docs/audits/structure-coverage-and-refactor-preconditions.md, S1).
//
// Now each such path is a deficit. The entries it covers stay as they were
// last observed, and every answer carries the deficits that intersect its
// domain, so no consumer can read an inability to observe as absence.
// Membership exclusions, secret paths and files that are genuinely gone are
// still removed: those are observations, not failures.

// StructDeficit is one path the last refresh, or a query's own read, could
// not observe. Reason names the failure, never the file's contents.
type StructDeficit struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// StructureStats describes the index after a refresh.
type StructureStats struct {
	Files int `json:"files"`
	// SourceBytes is the byte length of the sources the index holds: the
	// material a whole-index query is answered over.
	SourceBytes  int64         `json:"source_bytes"`
	Symbols      int           `json:"symbols"`
	Calls        int           `json:"calls"`
	Reparsed     int           `json:"reparsed"`
	Broken       int           `json:"broken"`
	RefreshTook  time.Duration `json:"-"`
	RefreshTookS string        `json:"refresh_took"`
	// Generation is the index state the answer was computed from.
	Generation uint64 `json:"generation"`
	// Deficits are the paths inside the answer's domain that could not be
	// observed. An answer with deficits establishes no absence.
	Deficits []StructDeficit `json:"deficits,omitempty"`
}

// Line renders the stats as the footer every structural answer carries.
func (s StructureStats) Line() string {
	line := fmt.Sprintf("%d files, %d declarations, %d call sites; %d reparsed for this answer (%s); generation %d",
		s.Files, s.Symbols, s.Calls, s.Reparsed, s.RefreshTookS, s.Generation)
	if s.Broken > 0 {
		line += fmt.Sprintf("; %d files do not parse (get_elements shows their errors)", s.Broken)
	}
	return line
}

// scoped keeps the deficits that intersect a path-scoped query's domain: a
// deficit inside the target, or one on a directory holding it. A local
// question stays answerable while an unrelated directory is unreadable.
func (s StructureStats) scoped(target string) StructureStats {
	if target == "" || len(s.Deficits) == 0 {
		return s
	}
	var kept []StructDeficit
	for _, d := range s.Deficits {
		if pathWithin(d.Path, target) || pathWithin(target, d.Path) {
			kept = append(kept, d)
		}
	}
	s.Deficits = kept
	return s
}

// pathWithin reports whether path is dir or lies under it. The empty path is
// the workspace root.
func pathWithin(path, dir string) bool {
	dir = strings.Trim(dir, "/")
	path = strings.Trim(path, "/")
	return dir == "" || dir == "." || path == dir || strings.HasPrefix(path, dir+"/")
}

// Refresh and later query reads observe independent filesystem revisions.
var structRefreshReadFile = os.ReadFile
var structReadFile = os.ReadFile

// contentDigest is the content identity the index and the edit tools share:
// the hex SHA-256 of the raw file bytes, the hash calculateHash computes.
func contentDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// fingerprintDigest is the content hash a stored fingerprint carries, ""
// when the entry was indexed without a trustworthy stamp.
func fingerprintDigest(fp string) string {
	st, ok := parseContentFingerprint(fp)
	if !ok {
		return ""
	}
	return st.hash
}

// ioReason is a failure without the host path the error embeds: the
// operation and the system's reason.
func ioReason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Op + ": " + pe.Err.Error()
	}
	return err.Error()
}

// deficitSet collects one observation's deficits by canonical path.
type deficitSet map[string]string

func (d deficitSet) add(path, reason string) {
	if _, ok := d[path]; !ok {
		d[path] = reason
	}
}

// covers reports whether an indexed file lies in a path the observation
// could not see, and so must be kept as it was last observed.
func (d deficitSet) covers(canonical string) bool {
	for path := range d {
		if pathWithin(canonical, path) {
			return true
		}
	}
	return false
}

func (d deficitSet) list() []StructDeficit {
	out := make([]StructDeficit, 0, len(d))
	for path, reason := range d {
		out = append(out, StructDeficit{Path: path, Reason: reason})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func sameDeficits(a, b []StructDeficit) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Refresh brings the index up to date with the tree. Caller holds no lock.
func (s *StructureIndex) Refresh(ctx context.Context) (StructureStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshLocked(ctx)
}

func (s *StructureIndex) refreshLocked(ctx context.Context) (StructureStats, error) {
	started := time.Now()
	type candidate struct {
		fsPath, modelPath, canonical string
		stamp                        contentStamp
		previousHash                 string
		importsChanged               bool
	}
	var stale []candidate
	seen := make(map[string]struct{}, len(s.files))
	deficits := make(deficitSet)
	secretFiles := make(map[string]int)
	var generations dirGenSnapshot
	var importCheck codemodel.ECMAScriptImportCheck
	now := time.Now().UnixNano()

	mem, err := workspace.For(s.root)
	if err != nil {
		return StructureStats{}, err
	}
	if err := mem.Refresh(); err != nil {
		return StructureStats{}, err
	}

	readConfig := tools.CodeDOMModuleConfigReader(ctx, s.root, mem)
	walkDir := s.walkDir
	if walkDir == nil {
		walkDir = filepath.WalkDir
	}
	err = walkDir(s.root, func(path string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if d == nil || path == s.root {
				return fmt.Errorf("structure index cannot read the workspace root: %w", walkErr)
			}
			// WalkDir reports a directory it could not list after admitting
			// it. Its entries were not observed; they are a deficit, not gone.
			member, admErr := mem.Admit(path, d.IsDir())
			if errors.Is(admErr, fs.SkipDir) {
				return nil
			}
			if admErr != nil {
				return admErr
			}
			canonical := types.CanonicalPath(s.root, path)
			if member && !tools.IsSecretPath(canonical) {
				deficits.add(canonical, "directory not listed: "+ioReason(walkErr))
			}
			return nil
		}
		name := d.Name()
		member, admErr := mem.Admit(path, d.IsDir())
		if admErr != nil {
			return admErr
		}
		if !member {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if codemodel.LanguageOf(name) == "" {
			return nil
		}
		canonical := types.CanonicalPath(s.root, path)
		// A secret file (execution.secret_paths) is never parsed: its
		// signatures, doc lines and literals would reach the model through
		// find_symbol, package_outline and find_text as surely as a read.
		if tools.IsSecretPath(canonical) {
			secretFiles[codemodel.LanguageOf(name)]++
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				deficits.add(canonical, "stat failed: "+ioReason(err))
			}
			return nil
		}
		fsPath := path
		if info.Mode()&fs.ModeSymlink != 0 {
			if codemodel.NamedDeclarationByteLimit(codemodel.LanguageOf(name)) > 0 {
				return nil
			}
			// WalkDir admits the link by its workspace path, but DirEntry.Info
			// reports link metadata while parsing follows the link. Resolve and
			// gate the target before reading so the cache stamp describes the
			// bytes we index without opening a path outside workspace membership.
			resolved, resolveErr := tools.ResolveWorkspacePath(ctx, s.root, path)
			if resolveErr != nil {
				return nil
			}
			targetCanonical := types.CanonicalPath(s.root, resolved)
			if tools.IsSecretPath(targetCanonical) {
				secretFiles[codemodel.LanguageOf(name)]++
				return nil
			}
			targetMember, admitErr := mem.Admit(resolved, false)
			if admitErr != nil {
				return admitErr
			}
			if !targetMember {
				return nil
			}
			targetInfo, statErr := os.Stat(resolved)
			if statErr != nil {
				if !errors.Is(statErr, fs.ErrNotExist) {
					deficits.add(canonical, "stat failed: "+ioReason(statErr))
				}
				return nil
			}
			if targetInfo.IsDir() {
				return nil
			}
			fsPath, info = resolved, targetInfo
		}
		if codemodel.LanguageOf(canonical) == codemodel.LangOpenAPI && !openAPIFileAdmitted(info) {
			return nil
		}
		var previous contentStamp
		prev, exists := s.files[canonical]
		if exists {
			previous, _ = parseContentFingerprint(prev.fingerprint)
			if prev.sourcePath != fsPath {
				// A link can be retargeted without changing its own metadata.
				// Do not trust a stamp captured from a different target.
				previous = contentStamp{}
			}
		}
		current := stampFromInfo(fsPath, info, generations.of(filepath.Dir(fsPath)))
		seen[canonical] = struct{}{}
		importsChanged := prev != nil && prev.lang != codemodel.LangPython && codemodel.IsScriptLang(prev.lang) &&
			!importCheck.Current(path, workspaceRootOf(path, canonical), prev.imports, readConfig)
		if !importsChanged && !s.forceContentRead && previous.trusts(current, now) {
			return nil
		}
		stale = append(stale, candidate{
			fsPath: fsPath, modelPath: path, canonical: canonical, stamp: current,
			previousHash: previous.hash, importsChanged: importsChanged,
		})
		return nil
	})
	if err != nil {
		return StructureStats{}, err
	}

	type observation struct {
		file        *structFile
		fingerprint string
		err         error
	}
	observations := make([]observation, len(stale))
	jobs := make(chan int)
	workers := min(len(stale), max(min(runtime.NumCPU(), 16), 2))
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				c := stale[i]
				out := &observations[i]
				data, err := readOpenAPIEvidence(c.fsPath, structRefreshReadFile)
				if err != nil {
					out.err = err
					continue
				}
				hash := contentDigest(data)
				out.fingerprint = formatContentFingerprint(c.stamp, hash)
				if c.importsChanged || hash != c.previousHash {
					out.file = parseStructSource(data, c.modelPath, c.canonical, out.fingerprint, readConfig)
					out.file.size = len(data)
					out.file.sourcePath = c.fsPath
				}
			}
		})
	}
send:
	for i := range stale {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break send
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return StructureStats{}, err
	}
	module, moduleFP := s.observeModule(&generations, now, deficits)
	if err := ctx.Err(); err != nil {
		return StructureStats{}, err
	}

	reparsed := make(map[string]bool)
	for i, c := range stale {
		out := observations[i]
		if out.err != nil {
			if errors.Is(out.err, fs.ErrNotExist) {
				delete(seen, c.canonical)
			} else {
				deficits.add(c.canonical, "read failed: "+ioReason(out.err))
			}
			continue
		}
		prev := s.files[c.canonical]
		if out.file == nil {
			// The bytes were identical, so retain the parse on a metadata move.
			if prev.fingerprint != out.fingerprint {
				updated := *prev
				updated.fingerprint = out.fingerprint
				s.files[c.canonical] = &updated
			}
			continue
		}
		if !out.file.parsed && prev != nil {
			if prev.parsed {
				out.file.lastGood = prev.symbols
			} else {
				out.file.lastGood = prev.lastGood
			}
		}
		s.files[c.canonical] = out.file
		reparsed[c.canonical] = true
	}
	removed := 0
	for canonical := range s.files {
		if _, ok := seen[canonical]; ok || deficits.covers(canonical) {
			continue
		}
		delete(s.files, canonical)
		removed++
	}
	if len(reparsed) > 0 || removed > 0 {
		s.assignRefsLocked(reparsed)
	}
	moduleChanged := module != s.module
	s.module, s.moduleFP = module, moduleFP

	observed := deficits.list()
	if len(reparsed) > 0 || removed > 0 || moduleChanged || !sameDeficits(observed, s.deficits) {
		s.generation++
	}
	s.deficits = observed
	s.secretFiles = secretFiles

	stats := StructureStats{Files: len(s.files), Reparsed: len(reparsed), RefreshTook: time.Since(started), Generation: s.generation, Deficits: observed}
	for _, f := range s.files {
		stats.Symbols += len(f.symbols)
		stats.Calls += len(f.calls)
		stats.SourceBytes += int64(f.size)
		if !f.parsed {
			stats.Broken++
		}
	}
	stats.RefreshTookS = stats.RefreshTook.Round(time.Millisecond).String()
	if len(reparsed) > 0 || removed > 0 || len(observed) > 0 {
		logging.World("structure index refreshed: files=%d symbols=%d calls=%d reparsed=%d removed=%d deficits=%d generation=%d in %v",
			stats.Files, stats.Symbols, stats.Calls, stats.Reparsed, removed, len(observed), stats.Generation, stats.RefreshTook)
	}
	return stats, nil
}

// observeModule couples module identity to the bytes hashed for its stamp.
func (s *StructureIndex) observeModule(generations *dirGenSnapshot, now int64, deficits deficitSet) (string, string) {
	const name = "go.mod"
	path := filepath.Join(s.root, name)
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ""
		}
		deficits.add(name, "stat failed: "+ioReason(err))
		return s.module, s.moduleFP
	}
	current := stampFromInfo(path, info, generations.of(filepath.Dir(path)))
	previous, _ := parseContentFingerprint(s.moduleFP)
	if previous.trusts(current, now) {
		return s.module, s.moduleFP
	}
	data, err := structRefreshReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ""
		}
		deficits.add(name, "read failed: "+ioReason(err))
		return s.module, s.moduleFP
	}
	hash := contentDigest(data)
	fp := formatContentFingerprint(current, hash)
	if previous.hash == hash {
		return s.module, fp
	}
	parsed, err := modfile.ParseLax(name, data, nil)
	if err != nil || parsed.Module == nil {
		return "", fp
	}
	return parsed.Module.Mod.Path, fp
}
