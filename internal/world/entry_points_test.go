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
		"cmd/test_runner.go":  entry,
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
	assertState("cmd/test_runner.go", "py/__main__.py", "web/index.js", "web/index.ts")

	writeWorkspaceFile(t, root, "newcmd/start.go", "package main\nfunc main() {}\n")
	writeWorkspaceFile(t, root, "note.txt", "unrelated")
	delta := scan(false)
	if got := entryPointPaths(delta.NewFacts); !reflect.DeepEqual(got, []string{"newcmd/start.go"}) {
		t.Fatalf("delta re-emitted stable entries: %v", got)
	}
	apply(delta)
	assertState("cmd/test_runner.go", "newcmd/start.go", "py/__main__.py", "web/index.js", "web/index.ts")

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.NewLocalStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkspaceFile(t, root, "newcmd/start.go", "package main\nfunc start() {}\n")
	if err := os.Rename(filepath.Join(root, "cmd", "test_runner.go"), filepath.Join(root, "cmd", "run.go")); err != nil {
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
	alias := filepath.Join(t.TempDir(), "workspace-alias")
	if err := os.Symlink(root, alias); err == nil {
		root = alias
	} else {
		t.Logf("workspace symlink unavailable: %v", err)
	}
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
		workers = append(workers, path)
		mu.Unlock()
		run()
	}
	writeWorkspaceFile(t, root, unrelated, "changed")
	delta, err := scanner.ScanWorkspaceIncremental(t.Context(), root, db, opts)
	require.NoError(t, err)
	require.False(t, delta.Full)
	// Workers receive physical walk paths even when callers supply a root
	// alias. The facts they produce still carry workspace-relative keys.
	require.Equal(t, []string{physicalFixturePath(t, filepath.Join(root, unrelated))}, workers)
	var topologyPaths []string
	for _, fact := range delta.NewFacts {
		if fact.Predicate == "file_topology" {
			topologyPaths = append(topologyPaths, types.ExtractString(fact.Args[0]))
		}
	}
	require.Equal(t, []string{unrelated}, topologyPaths)
	require.Empty(t, entryPointPaths(delta.NewFacts))
	require.Empty(t, entryPointPaths(delta.RetractFacts))
}

func TestEntryPoints_RetiresLegacyTestClassification(t *testing.T) {
	root := t.TempDir()
	const command = "cmd/test_runner.go"
	const rustLibrary = "contests/library.rs"
	const validGoTest = "cmd/valid_test.go"
	const validPyTest = "py/test_valid.py"
	for path, source := range map[string]string{
		command:     "package main\nfunc main() {}\n",
		rustLibrary: "pub fn helper() {}\n",
		validGoTest: "package main\nfunc helper() {}\n",
		validPyTest: "def test_valid(): pass\n",
	} {
		writeWorkspaceFile(t, root, path, source)
	}
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	baseline, err := scanner.ScanWorkspaceIncremental(t.Context(), root, db, IncrementalOptions{})
	require.NoError(t, err)
	require.NoError(t, ApplyIncrementalResult(kernel, baseline))
	cache := NewFileCache(root)
	for _, path := range []string{command, rustLibrary} {
		rows, fingerprint, err := db.LoadWorldFactsForFile(path, "fast")
		require.NoError(t, err)
		for i, row := range rows {
			if row.Predicate != "file_topology" {
				continue
			}
			require.NoError(t, kernel.RetractExactFact(core.Fact{Predicate: row.Predicate, Args: row.Args}))
			tagged := append([]any(nil), row.Args...)
			tagged[4] = core.MangleAtom("/true")
			rows[i].Args = tagged
			require.NoError(t, kernel.Assert(core.Fact{Predicate: row.Predicate, Args: tagged}))
		}
		rows = append(rows, store.WorldFactInput{Predicate: "is_test_file", Args: []any{path}})
		require.NoError(t, db.ReplaceWorldFactsForFile(path, "fast", fingerprint, rows))
		require.NoError(t, kernel.Assert(core.Fact{Predicate: "is_test_file", Args: []any{path}}))
		cache.markTestSymbols(physicalFixturePath(t, filepath.Join(root, path)), true)
	}
	require.NoError(t, cache.Save())

	opts := IncrementalOptions{SkipWhenUnchanged: true}
	migration, err := scanner.ScanWorkspaceIncremental(t.Context(), root, db, opts)
	require.NoError(t, err)
	require.False(t, migration.Full)
	require.Len(t, migration.ChangedFiles, 2)
	require.NoError(t, ApplyIncrementalResult(kernel, migration))
	require.Len(t, queryRows(t, kernel, "is_test_file"), 2)
	for _, path := range []string{validGoTest, validPyTest} {
		require.Len(t, queryRows(t, kernel, `is_test_file("`+path+`")`), 1)
	}
	for _, path := range []string{command, rustLibrary} {
		rows, _, err := db.LoadWorldFactsForFile(path, "fast")
		require.NoError(t, err)
		for _, row := range rows {
			require.NotEqual(t, "is_test_file", row.Predicate)
			if row.Predicate == "file_topology" {
				require.Equal(t, "/false", types.ExtractString(row.Args[4]))
			}
		}
		require.Empty(t, queryRows(t, kernel, `file_topology("`+path+`", _, _, _, /true)`))
		require.Len(t, queryRows(t, kernel, `file_topology("`+path+`", _, _, _, /false)`), 1)
	}
	require.Equal(t, []string{command}, entryPointPaths(queryRows(t, kernel, "entry_point")))
	steady, err := scanner.ScanWorkspaceIncremental(t.Context(), root, db, opts)
	require.NoError(t, err)
	require.True(t, steady.Unchanged)
}
