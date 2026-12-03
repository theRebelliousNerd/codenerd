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

func TestKotlinWorldScanRetiresStaleSourceRanges(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "src/Worker.kt"
	const script = "build.kts"
	const source = "package sample\n\ninterface Reader { fun read(): kotlin.String fun count(): Int }\nclass Worker {\n    fun oldName() = 17\n}\n"
	const oldRef = path + ":Worker.oldName"
	const interfaceRef = path + ":Reader.count"
	writeWorkspaceFile(t, root, path, source)
	writeWorkspaceFile(t, root, script, "val tasks = listOf(\"docs\")\n")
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
	for file, ref := range map[string]string{path: oldRef, script: script + ":tasks"} {
		facts, _, err := db.LoadWorldFactsForFile(file, "fast")
		require.NoError(t, err)
		require.True(t, slices.ContainsFunc(facts, func(f store.WorldFactInput) bool {
			return f.Predicate == "symbol_graph" && types.ExtractString(f.Args[0]) == ref
		}), file)
		require.True(t, slices.ContainsFunc(facts, func(f store.WorldFactInput) bool {
			return f.Predicate == "file_topology" && types.ExtractString(f.Args[2]) == "/kotlin"
		}), file)
	}

	fast, _, err := db.LoadWorldFactsForFile(path, "fast")
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(fast, func(f store.WorldFactInput) bool {
		return f.Predicate == "symbol_graph" && types.ExtractString(f.Args[0]) == interfaceRef &&
			types.ExtractString(f.Args[4]) == "fun count(): Int"
	}))

	// The preceding extractor version had this file hash but could not
	// index the adjacent declarations. A migration must run on equal bytes.
	abs := physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(path)))
	cache := NewFileCache(root)
	cache.markCompiledSymbols(abs, compiledSymbolVersion)
	require.NoError(t, cache.Save())
	reindexed, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, reindexed.ChangedFiles, 1)

	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, path, oldRef, 1)
	findCompiledDefinition(t, kernel, path, interfaceRef, 1)
	cached, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.Zero(t, cached.FilesParsed)
	index := NewStructureIndex(root)
	_, callers, stats, err := index.Callers(ctx, oldRef)
	require.NoError(t, err)
	require.Empty(t, callers)
	require.NotEmpty(t, stats.Deficits)

	info, err := os.Stat(abs)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(abs, []byte(strings.Replace(source, "oldName", "newName", 1)), 0o644))
	require.NoError(t, os.Chtimes(abs, info.ModTime(), info.ModTime()))
	refresh, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, refresh.ChangedFiles, 1)
	findCompiledDefinition(t, kernel, path, oldRef, 0)
	const newRef = path + ":Worker.newName"
	findCompiledDefinition(t, kernel, path, newRef, 0)
	deep, err = EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, path, newRef, 1)
}
