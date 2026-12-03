package world

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

func TestSwiftWorldScanIdentityAndStaleDeepRange(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "Sources/Worker.swift"
	const text = "enum Outer { enum Failure<T: Error>: Error { case wrapped(T) } }\nenum ReadFailure: Error { case unavailable }\nstruct Worker { func oldName() async throws(Outer.Failure<ReadFailure>) -> Int { 17 } }\n"
	const oldRef = path + ":Worker.oldName"
	writeWorkspaceFile(t, root, path, text)
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	defer db.Close()
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, full.Full)
	fast, _, err := db.LoadWorldFactsForFile(path, "fast")
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(fast, func(f store.WorldFactInput) bool {
		return f.Predicate == "symbol_graph" && types.ExtractString(f.Args[0]) == oldRef &&
			strings.Contains(types.ExtractString(f.Args[4]), "async throws(Outer.Failure<ReadFailure>)")
	}))
	require.True(t, slices.ContainsFunc(fast, func(f store.WorldFactInput) bool {
		return f.Predicate == "file_topology" && types.ExtractString(f.Args[2]) == "/swift"
	}))
	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, path, oldRef, 1)

	index := NewStructureIndex(root)
	_, calls, stats, err := index.Callees(ctx, oldRef)
	require.NoError(t, err)
	require.Empty(t, calls)
	require.NotEmpty(t, stats.Deficits)

	abs := physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(path)))
	cache := NewFileCache(root)
	cache.markCompiledSymbols(abs, compiledSymbolVersion-1)
	require.NoError(t, cache.Save())
	migrated, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Equal(t, []string{abs}, migrated.ChangedFiles)
	st, err := os.Stat(abs)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(abs, []byte(strings.Replace(text, "oldName", "newName", 1)), 0o644))
	require.NoError(t, os.Chtimes(abs, st.ModTime(), st.ModTime()))
	changed, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, changed.ChangedFiles, 1)
	findCompiledDefinition(t, kernel, path, oldRef, 0)
	const newRef = path + ":Worker.newName"
	findCompiledDefinition(t, kernel, path, newRef, 0)
	deep, err = EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, path, newRef, 1)
}
