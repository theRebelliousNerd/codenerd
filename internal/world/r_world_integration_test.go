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

func TestRWorldRefreshVersionsAndRetiresWrittenRanges(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "src/Tasks.R"
	const controlPath = "src/control.bash"
	const source = "prepare <- function(x) {\n  x\n}\n(function(x) x + 1) -> calculate\n"
	writeWorkspaceFile(t, root, path, source)
	writeWorkspaceFile(t, root, controlPath, "other() { :; }\n")
	absolute := physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(path)))

	parser := DefaultParserFactory(root).GetParser(absolute)
	require.NotNil(t, parser)
	require.Equal(t, "r", parser.Language())
	elements, err := parser.Parse(absolute, []byte(source))
	require.NoError(t, err)
	require.Len(t, elements, 2)
	require.Equal(t, path+":calculate", elements[1].Ref)
	require.Equal(t, []ActionType{ActionView}, elements[1].Actions)
	require.Equal(t, "(function(x) x + 1) -> calculate", elements[1].Body)

	databasePath := filepath.Join(t.TempDir(), "world.db")
	db, err := store.NewLocalStore(databasePath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	options := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	require.True(t, full.Full)

	fast := func(file string) (string, []string) {
		t.Helper()
		rows, _, err := db.LoadWorldFactsForFile(file, "fast")
		require.NoError(t, err)
		var lang string
		var refs []string
		for _, row := range rows {
			switch row.Predicate {
			case "file_topology":
				lang = types.ExtractString(row.Args[2])
			case "symbol_graph":
				refs = append(refs, types.ExtractString(row.Args[0]))
			case "dependency_link", "code_calls":
				t.Fatalf("unexpected R inference: %+v", row)
			}
		}
		return lang, refs
	}
	deep := func(wantName string) {
		t.Helper()
		result, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
		require.NoError(t, err)
		require.NoError(t, ApplyDeepResult(kernel, db, result))
		findCompiledDefinition(t, kernel, path, path+":"+wantName, 1)
		rows, fingerprint, err := db.LoadWorldFactsForFile(path, "deep")
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(fingerprint, rSymbolStamp), fingerprint)
		require.Contains(t, rows, store.WorldFactInput{
			Predicate: "code_defines",
			Args:      []any{path, path + ":" + wantName, core.MangleAtom("/function"), int64(1), int64(3)},
		})
	}
	lang, refs := fast(path)
	require.Equal(t, "/r", lang)
	require.ElementsMatch(t, []string{path + ":prepare", path + ":calculate"}, refs)
	deep("prepare")
	require.NoError(t, db.Close())
	db, err = store.NewLocalStore(databasePath)
	require.NoError(t, err)
	_, refs = fast(path)
	require.ElementsMatch(t, []string{path + ":prepare", path + ":calculate"}, refs)

	cache := NewFileCache(root)
	cache.markCompiledSymbols(absolute, 0)
	require.NoError(t, cache.Save())
	legacy, _, err := db.LoadWorldFactsForFile(path, "deep")
	require.NoError(t, err)
	require.NoError(t, db.ReplaceWorldFactsForFile(path, "deep", "legacy", legacy))
	migrated, err := scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	require.Equal(t, []string{absolute}, migrated.ChangedFiles)
	retired, _, err := db.LoadWorldFactsForFile(path, "deep")
	require.NoError(t, err)
	require.Empty(t, retired)
	findCompiledDefinition(t, kernel, path, path+":prepare", 0)
	deep("prepare")
	_, refs = fast(controlPath)
	require.Equal(t, []string{controlPath + ":other"}, refs)

	stat, err := os.Stat(absolute)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(absolute, []byte(strings.Replace(source, "prepare", "preview", 1)), 0o600))
	require.NoError(t, os.Chtimes(absolute, stat.ModTime(), stat.ModTime()))
	changed, err := scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	require.Equal(t, []string{absolute}, changed.ChangedFiles)
	_, refs = fast(path)
	require.ElementsMatch(t, []string{path + ":preview", path + ":calculate"}, refs)
	findCompiledDefinition(t, kernel, path, path+":prepare", 0)
	deep("preview")

	require.NoError(t, os.Remove(absolute))
	_, err = scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	_, refs = fast(path)
	require.Empty(t, refs)
	findCompiledDefinition(t, kernel, path, path+":preview", 0)
}
