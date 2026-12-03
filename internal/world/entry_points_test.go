package world

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

func TestEntryPoints_FullDeltaAndPersistentRestore(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "go.mod", "module example.com/ws\n\ngo 1.26\n")
	const entry = "package main\nfunc main(/* args */) () {}\n"
	for path, source := range map[string]string{
		"cmd/launch.go":       entry,
		"cmd/helper.go":       "package main\nfunc helper() {}\n",
		"cmd/upper.GO":        entry,
		"cmd/_ignored.go":     entry,
		"test/gotest_test.go": entry,
		"lib/main.go":         "package lib\nfunc main() {}\n",
		"lib/domain.go":       "package lib\nfunc Domain() {}\n",
		"noroute/main.go":     "package main\nfunc helper() {}\n",
		"method/run.go":       "package main\ntype runner struct{}\nfunc (runner) main() {}\n",
		"arg/run.go":          "package main\nfunc main(n int) {}\n",
		"result/run.go":       "package main\nfunc main() int { return 1 }\n",
		"generic/run.go":      "package main\nfunc main[T any]() {}\n",
		"body/run.go":         "package main\nfunc main()\n",
		"syntax/run.go":       "package main\nfunc main() {",
		"py/__main__.py":      "print('entry')\n",
		"py/sub__main__.py":   "def main(): pass\n",
		"web/index.js":        "run();\n",
		"web/reindex.js":      "function main() {}\n",
		"web/index.ts":        "run();\n",
		"web/reindex.ts":      "function main() {}\n",
	} {
		writeWorkspaceFile(t, root, path, source)
	}
	dbPath := filepath.Join(t.TempDir(), "world.db")
	db, err := store.NewLocalStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	scan := func(wantFull bool) *IncrementalResult {
		t.Helper()
		got, err := NewScanner().ScanWorkspaceIncremental(t.Context(), root, db, IncrementalOptions{})
		if err != nil || got.Full != wantFull {
			t.Fatalf("scan want full=%t: %v", wantFull, err)
		}
		return got
	}
	kernel, err := core.NewRealKernelWithWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(result *IncrementalResult) {
		t.Helper()
		if err := ApplyIncrementalResult(kernel, result); err != nil {
			t.Fatal(err)
		}
	}
	assertState := func(want ...string) {
		t.Helper()
		assert := func(label string, facts []core.Fact) {
			t.Helper()
			if got := entryPointPaths(facts); !reflect.DeepEqual(got, want) {
				t.Errorf("%s entry points = %v, want %v", label, got, want)
			}
		}
		active, err := kernel.Query("entry_point")
		if err != nil {
			t.Fatal(err)
		}
		assert("active", active)
		stored, err := db.LoadAllWorldFacts("fast")
		if err != nil {
			t.Fatal(err)
		}
		var restored []core.Fact
		for _, row := range stored {
			restored = append(restored, core.Fact{Predicate: row.Predicate, Args: row.Args})
		}
		assert("restored", restored)
		full, err := NewScanner().ScanWorkspaceCtx(t.Context(), root)
		if err != nil {
			t.Fatal(err)
		}
		assert("full", full)
	}

	apply(scan(true))
	assertState("cmd/launch.go", "py/__main__.py", "web/index.js", "web/index.ts")

	writeWorkspaceFile(t, root, "newcmd/start.go", "package main\nfunc main() {}\n")
	writeWorkspaceFile(t, root, "note.txt", "unrelated")
	delta := scan(false)
	if got := entryPointPaths(delta.NewFacts); !reflect.DeepEqual(got, []string{"newcmd/start.go"}) {
		t.Fatalf("delta re-emitted stable entries: %v", got)
	}
	apply(delta)
	assertState("cmd/launch.go", "newcmd/start.go", "py/__main__.py", "web/index.js", "web/index.ts")

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.NewLocalStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkspaceFile(t, root, "newcmd/start.go", "package main\nfunc start() {}\n")
	if err := os.Rename(filepath.Join(root, "cmd", "launch.go"), filepath.Join(root, "cmd", "run.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "web", "index.ts")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "web", "index.js"), filepath.Join(root, "web", "moveindex.js")); err != nil {
		t.Fatal(err)
	}
	apply(scan(false))
	assertState("cmd/run.go", "py/__main__.py")
}

func entryPointPaths(facts []core.Fact) []string {
	var paths []string
	for _, f := range facts {
		if f.Predicate == "entry_point" {
			paths = append(paths, types.ExtractString(f.Args[0]))
		}
	}
	sort.Strings(paths)
	return paths
}

func TestEntryPoints_LegacyRowsMigrateOnce(t *testing.T) {
	root := t.TempDir()
	const desired = "app/launch.go"
	const oldFull = "app/helper.go"
	const oldDelta = "web/library.js"
	const convention = "web/index.js"
	const unrelated = "note.txt"
	writeWorkspaceFile(t, root, desired, "package main\nfunc main() {}\n")
	writeWorkspaceFile(t, root, oldFull, "package main\nfunc helper() {}\n")
	writeWorkspaceFile(t, root, oldDelta, "function main() {}\n")
	writeWorkspaceFile(t, root, convention, "function start() {}\n")
	writeWorkspaceFile(t, root, unrelated, "original")
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	full, err := scanner.ScanWorkspaceIncremental(t.Context(), root, db, IncrementalOptions{})
	require.NoError(t, err)
	require.NoError(t, ApplyIncrementalResult(kernel, full))

	// Replay both legacy publication paths. A false positive from a full
	// scan was persisted. A later delta could assert a false positive in
	// memory without leaving any entry_point row in its file cache.
	rows, fingerprint, err := db.LoadWorldFactsForFile(oldFull, "fast")
	require.NoError(t, err)
	rows = append(rows, store.WorldFactInput{Predicate: "entry_point", Args: []any{oldFull}})
	require.NoError(t, db.ReplaceWorldFactsForFile(oldFull, "fast", fingerprint, rows))
	require.NoError(t, kernel.Assert(entryPointFact(oldFull)))
	require.NoError(t, kernel.Assert(entryPointFact(oldDelta)))
	cache := NewFileCache(root)
	for _, path := range []string{desired, oldFull, oldDelta, convention} {
		cache.markEntryPointProjection(physicalFixturePath(t, filepath.Join(root, path)), 0)
	}
	require.NoError(t, cache.Save())

	opts := IncrementalOptions{SkipWhenUnchanged: true}
	migrated, err := scanner.ScanWorkspaceIncremental(t.Context(), root, db, opts)
	require.NoError(t, err)
	require.False(t, migrated.Full)
	require.Len(t, migrated.ChangedFiles, 4)
	require.NoError(t, ApplyIncrementalResult(kernel, migrated))
	live, err := kernel.Query("entry_point")
	require.NoError(t, err)
	require.Equal(t, []string{desired, convention}, entryPointPaths(live))
	cached, _, err := db.LoadWorldFactsForFile(oldFull, "fast")
	require.NoError(t, err)
	for _, row := range cached {
		require.NotEqual(t, "entry_point", row.Predicate)
	}
	steady, err := scanner.ScanWorkspaceIncremental(t.Context(), root, db, opts)
	require.NoError(t, err)
	require.True(t, steady.Unchanged)

	var workers []string
	var mu sync.Mutex
	opts.runDeltaFile = func(path string, run func()) {
		mu.Lock()
		workers = append(workers, canonicalScanPath(root, path))
		mu.Unlock()
		run()
	}
	writeWorkspaceFile(t, root, unrelated, "changed")
	delta, err := scanner.ScanWorkspaceIncremental(t.Context(), root, db, opts)
	require.NoError(t, err)
	require.False(t, delta.Full)
	require.Equal(t, []string{unrelated}, workers)
	require.Empty(t, entryPointPaths(delta.NewFacts))
	require.Empty(t, entryPointPaths(delta.RetractFacts))
}
