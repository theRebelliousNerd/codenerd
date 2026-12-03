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

func TestBashWorldRefreshReplacesPerFileDeclarationEvidence(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "scripts/tasks.bash"
	const generic = "scripts/tasks.sh"
	const source = "prepare() { :; }\nfunction describe { :; }\n"
	writeWorkspaceFile(t, root, path, source)
	writeWorkspaceFile(t, root, generic, source)
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, full.Full)

	factory := DefaultParserFactory(root)
	abs := physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(path)))
	parser := factory.GetParser(abs)
	require.NotNil(t, parser)
	elements, err := parser.Parse(abs, []byte(source))
	require.NoError(t, err)
	require.Len(t, elements, 2)
	require.Equal(t, path+":prepare", elements[0].Ref)
	require.Equal(t, []ActionType{ActionView}, elements[0].Actions)
	require.Equal(t, "prepare() { :; }", elements[0].Body)

	readFast := func(file string) (string, []string) {
		t.Helper()
		rows, _, err := db.LoadWorldFactsForFile(file, "fast")
		require.NoError(t, err)
		var language string
		var symbols []string
		for _, row := range rows {
			switch row.Predicate {
			case "file_topology":
				language = types.ExtractString(row.Args[2])
			case "symbol_graph":
				symbols = append(symbols, types.ExtractString(row.Args[0]))
			case "dependency_link", "code_calls":
				t.Fatalf("unexpected inferred relation: %+v", row)
			}
		}
		return language, symbols
	}
	lang, symbols := readFast(path)
	require.Equal(t, "/bash", lang)
	require.ElementsMatch(t, []string{path + ":prepare", path + ":describe"}, symbols)
	lang, symbols = readFast(generic)
	require.Equal(t, "/shell", lang)
	require.Empty(t, symbols)

	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, path, path+":prepare", 1)

	// A checkout scanned before Bash declaration support recorded no symbol
	// projection. Refresh its unchanged source exactly once.
	cache := NewFileCache(root)
	cache.markCompiledSymbols(abs, 0)
	require.NoError(t, cache.Save())
	migrated, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Equal(t, []string{abs}, migrated.ChangedFiles)
	steady, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, steady.Unchanged)

	stat, err := os.Stat(abs)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(abs, []byte(strings.Replace(source, "prepare", "collect", 1)), 0o644))
	require.NoError(t, os.Chtimes(abs, stat.ModTime(), stat.ModTime()))
	modified, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Equal(t, []string{abs}, modified.ChangedFiles)
	_, symbols = readFast(path)
	require.ElementsMatch(t, []string{path + ":collect", path + ":describe"}, symbols)
	findCompiledDefinition(t, kernel, path, path+":prepare", 0)

	require.NoError(t, os.Remove(abs))
	_, err = scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	lang, symbols = readFast(path)
	require.Empty(t, lang)
	require.Empty(t, symbols)
}
