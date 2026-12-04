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

func TestAstroWorldPublishesOnlyCompleteSourceRegions(t *testing.T) {
	const path = "web/Panel.ASTRO"
	const tag = "<p title=\"a  b\">\r\nc  d\r\n</p>"
	const source = "---\r\nconst value = 1;\r\n---\r\n" + tag + "\r\n"
	const ref = path + ":element.p"
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{path: source}, stamp, stamp)
	parser := DefaultParserFactory(root).GetParser(path)
	require.NotNil(t, parser)
	require.Equal(t, codemodel.LangAstro, parser.Language())
	absolute := filepath.Join(root, filepath.FromSlash(path))
	scope, err := parser.Parse(absolute, []byte(source))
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
	scanner := NewScanner()
	refresh := func() {
		t.Helper()
		_, err := scanner.Refresh(ctx, root, db, kernel, IncrementalOptions{})
		require.NoError(t, err)
	}
	fastRefs := func() []string {
		t.Helper()
		fast, _, err := db.LoadWorldFactsForFile(path, "fast")
		require.NoError(t, err)
		var ids []string
		for _, fact := range fast {
			if fact.Predicate == "symbol_graph" {
				ids = append(ids, types.ExtractString(fact.Args[0]))
			}
		}
		return ids
	}
	publishDeep := func() []store.WorldFactInput {
		t.Helper()
		deep, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
		require.NoError(t, err)
		require.NoError(t, ApplyDeepResult(kernel, db, deep))
		rows, _, err := db.LoadWorldFactsForFile(path, "deep")
		require.NoError(t, err)
		return rows
	}
	refresh()
	require.ElementsMatch(t, []string{path + ":frontmatter", ref}, fastRefs())
	require.Contains(t, publishDeep(), store.WorldFactInput{
		Predicate: "code_defines",
		Args:      []any{path, ref, core.MangleAtom("/astro_element"), int64(4), int64(6)},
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
	require.Equal(t, codemodel.Fingerprint(codemodel.LangAstro, source), before[path+":header"])
	require.Equal(t, codemodel.Fingerprint(codemodel.LangAstro, tag), before[ref])
	for _, edit := range []struct{ old, new string }{{"a  b", "a \tb"}, {"c  d", "c \td"}, {"c  d\r\n", "c  d\n"}} {
		writeSpecFile(t, root, path, strings.Replace(source, edit.old, edit.new, 1), stamp, stamp)
		after := snapshot()
		for _, key := range []string{path + ":header", ref} {
			require.NotEmpty(t, after[key])
			require.NotEqual(t, before[key], after[key])
		}
		require.Equal(t, before[path+":frontmatter"], after[path+":frontmatter"])
	}

	const unsupported = "<title><p>text</p></title><aside>after</aside>"
	writeSpecFile(t, root, path, unsupported, stamp, stamp)
	refresh()
	require.Empty(t, fastRefs())
	findCompiledDefinition(t, kernel, path, ref, 0)
	require.Empty(t, publishDeep())
	require.Empty(t, snapshot()[ref])
}
