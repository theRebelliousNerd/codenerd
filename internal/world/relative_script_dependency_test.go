package world

import (
	"path/filepath"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

func TestRelativeScriptDependenciesUseSourceDialect(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"app.ts":         "import './widget.js'; import './x.mjs'; import './y.cjs'; import './wrong.mjs';",
		"app.js":         "import './widget.js'; import './only-source.js'; import './implicit';",
		"strict.mts":     "import './implicit'; import './x.mjs';",
		"common.cts":     "import './implicit'; import './y.cjs';",
		"require.js":     "require('./implicit');",
		"mixed.js":       "import './widget.js'; require('./implicit');",
		"authored.ts":    "// require('./only-source.js')\nexport * from\n './widget.js';\nimport(\n './x.mjs'\n);",
		"widget.js":      "export const widget = 1;",
		"widget.ts":      "export const widget = 2;",
		"only-source.ts": "export const hidden = 3;",
		"wrong.ts":       "export {};",
		"x.mts":          "export {};",
		"x.mjs":          "export {};",
		"y.cts":          "export {};",
		"y.cjs":          "module.exports = {};",
		"implicit.ts":    "export {};",
	}
	for path, source := range files {
		writeWorkspaceFile(t, root, path, source)
	}
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	refresh := func() {
		_, err := scanner.Refresh(t.Context(), root, db, kernel, opts)
		require.NoError(t, err)
	}
	expect := func(from string, want ...string) {
		t.Helper()
		rows, _, err := db.LoadWorldFactsForFile(from, "fast")
		require.NoError(t, err)
		var got []string
		for _, row := range rows {
			if row.Predicate == "import_unit" {
				got = append(got, types.ExtractString(row.Args[1]))
			}
		}
		require.ElementsMatch(t, want, got, from)
	}

	refresh()
	expect("app.ts", "widget.ts", "x.mts", "y.cts")
	expect("app.js", "widget.js")
	expect("strict.mts", "x.mts")
	expect("common.cts", "implicit.ts", "y.cts")
	expect("require.js", "implicit.ts")
	expect("mixed.js", "widget.js")
	expect("authored.ts", "widget.ts", "x.mts")

	// Simulate a pre-upgrade cache at the same source bytes. It recorded
	// require and static imports with one indistinguishable token.
	const commonJS = "require.js"
	rows, fingerprint, err := db.LoadWorldFactsForFile(commonJS, "fast")
	require.NoError(t, err)
	for i, row := range rows {
		if row.Predicate == "dependency_link" {
			rows[i].Args[1] = "mod:./implicit"
		}
	}
	require.NoError(t, db.ReplaceWorldFactsForFile(commonJS, "fast", fingerprint, rows))
	cache := NewFileCache(root)
	cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, commonJS)), 0)
	require.NoError(t, cache.Save())
	migrated, err := scanner.Refresh(t.Context(), root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, migrated.ChangedFiles, 1)
	rows, _, err = db.LoadWorldFactsForFile(commonJS, "fast")
	require.NoError(t, err)
	require.Contains(t, rows, store.WorldFactInput{
		Predicate: "dependency_link", Args: []any{commonJS, "mod:require:./implicit", "./implicit"},
	})
	expect(commonJS, "implicit.ts")

	writeWorkspaceFile(t, root, "tsconfig.json", `{"extends":"./base"}`)
	writeWorkspaceFile(t, root, "base.json", `{"compilerOptions":{"moduleResolution":"bundler"}}`)
	refresh()
	expect("strict.mts", "x.mts", "implicit.ts")
	writeWorkspaceFile(t, root, "base.json", `{"compilerOptions":{"moduleResolution":"nodenext"}}`)
	refresh()
	expect("strict.mts", "x.mts")
}
