package world

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"
	"github.com/stretchr/testify/require"
)

func TestPythonRecoveryRetiresStaleWorldSymbols(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	paths := []string{"partial.py", "interfaces.pyi"}
	for _, path := range paths {
		writeWorkspaceFile(t, root, path, "def kept() -> int: ...\n\ndef unfinished(value = \"é\":\n    pass\n\ndef body_error():\n    return (1 + )\n")
	}
	writeWorkspaceFile(t, root, "stable.js", "function stable() {}\n")

	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	initial, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, initial.Full)
	deep, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 1)
	require.NoError(t, err)
	require.Equal(t, len(paths), deep.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))

	// Simulate the previous fast projection and direct deep row for the same
	// unchanged bytes, including rows already present in the live kernel.
	cache := NewFileCache(root)
	for _, path := range paths {
		fast, fastStamp, err := db.LoadWorldFactsForFile(path, "fast")
		require.NoError(t, err)
		require.Contains(t, pythonFactNames(fast, "symbol_graph", 0), "func:kept")
		require.Contains(t, pythonFactNames(fast, "symbol_graph", 0), "func:body_error")
		require.NotContains(t, pythonFactNames(fast, "symbol_graph", 0), "func:unfinished")
		badFast := store.WorldFactInput{
			Predicate: "symbol_graph",
			Args:      []any{"func:unfinished", core.MangleAtom("/function"), core.MangleAtom("/public"), path, "def unfinished("},
		}
		require.NoError(t, db.ReplaceWorldFactsForFile(path, "fast", fastStamp, append(fast, badFast)))
		require.NoError(t, kernel.Assert(core.Fact{Predicate: badFast.Predicate, Args: badFast.Args}))
		version := 0
		if filepath.Ext(path) == ".pyi" {
			version = scriptAliasFastVersion
		}
		cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, path)), version)

		rows, stamp, err := db.LoadWorldFactsForFile(path, "deep")
		require.NoError(t, err)
		require.Contains(t, pythonFactNames(rows, "code_defines", 1), moduleIDForPath(path)+".kept")
		require.Contains(t, pythonFactNames(rows, "code_defines", 1), moduleIDForPath(path)+".body_error")
		require.NotContains(t, pythonFactNames(rows, "code_defines", 1), moduleIDForPath(path)+".unfinished")
		require.NotContains(t, pythonFactNames(rows, "function_scope", 1), "/unfinished")
		oldStamp, ok := strings.CutPrefix(stamp, pythonRecoveryDeepProjectionStamp)
		require.True(t, ok, stamp)
		badDeep := store.WorldFactInput{
			Predicate: "code_defines",
			Args:      []any{path, moduleIDForPath(path) + ".unfinished", core.MangleAtom("/function"), int64(3), int64(4)},
		}
		require.NoError(t, db.ReplaceWorldFactsForFile(path, "deep", oldStamp, append(rows, badDeep)))
		require.NoError(t, kernel.Assert(core.Fact{Predicate: badDeep.Predicate, Args: badDeep.Args}))
	}
	require.NoError(t, cache.Save())

	migrated, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, migrated.ChangedFiles, len(paths))
	for _, path := range paths {
		fast, _, err := db.LoadWorldFactsForFile(path, "fast")
		require.NoError(t, err)
		require.Contains(t, pythonFactNames(fast, "symbol_graph", 0), "func:kept")
		require.NotContains(t, pythonFactNames(fast, "symbol_graph", 0), "func:unfinished")
		prior, _, err := db.LoadWorldFactsForFile(path, "deep")
		require.NoError(t, err)
		require.Empty(t, prior)
	}
	for _, predicate := range []string{"symbol_graph", "code_defines"} {
		facts, err := kernel.Query(predicate)
		require.NoError(t, err)
		require.False(t, slices.ContainsFunc(facts, func(f core.Fact) bool {
			for _, arg := range f.Args {
				if strings.HasSuffix(types.ExtractString(arg), "unfinished") {
					return true
				}
			}
			return false
		}), "stale %s retained in the live kernel", predicate)
	}
	reparsed, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 1)
	require.NoError(t, err)
	require.Equal(t, len(paths), reparsed.FilesParsed)
	reused, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 1)
	require.NoError(t, err)
	require.Zero(t, reused.FilesParsed)
}

func pythonFactNames(rows []store.WorldFactInput, predicate string, arg int) []string {
	var names []string
	for _, row := range rows {
		if row.Predicate == predicate && len(row.Args) > arg {
			names = append(names, types.ExtractString(row.Args[arg]))
		}
	}
	return names
}
