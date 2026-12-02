package world

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"codenerd/internal/types"
)

// The structure-evidence audit's witnesses at the index
// (Docs/audits/structure-coverage-and-refactor-preconditions.md, S1, S2, S4).

// failReads fails one source observer for paths ending in suffix.
func failReads(t *testing.T, reader *func(string) ([]byte, error), suffix string) *int {
	t.Helper()
	var mu sync.Mutex
	hits := new(int)
	orig := *reader
	*reader = func(name string) ([]byte, error) {
		if strings.HasSuffix(filepath.ToSlash(name), suffix) {
			mu.Lock()
			*hits++
			mu.Unlock()
			return nil, &fs.PathError{Op: "read", Path: name, Err: errors.New("injected failure")}
		}
		return orig(name)
	}
	t.Cleanup(func() { *reader = orig })
	return hits
}

func hasDeficit(stats StructureStats, path string) bool {
	for _, d := range stats.Deficits {
		if d.Path == path {
			return true
		}
	}
	return false
}

// S1: a directory the walk cannot list keeps its entries as last observed,
// and the answer names the deficit instead of answering absence.
func TestStructureEvidence_UnlistableDirectoryIsADeficitNotADeletion(t *testing.T) {
	_, idx := newStructFixture(t)
	ctx := context.Background()
	if _, sites, _, err := idx.Callers(ctx, "lib.Build"); err != nil || len(sites) != 1 {
		t.Fatalf("warm: %v %v", sites, err)
	}
	var denied int
	idx.walkDir = func(base string, visit fs.WalkDirFunc) error {
		return filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil || path != filepath.Join(base, "app") {
				return visit(path, d, err)
			}
			if err := visit(path, d, nil); err != nil {
				return err
			}
			denied++
			if err := visit(path, d, &fs.PathError{Op: "readdir", Path: path, Err: fs.ErrPermission}); err != nil {
				return err
			}
			return fs.SkipDir
		})
	}
	_, sites, stats, err := idx.Callers(ctx, "lib.Build")
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 1 || sites[0].File != "app/app.go" {
		t.Fatalf("the last observed call site stays: %+v", sites)
	}
	if denied != 1 || !hasDeficit(stats, "app") {
		t.Fatalf("the denied directory is a deficit: denied=%d deficits=%+v", denied, stats.Deficits)
	}
	// A question about another directory does not inherit the deficit.
	if _, scoped, err := idx.FindSymbol(ctx, SymbolFilter{Names: []string{"Build"}, Path: "lib"}); err != nil || len(scoped.Deficits) != 0 {
		t.Fatalf("a lib-scoped query is complete: %+v %v", scoped.Deficits, err)
	}
	if _, scoped, err := idx.Outline(ctx, "app"); err != nil || !hasDeficit(scoped, "app") {
		t.Fatalf("an app-scoped query carries it: %+v %v", scoped.Deficits, err)
	}
	idx.walkDir = nil
	if _, _, stats, err := idx.Callers(ctx, "lib.Build"); err != nil || len(stats.Deficits) != 0 {
		t.Fatalf("a restored directory is observed again: %+v %v", stats.Deficits, err)
	}
}

// S1: a file whose hash read fails no longer fails every query; it is a
// deficit, and its last observation stays.
func TestStructureEvidence_UnreadableFileKeepsItsLastObservation(t *testing.T) {
	root, idx := newStructFixture(t)
	ctx := context.Background()
	if _, err := idx.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	// Change the stamp so refresh attempts a source read even on systems
	// that trust the unchanged file's previous metadata.
	writeStructFile(t, root, "app/app.go", "package app\nfunc replacement() {}\n// unread version\n")
	orig := structRefreshReadFile
	var denied int
	structRefreshReadFile = func(path string) ([]byte, error) {
		if types.CanonicalPath(idx.root, path) == "app/app.go" {
			denied++
			return nil, &fs.PathError{Op: "read", Path: path, Err: fs.ErrPermission}
		}
		return orig(path)
	}
	t.Cleanup(func() { structRefreshReadFile = orig })
	_, sites, stats, err := idx.Callers(ctx, "lib.Build")
	if err != nil {
		t.Fatalf("one unreadable file does not fail the index: %v", err)
	}
	if denied != 1 || len(sites) != 1 || !hasDeficit(stats, "app/app.go") {
		t.Fatalf("kept as last observed, named as a deficit: denied=%d sites=%+v deficits=%+v", denied, sites, stats.Deficits)
	}
	structRefreshReadFile = orig
	if err := os.Remove(filepath.Join(root, "app/app.go")); err != nil {
		t.Fatal(err)
	}
	_, sites, stats, err = idx.Callers(ctx, "lib.Build")
	if err != nil || len(sites) != 0 || hasDeficit(stats, "app/app.go") {
		t.Fatalf("missing file must retire its observation without a deficit: %+v %+v %v", sites, stats.Deficits, err)
	}
}

// S1: a known path cannot be read during refresh. Its last observation survives.
func TestStructureEvidence_ParseReadFailureIsNotDisappearance(t *testing.T) {
	root, idx := newStructFixture(t)
	ctx := context.Background()
	if _, err := idx.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	writeStructFile(t, root, "lib/lib.go", "package lib\n\n// Build makes an engine.\nfunc Build() int { return 2 }\n")
	failReads(t, &structRefreshReadFile, "lib/lib.go")
	syms, stats, err := idx.FindSymbol(ctx, SymbolFilter{Names: []string{"Build"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(syms) != 1 || syms[0].Signature != "func Build() *Engine" {
		t.Fatalf("the last observed declaration stays, labelled by its deficit: %+v", syms)
	}
	if !hasDeficit(stats, "lib/lib.go") {
		t.Fatalf("the failed read is a deficit: %+v", stats.Deficits)
	}
}

// S2: a candidate use file that cannot be read or parsed after selection is
// a deficit of the Uses answer, never a silent omission.
func TestStructureEvidence_UsesReportsUnreadableAndUnparsableCandidates(t *testing.T) {
	root, idx := newStructFixture(t)
	ctx := context.Background()
	if _, err := idx.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	hits := failReads(t, &structReadFile, "app/app.go")
	_, uses, stats, err := idx.Uses(ctx, "lib.Build")
	if err != nil {
		t.Fatal(err)
	}
	if *hits == 0 || len(uses) != 0 || !hasDeficit(stats, "app/app.go") {
		t.Fatalf("the unread candidate is a deficit: uses=%+v deficits=%+v", uses, stats.Deficits)
	}
	structReadFile = os.ReadFile
	_, uses, stats, err = idx.Uses(ctx, "lib.Build")
	if err != nil || len(uses) != 1 || len(stats.Deficits) != 0 {
		t.Fatalf("control: %+v %+v %v", uses, stats.Deficits, err)
	}
	u := uses[0]
	data, _ := os.ReadFile(filepath.Join(root, "app/app.go"))
	if u.Digest != contentDigest(data) || u.Text != "lib.Build" {
		t.Fatalf("a use carries the revision and the text its offsets index: %+v", u)
	}

	writeStructFile(t, root, "app/broken.go", "package app\n\nimport \"fixture/lib\"\n\nfunc Broken() { lib.Build( }\n")
	_, _, stats, err = idx.Uses(ctx, "lib.Build")
	if err != nil || !hasDeficit(stats, "app/broken.go") {
		t.Fatalf("a candidate that does not parse is a deficit: %+v %v", stats.Deficits, err)
	}
}

// A candidate whose bytes no longer match the refresh that selected it is
// observed again; a file that keeps changing ends as a deficit.
func TestStructureEvidence_UsesObservesAgainWhenACandidateMoves(t *testing.T) {
	_, idx := newStructFixture(t)
	ctx := context.Background()
	if _, err := idx.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	orig := structReadFile
	reads := 0
	structReadFile = func(name string) ([]byte, error) {
		data, err := orig(name)
		if strings.HasSuffix(filepath.ToSlash(name), "app/app.go") {
			reads++
			data = append(data, []byte("\n// moved\n")...)
		}
		return data, err
	}
	t.Cleanup(func() { structReadFile = orig })
	_, uses, stats, err := idx.Uses(ctx, "lib.Build")
	if err != nil {
		t.Fatal(err)
	}
	if reads != usesAttempts || len(uses) != 0 || !hasDeficit(stats, "app/app.go") {
		t.Fatalf("a candidate that never holds still is a deficit after %d attempts: reads=%d uses=%+v deficits=%+v", usesAttempts, reads, uses, stats.Deficits)
	}
}

// S4: the generation names the source state. It holds still across refreshes
// that change nothing and moves with any change an answer could see.
func TestStructureEvidence_GenerationMovesOnlyWithTheSource(t *testing.T) {
	root, idx := newStructFixture(t)
	ctx := context.Background()
	first, err := idx.Refresh(ctx)
	if err != nil {
		t.Fatal(err)
	}
	again, err := idx.Refresh(ctx)
	if err != nil || again.Generation != first.Generation || first.Generation == 0 {
		t.Fatalf("an unchanged tree keeps its generation: %d then %d (%v)", first.Generation, again.Generation, err)
	}
	writeStructFile(t, root, "app/more.go", "package app\n\nfunc More() {}\n")
	added, err := idx.Refresh(ctx)
	if err != nil || added.Generation <= again.Generation {
		t.Fatalf("an added file moves the generation: %d then %d (%v)", again.Generation, added.Generation, err)
	}
	if err := os.Remove(filepath.Join(root, "app/more.go")); err != nil {
		t.Fatal(err)
	}
	removed, err := idx.Refresh(ctx)
	if err != nil || removed.Generation <= added.Generation {
		t.Fatalf("a real deletion moves the generation: %d then %d (%v)", added.Generation, removed.Generation, err)
	}
	if syms, _, _ := idx.FindSymbol(ctx, SymbolFilter{Names: []string{"More"}}); len(syms) != 0 {
		t.Fatalf("a file that is really gone is removed, not retained: %+v", syms)
	}
}

// A Go file named by execution.secret_paths is never parsed, so a use inside
// it is invisible: the Uses answer says so, by count and not by path, and a
// workspace without one is unaffected.
func TestStructureEvidence_UsesNamesSecretPathExclusionAsADeficit(t *testing.T) {
	root, idx := newStructFixture(t)
	ctx := context.Background()
	_, _, stats, err := idx.Uses(ctx, "lib.Build")
	if err != nil || len(stats.Deficits) != 0 {
		t.Fatalf("control: no secret file, no deficit: %+v %v", stats.Deficits, err)
	}

	secretPath := writeStructFile(t, root, ".env", "package app\n\nimport \"fixture/lib\"\n\nfunc Hidden() { lib.Build() }\n")
	if err := os.Symlink(secretPath, filepath.Join(root, "hidden.go")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	_, uses, stats, err := idx.Uses(ctx, "lib.Build")
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Deficits) != 1 || stats.Deficits[0].Path != "(execution.secret_paths)" {
		t.Fatalf("the unparsed secret file is a deficit of the use search: %+v (uses %+v)", stats.Deficits, uses)
	}
	if strings.Contains(stats.Deficits[0].Reason, "hidden.go") || strings.Contains(stats.Deficits[0].Reason, ".env") {
		t.Fatalf("the deficit must not name the secret path: %q", stats.Deficits[0].Reason)
	}
}

func TestStructureRefresh_CancellationKeepsPreviousGeneration(t *testing.T) {
	root := t.TempDir()
	path := writeStructFile(t, root, "p.go", "package fixture\nfunc Old() {}\n")
	removed := writeStructFile(t, root, "gone.go", "package fixture\nfunc Gone() {}\n")
	idx := NewStructureIndex(root)
	before, err := idx.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(removed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("package fixture\nfunc New() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	orig := structRefreshReadFile
	structRefreshReadFile = func(name string) ([]byte, error) {
		body, err := orig(name)
		if name == path {
			cancel()
		}
		return body, err
	}
	t.Cleanup(func() { structRefreshReadFile = orig })
	if _, err := idx.Refresh(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled refresh returned %v", err)
	}
	if idx.generation != before.Generation || idx.files["gone.go"] == nil || idx.files["p.go"].symbols[0].Key != "Old" {
		t.Fatalf("canceled refresh published generation %d (want %d): %v", idx.generation, before.Generation, idx.files)
	}
	after, err := idx.Refresh(context.Background())
	if err != nil || after.Generation <= before.Generation || idx.files["gone.go"] != nil || idx.files["p.go"].symbols[0].Key != "New" {
		t.Fatalf("next complete refresh did not publish the new tree: %+v, %v", after, err)
	}
}

func TestStructureFindTextWithholdsHitsFromChangedSource(t *testing.T) {
	root := t.TempDir()
	path := writeStructFile(t, root, "p.go", "package fixture\nfunc Old() string { return \"needle\" }\n")
	idx := NewStructureIndex(root)
	const changed = "package fixture\nfunc New() string { return \"needle\" }\n"
	orig := structReadFile
	structReadFile = func(name string) ([]byte, error) {
		if name == path {
			return []byte(changed), nil
		}
		return orig(name)
	}
	t.Cleanup(func() { structReadFile = orig })
	hits, stats, err := idx.FindText(context.Background(), "needle", "strings", "p.go")
	if err != nil || len(hits) != 0 || !hasDeficit(stats, "p.go") {
		t.Fatalf("mixed-generation text became evidence: hits=%+v deficits=%+v err=%v", hits, stats.Deficits, err)
	}
	if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	hits, stats, err = idx.FindText(context.Background(), "needle", "strings", "p.go")
	if err != nil || len(hits) != 1 || hits[0].Ref != "./New" || len(stats.Deficits) != 0 {
		t.Fatalf("current generation text not found: hits=%+v deficits=%+v err=%v", hits, stats.Deficits, err)
	}
}
