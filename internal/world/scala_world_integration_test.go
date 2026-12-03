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

func TestScalaWorldRefreshMigratesOnlyScalaAndRetiresSourceRanges(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "src/Tasks.scala"
	const bashPath = "src/unrelated.bash"
	const plainPath = "src/fixture.txt"
	const source = "package demo\ntrait Reader { def prepare(): Int }\nobject Service { def read(): Int = 1 }\n"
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
	require.Equal(t, "scala", parser.Language())
	elements, err := parser.Parse(abs, []byte(source))
	require.NoError(t, err)
	require.Len(t, elements, 4)
	require.Equal(t, path+":demo.Service#object.read", elements[3].Ref)
	require.Equal(t, []ActionType{ActionView}, elements[3].Actions)
	require.Equal(t, "def read(): Int = 1", elements[3].Body)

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
	require.Equal(t, "/scala", lang)
	require.ElementsMatch(t, []string{path + ":demo.Reader", path + ":demo.Reader.prepare", path + ":demo.Service#object", path + ":demo.Service#object.read"}, refs)
	_, refs = fast(plainPath)
	require.Empty(t, refs)

	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, path, path+":demo.Service#object.read", 1)
	require.NoError(t, db.Close())
	db, err = store.NewLocalStore(databasePath)
	require.NoError(t, err)
	_, refs = fast(path)
	require.ElementsMatch(t, []string{path + ":demo.Reader", path + ":demo.Reader.prepare", path + ":demo.Service#object", path + ":demo.Service#object.read"}, refs)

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
	require.ElementsMatch(t, []string{path + ":demo.Reader", path + ":demo.Reader.prepare", path + ":demo.Service#object", path + ":demo.Service#object.load"}, refs)
	findCompiledDefinition(t, kernel, path, path+":demo.Service#object.read", 0)

	deep, err = EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, path, path+":demo.Service#object.load", 1)
	require.NoError(t, os.Remove(abs))
	_, err = scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	lang, refs = fast(path)
	require.Empty(t, lang)
	require.Empty(t, refs)
	findCompiledDefinition(t, kernel, path, path+":demo.Service#object.load", 0)
}
