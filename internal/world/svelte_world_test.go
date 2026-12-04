package world

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"

	"github.com/stretchr/testify/require"
)

func TestSvelteWorldRegionsAndExactSpecFingerprints(t *testing.T) {
	const path = "web/Panel.SVELTE"
	const tag = "<p title=\"a  b\">\r\nc  d\r\n</p>"
	const source = "<script>let choice = true;</script>\r\n" + tag + "\r\n"
	const ref = path + ":element.p"
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{path: source}, stamp, stamp)
	parser := DefaultParserFactory(root).GetParser(path)
	require.NotNil(t, parser)
	require.Equal(t, codemodel.LangSvelte, parser.Language())
	scope, err := parser.Parse(filepath.Join(root, filepath.FromSlash(path)), []byte(source))
	require.NoError(t, err)
	require.Len(t, scope, 2)
	require.Equal(t, ref, scope[1].Ref)
	require.Equal(t, []ActionType{ActionView}, scope[1].Actions)

	ctx := t.Context()
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	_, err = NewScanner().Refresh(ctx, root, db, kernel, IncrementalOptions{})
	require.NoError(t, err)
	fast, _, err := db.LoadWorldFactsForFile(path, "fast")
	require.NoError(t, err)
	var ids []string
	for _, fact := range fast {
		if fact.Predicate == "symbol_graph" {
			ids = append(ids, types.ExtractString(fact.Args[0]))
		}
	}
	require.ElementsMatch(t, []string{path + ":script", ref}, ids)
	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	rows, _, err := db.LoadWorldFactsForFile(path, "deep")
	require.NoError(t, err)
	require.Contains(t, rows, store.WorldFactInput{
		Predicate: "code_defines",
		Args:      []any{path, ref, core.MangleAtom("/svelte_element"), int64(2), int64(4)},
	})

	index := NewStructureIndex(root)
	snapshot := func() map[string]string {
		t.Helper()
		elements, _, _, _, err := index.SpecSnapshot(ctx, nil)
		require.NoError(t, err)
		prints := make(map[string]string, len(elements))
		for _, element := range elements {
			prints[element.Ref] = element.Fingerprint
		}
		return prints
	}
	before := snapshot()
	require.Equal(t, codemodel.Fingerprint(codemodel.LangSvelte, source), before[path+":header"])
	require.Equal(t, codemodel.Fingerprint(codemodel.LangSvelte, tag), before[ref])
	for _, edit := range []struct{ old, new string }{{"a  b", "a b"}, {"c  d", "c d"}, {"c  d\r\n", "c  d\n"}} {
		writeSpecFile(t, root, path, strings.Replace(source, edit.old, edit.new, 1), stamp, stamp)
		after := snapshot()
		for key, prior := range before {
			current := after[key]
			require.NotEmpty(t, current)
			if key == ref || key == path+":header" {
				require.NotEqual(t, prior, current)
			} else {
				require.Equal(t, prior, current)
			}
		}
	}
}
