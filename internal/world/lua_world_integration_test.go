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

func TestLuaWorldRefreshMigratesOnlyLuaAndRetiresSourceRanges(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "scripts/tasks.lua"
	const bashPath = "scripts/unrelated.bash"
	const plainPath = "scripts/fixture.txt"
	const source = "local function prepare() end\nfunction M.sub:read() return self end\n"
	writeWorkspaceFile(t, root, path, source)
	writeWorkspaceFile(t, root, bashPath, "control() { :; }\n")
	writeWorkspaceFile(t, root, plainPath, source)
	databasePath := filepath.Join(t.TempDir(), "world.db")
	db, err := store.NewLocalStore(databasePath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, full.Full)

	abs := physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(path)))
	parser := DefaultParserFactory(root).GetParser(abs)
	require.NotNil(t, parser)
	require.Equal(t, "lua", parser.Language())
	elements, err := parser.Parse(abs, []byte(source))
	require.NoError(t, err)
	require.Len(t, elements, 2)
	require.Equal(t, path+":M.sub:read", elements[1].Ref)
	require.Equal(t, []ActionType{ActionView}, elements[1].Actions)
	require.Equal(t, "function M.sub:read() return self end", elements[1].Body)

	fast := func(file string) (string, []string) {
		t.Helper()
		rows, _, err := db.LoadWorldFactsForFile(file, "fast")
		require.NoError(t, err)
		var language string
		var refs []string
		for _, row := range rows {
			switch row.Predicate {
			case "file_topology":
				language = types.ExtractString(row.Args[2])
			case "symbol_graph":
				refs = append(refs, types.ExtractString(row.Args[0]))
			case "dependency_link", "code_calls":
				t.Fatalf("unexpected inferred declaration relation: %+v", row)
			}
		}
		return language, refs
	}
	lang, refs := fast(path)
	require.Equal(t, "/lua", lang)
	require.ElementsMatch(t, []string{path + ":prepare", path + ":M.sub:read"}, refs)
	_, refs = fast(plainPath)
	require.Empty(t, refs)

	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, path, path+":M.sub:read", 1)
	require.NoError(t, db.Close())
	db, err = store.NewLocalStore(databasePath)
	require.NoError(t, err)
	_, refs = fast(path)
	require.ElementsMatch(t, []string{path + ":prepare", path + ":M.sub:read"}, refs)

	cache := NewFileCache(root)
	cache.markCompiledSymbols(abs, 0)
	require.NoError(t, cache.Save())
	migrated, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Equal(t, []string{abs}, migrated.ChangedFiles)
	steady, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, steady.Unchanged)
	_, refs = fast(bashPath)
	require.Equal(t, []string{bashPath + ":control"}, refs)

	stat, err := os.Stat(abs)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(abs, []byte(strings.Replace(source, "read", "load", 1)), 0o644))
	require.NoError(t, os.Chtimes(abs, stat.ModTime(), stat.ModTime()))
	changed, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Equal(t, []string{abs}, changed.ChangedFiles)
	_, refs = fast(path)
	require.ElementsMatch(t, []string{path + ":prepare", path + ":M.sub:load"}, refs)
	findCompiledDefinition(t, kernel, path, path+":M.sub:read", 0)

	deep, err = EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, path, path+":M.sub:load", 1)
	require.NoError(t, os.Remove(abs))
	_, err = scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	lang, refs = fast(path)
	require.Empty(t, lang)
	require.Empty(t, refs)
	findCompiledDefinition(t, kernel, path, path+":M.sub:load", 0)
}
