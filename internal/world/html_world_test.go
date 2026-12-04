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

func TestHTMLWorldSourceFactsAndSpecFingerprints(t *testing.T) {
	const html = "web/page.html"
	const htm = "web/fragment.HTM"
	const tag = "<main id=panel title=\"a  b\">\r\nc  d\r\n</main>"
	const source = "<!doctype html>\r\n" + tag + "\r\n<header>Heading</header>"
	const ref = html + ":main#panel"
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{html: source, htm: "<input id=query>"}, stamp, stamp)
	factory := DefaultParserFactory(root)
	parser := factory.GetParser(htm)
	require.NotNil(t, parser)
	require.Equal(t, codemodel.LangHTML, parser.Language())
	scope, err := factory.GetParser(html).Parse(filepath.Join(root, filepath.FromSlash(html)), []byte(source))
	require.NoError(t, err)
	require.Len(t, scope, 2)
	require.Equal(t, ref, scope[0].Ref)
	require.Equal(t, []ActionType{ActionView}, scope[0].Actions)

	ctx := t.Context()
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	_, err = NewScanner().Refresh(ctx, root, db, kernel, IncrementalOptions{})
	require.NoError(t, err)
	for path, expected := range map[string][]string{html: {ref, html + ":header@1"}, htm: {htm + ":input#query"}} {
		fast, _, err := db.LoadWorldFactsForFile(path, "fast")
		require.NoError(t, err)
		var symbols []string
		for _, fact := range fast {
			if fact.Predicate == "symbol_graph" {
				require.Equal(t, "/html_element", types.ExtractString(fact.Args[1]))
				symbols = append(symbols, types.ExtractString(fact.Args[0]))
			}
		}
		require.ElementsMatch(t, expected, symbols)
	}
	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{html}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	rows, version, err := db.LoadWorldFactsForFile(html, "deep")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(version, "html1|"), version)
	require.ElementsMatch(t, []store.WorldFactInput{
		{Predicate: "code_defines", Args: []any{html, ref, core.MangleAtom("/html_element"), int64(2), int64(4)}},
		{Predicate: "code_defines", Args: []any{html, html + ":header@1", core.MangleAtom("/html_element"), int64(5), int64(5)}},
	}, rows)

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
	require.Equal(t, codemodel.Fingerprint(codemodel.LangHTML, source), before[html+":header"])
	require.Equal(t, codemodel.Fingerprint(codemodel.LangHTML, tag), before[ref])
	require.Equal(t, codemodel.Fingerprint(codemodel.LangHTML, "<header>Heading</header>"), before[html+":header@1"])
	for _, edit := range []struct{ old, new string }{{"a  b", "a b"}, {"c  d", "c d"}, {"c  d\r\n", "c  d\n"}} {
		changed := strings.Replace(source, edit.old, edit.new, 1)
		writeSpecFile(t, root, html, changed, stamp, stamp)
		after := snapshot()
		for _, key := range []string{html + ":header", ref} {
			require.NotEmpty(t, after[key])
			require.NotEqual(t, before[key], after[key])
		}
	}
}
