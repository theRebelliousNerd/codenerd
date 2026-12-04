package world

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/world/codemodel"

	"github.com/stretchr/testify/require"
)

func TestVueBlocksThroughWorldRefreshAndDeepScan(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "components/Card.vue"
	const source = "<template><p>hi</p></template>\r\n<script setup>\r\nconst nested = 42\r\n</script>\r\n"
	writeWorkspaceFile(t, root, path, source)
	abs := physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(path)))
	parser := DefaultParserFactory(root).GetParser(abs)
	require.NotNil(t, parser)
	elements, err := parser.Parse(abs, []byte(source))
	require.NoError(t, err)
	require.Len(t, elements, 2)
	require.Equal(t, path+":script_setup", elements[1].Ref)
	require.Equal(t, []ActionType{ActionView}, elements[1].Actions)

	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	options := IncrementalOptions{SkipWhenUnchanged: true}
	_, err = scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)

	checkFast := func(scriptRef string) {
		t.Helper()
		rows, _, err := db.LoadWorldFactsForFile(path, "fast")
		require.NoError(t, err)
		var refs []any
		for _, row := range rows {
			switch row.Predicate {
			case "symbol_graph":
				refs = append(refs, row.Args[0])
			case "dependency_link", "code_calls":
				t.Fatalf("unexpected Vue relation %v", row)
			}
		}
		require.ElementsMatch(t, []any{path + ":template", scriptRef}, refs)
	}
	checkDeep := func(scriptRef string) {
		t.Helper()
		result, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
		require.NoError(t, err)
		require.NoError(t, ApplyDeepResult(kernel, db, result))
		rows, _, err := db.LoadWorldFactsForFile(path, "deep")
		require.NoError(t, err)
		require.ElementsMatch(t, []store.WorldFactInput{
			{Predicate: "code_defines", Args: []any{path, path + ":template", core.MangleAtom("/vue_template"), int64(1), int64(1)}},
			{Predicate: "code_defines", Args: []any{path, scriptRef, core.MangleAtom("/vue_script"), int64(2), int64(4)}},
		}, rows)
	}
	checkFast(path + ":script_setup")
	checkDeep(path + ":script_setup")

	info, err := os.Stat(abs)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(abs, []byte(strings.Replace(source, "setup", "other", 1)), 0o600))
	require.NoError(t, os.Chtimes(abs, info.ModTime(), info.ModTime()))
	_, err = scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	rows, _, err := db.LoadWorldFactsForFile(path, "deep")
	require.NoError(t, err)
	require.Empty(t, rows)
	checkFast(path + ":script")
	checkDeep(path + ":script")
}

func TestVueBlockSpecSnapshotFingerprintsRawSource(t *testing.T) {
	const path = "components/Card.vue"
	const template = "<template>\r<h1>two  spaces</h1>\r\n</template>"
	const script = "<script setup>\r\nconst msg = `two  spaces`\r\n</script>"
	const source = "<!-- é -->\r\n" + template + "\r\n" + script + "\r\n"
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{path: source}, stamp, stamp)
	index := NewStructureIndex(root)
	snapshot := func() map[string]string {
		t.Helper()
		result, _, _, _, err := index.SpecSnapshot(t.Context(), nil)
		require.NoError(t, err)
		byRef := make(map[string]string)
		for _, element := range result {
			byRef[element.Ref] = element.Fingerprint
		}
		return byRef
	}
	before := snapshot()
	require.Equal(t, codemodel.Fingerprint(codemodel.LangVue, source), before[path+":header"])
	require.Equal(t, codemodel.Fingerprint(codemodel.LangVue, template), before[path+":template"])
	require.Equal(t, codemodel.Fingerprint(codemodel.LangVue, script), before[path+":script_setup"])
	edited := strings.Replace(source, "`two  spaces`\r\n", "`two spaces`\n", 1)
	writeSpecFile(t, root, path, edited, stamp, stamp)
	after := snapshot()
	require.Equal(t, before[path+":template"], after[path+":template"])
	require.NotEqual(t, before[path+":script_setup"], after[path+":script_setup"])
	require.NotEqual(t, before[path+":header"], after[path+":header"])
}
