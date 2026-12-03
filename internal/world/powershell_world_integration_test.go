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

func TestPowerShellWorldRefreshVersionsAndRetiresWrittenRanges(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const script = "scripts/Tasks.PS1"
	const module = "scripts/Helpers.psm1"
	const control = "scripts/Untyped.psd1"
	const scriptSource = "function Prepare-Task {\r\n    'café'\r\n}\r\n"
	const moduleSource = "filter script:Read-Task { $_ }\n"
	writeWorkspaceFile(t, root, script, scriptSource)
	writeWorkspaceFile(t, root, module, moduleSource)
	writeWorkspaceFile(t, root, control, moduleSource)
	absolute := physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(script)))
	factory := DefaultParserFactory(root)
	for path, name := range map[string]string{script: "Prepare-Task", module: "script:Read-Task"} {
		input := filepath.Join(root, filepath.FromSlash(path))
		parser := factory.GetParser(input)
		require.NotNil(t, parser)
		require.Equal(t, "powershell", parser.Language())
		data, err := os.ReadFile(input)
		require.NoError(t, err)
		elements, err := parser.Parse(input, data)
		require.NoError(t, err)
		require.Len(t, elements, 1)
		require.Equal(t, path+":"+name, elements[0].Ref)
		require.Equal(t, []ActionType{ActionView}, elements[0].Actions)
	}
	require.Nil(t, factory.GetParser(control))

	database := filepath.Join(t.TempDir(), "world.db")
	db, err := store.NewLocalStore(database)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	options := IncrementalOptions{SkipWhenUnchanged: true}
	initial, err := scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	require.True(t, initial.Full)

	assertFast := func(path, language string, refs ...string) {
		t.Helper()
		rows, _, err := db.LoadWorldFactsForFile(path, "fast")
		require.NoError(t, err)
		var actualLang string
		var actualRefs []string
		for _, row := range rows {
			switch row.Predicate {
			case "file_topology":
				actualLang = types.ExtractString(row.Args[2])
			case "symbol_graph":
				require.Equal(t, "/unknown", types.ExtractString(row.Args[2]))
				actualRefs = append(actualRefs, types.ExtractString(row.Args[0]))
			case "dependency_link", "code_calls":
				t.Fatalf("unexpected inferred PowerShell relation: %+v", row)
			}
		}
		require.Equal(t, language, actualLang)
		require.ElementsMatch(t, refs, actualRefs)
	}
	assertDeep := func(ref string) {
		t.Helper()
		result, err := EnsureDeepFactsInRoot(ctx, root, []string{script}, db, 1)
		require.NoError(t, err)
		require.NoError(t, ApplyDeepResult(kernel, db, result))
		findCompiledDefinition(t, kernel, script, ref, 1)
		rows, stamp, err := db.LoadWorldFactsForFile(script, "deep")
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(stamp, "powershell1|"), stamp)
		require.Equal(t, []store.WorldFactInput{{
			Predicate: "code_defines",
			Args:      []any{script, ref, core.MangleAtom("/function"), int64(1), int64(3)},
		}}, rows)
	}
	const original = script + ":Prepare-Task"
	const replacement = script + ":Preview-Task"
	assertFast(script, "/powershell", original)
	assertFast(module, "/powershell", module+":script:Read-Task")
	require.False(t, IsDeepMappablePath(control))
	assertDeep(original)
	require.NoError(t, db.Close())
	db, err = store.NewLocalStore(database)
	require.NoError(t, err)
	assertFast(script, "/powershell", original)

	cache := NewFileCache(root)
	cache.markCompiledSymbols(absolute, 0)
	require.NoError(t, cache.Save())
	legacyRows, _, err := db.LoadWorldFactsForFile(script, "deep")
	require.NoError(t, err)
	require.NoError(t, db.ReplaceWorldFactsForFile(script, "deep", "legacy", legacyRows))
	migrated, err := scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	require.Equal(t, []string{absolute}, migrated.ChangedFiles)
	findCompiledDefinition(t, kernel, script, original, 0)
	retired, _, err := db.LoadWorldFactsForFile(script, "deep")
	require.NoError(t, err)
	require.Empty(t, retired)
	assertDeep(original)

	info, err := os.Stat(absolute)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(absolute, []byte(strings.Replace(scriptSource, "Prepare", "Preview", 1)), 0o600))
	require.NoError(t, os.Chtimes(absolute, info.ModTime(), info.ModTime()))
	updated, err := scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	require.Equal(t, []string{absolute}, updated.ChangedFiles)
	assertFast(script, "/powershell", replacement)
	findCompiledDefinition(t, kernel, script, original, 0)
	assertDeep(replacement)

	require.NoError(t, os.Remove(absolute))
	_, err = scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	assertFast(script, "")
	assertFast(module, "/powershell", module+":script:Read-Task")
	findCompiledDefinition(t, kernel, script, replacement, 0)
}
