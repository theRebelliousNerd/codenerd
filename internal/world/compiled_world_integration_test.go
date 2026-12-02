package world

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

func TestCompiledWorldDeclarationsRefreshAndPersist(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	files := []struct {
		path, language, identifier, source string
	}{
		{"native/worker.c", "/c", "OldC", "int OldC(void) { return 1; }\n"},
		{"native/worker_cpp.C", "/cpp", "OldCPP", "namespace app { struct Worker { int OldCPP() const { return 1; } }; }\n"},
		{"dotnet/Worker.cs", "/csharp", "OldCS", "namespace App { public class Worker { public int OldCS() => 1; } }\n"},
		{"java/Worker.java", "/java", "OldJava", "package app; class Worker { int OldJava() { return 1; } }\n"},
		{"rust/worker.rs", "/rust", "old_rust", "pub fn old_rust() -> i32 { 1 }\n"},
	}
	for _, fixture := range files {
		writeWorkspaceFile(t, root, fixture.path, fixture.source)
	}

	dbPath := filepath.Join(t.TempDir(), "world.db")
	db, err := store.NewLocalStore(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, full.Full)
	index := NewStructureIndex(root)
	refs := make(map[string]string)
	for _, fixture := range files {
		outline, _, err := index.Outline(ctx, fixture.path)
		require.NoError(t, err)
		for _, symbol := range outline {
			if symbol.name == fixture.identifier {
				refs[fixture.path] = symbol.Ref
			}
		}
		require.NotEmpty(t, refs[fixture.path], fixture.path)
		_, calls, stats, err := index.Callees(ctx, refs[fixture.path])
		require.NoError(t, err)
		require.Empty(t, calls, "compiled calls are unresolved")
		require.NotEmpty(t, stats.Deficits)
		_, uses, stats, err := index.Uses(ctx, refs[fixture.path])
		require.NoError(t, err)
		require.Empty(t, uses, "compiled uses are unresolved")
		require.NotEmpty(t, stats.Deficits)
		hits, stats, err := index.FindText(ctx, fixture.identifier, "identifiers", fixture.path)
		require.NoError(t, err)
		require.Empty(t, hits, "compiled tokens cannot use the Mangle scanner")
		require.NotEmpty(t, stats.Deficits)

		fast, _, err := db.LoadWorldFactsForFile(fixture.path, "fast")
		require.NoError(t, err)
		var topology, declaration bool
		for _, f := range fast {
			if f.Predicate == "file_topology" {
				topology = types.ExtractString(f.Args[2]) == fixture.language &&
					types.ExtractString(f.Args[1]) == hashObservedBytes([]byte(fixture.source))
			}
			if f.Predicate == "symbol_graph" && types.ExtractString(f.Args[0]) == refs[fixture.path] {
				declaration = strings.Contains(types.ExtractString(f.Args[4]), fixture.identifier)
			}
			require.NotEqual(t, "dependency_link", f.Predicate)
			require.NotEqual(t, "code_calls", f.Predicate)
		}
		require.True(t, topology && declaration, fixture.path)
	}

	// A legacy manifest may know all hashes yet have no declaration coverage.
	cache := NewFileCache(root)
	for _, fixture := range files {
		cache.markCompiledSymbols(filepath.Join(root, filepath.FromSlash(fixture.path)), false)
	}
	require.NoError(t, cache.Save())
	migration, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, migration.ChangedFiles, len(files))
	unchanged, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, unchanged.Unchanged)

	paths := make([]string, 0, len(files))
	for _, fixture := range files {
		paths = append(paths, fixture.path)
	}
	deep, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 2)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	for _, fixture := range files {
		findCompiledDefinition(t, kernel, fixture.path, refs[fixture.path], 1)
	}
	require.NoError(t, db.Close())
	db, err = store.NewLocalStore(dbPath)
	require.NoError(t, err)
	reused, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 2)
	require.NoError(t, err)
	require.Zero(t, reused.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, reused))

	java := files[3]
	edited := strings.Replace(java.source, java.identifier, "NewJava", 1)
	require.NoError(t, os.WriteFile(filepath.Join(root, java.path), []byte(edited), 0o644))
	require.NoError(t, os.Remove(filepath.Join(root, files[2].path)))
	_, err = NewScanner().Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	findCompiledDefinition(t, kernel, java.path, refs[java.path], 0)
	findCompiledDefinition(t, kernel, files[2].path, refs[files[2].path], 0)
	rows, _, err := db.LoadWorldFactsForFile(files[2].path, "fast")
	require.NoError(t, err)
	require.Empty(t, rows)
	rows, _, err = db.LoadWorldFactsForFile(java.path, "deep")
	require.NoError(t, err)
	require.Empty(t, rows)
	newOutline, _, err := index.Outline(ctx, java.path)
	require.NoError(t, err)
	foundNew := false
	for _, sym := range newOutline {
		foundNew = foundNew || sym.name == "NewJava"
		require.NotEqual(t, java.identifier, sym.name)
	}
	require.True(t, foundNew)
	rows, _, err = db.LoadWorldFactsForFile(java.path, "fast")
	require.NoError(t, err)
	var sawNew bool
	for _, row := range rows {
		if row.Predicate == "symbol_graph" {
			id := types.ExtractString(row.Args[0])
			require.NotContains(t, id, java.identifier)
			sawNew = sawNew || strings.Contains(id, "NewJava")
		}
	}
	require.True(t, sawNew)
}

func findCompiledDefinition(t *testing.T, kernel *core.RealKernel, path, id string, count int) {
	t.Helper()
	rows, err := kernel.Query("code_defines")
	require.NoError(t, err)
	n := 0
	for _, row := range rows {
		if types.ExtractString(row.Args[0]) == path && types.ExtractString(row.Args[1]) == id {
			n++
		}
	}
	require.Equal(t, count, n, "%s %s", path, id)
}
