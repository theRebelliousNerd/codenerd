package world

import (
	"path/filepath"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

func TestScriptTestClassificationThroughWorldAndImpact(t *testing.T) {
	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "tests")
	tests := []string{
		"jsx/component.test.jsx",
		"esm/module.spec.mjs",
		"common/worker.test.cjs",
		"typed/adapter.test.cts",
		"typed/parser.spec.mts",
		"src/__tests__/inventory.ts",
		"specs/page.spec.tsx",
		"specs/support.test.js",
	}
	const ordinary = "src/ordinary.mjs"
	paths := append(append([]string{}, tests...), ordinary)
	for _, path := range paths {
		writeWorkspaceFile(t, root, path, "function target() { return 1; }\nfunction test_target() { return target(); }\n")
	}
	writeWorkspaceFile(t, root, "fixtures/samples.test.json", "{}")

	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	options := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	require.True(t, full.Full)
	assertFastTest := func(path string, want bool) {
		t.Helper()
		facts, _, err := db.LoadWorldFactsForFile(path, "fast")
		require.NoError(t, err)
		flags := []string{}
		marked := false
		for _, fact := range facts {
			switch fact.Predicate {
			case "file_topology":
				flags = append(flags, types.ExtractString(fact.Args[4]))
			case "is_test_file":
				marked = true
			}
		}
		expectedFlag := "/false"
		if want {
			expectedFlag = "/true"
		}
		require.Equal(t, []string{expectedFlag}, flags, path)
		require.Equal(t, want, marked, path)
	}
	for _, path := range tests {
		assertFastTest(path, true)
	}
	assertFastTest(ordinary, false)
	assertFastTest("fixtures/samples.test.json", false)

	// Simulate unchanged files whose previous scan used older rules.
	const changed = "typed/adapter.test.cts"
	abs := physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(changed)))
	cache := NewFileCache(root)
	require.Contains(t, cache.Entries, abs)
	cache.markTestSymbols(abs, false)
	ordinaryAbs := physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(ordinary)))
	require.Contains(t, cache.Entries, ordinaryAbs)
	cache.markTestSymbols(ordinaryAbs, true)
	require.NoError(t, cache.Save())
	delta, err := scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	require.False(t, delta.Full)
	require.ElementsMatch(t, []string{abs, ordinaryAbs}, delta.ChangedFiles)
	assertFastTest(changed, true)
	assertFastTest(ordinary, false)
	quiet, err := scanner.Refresh(ctx, root, db, kernel, options)
	require.NoError(t, err)
	require.True(t, quiet.Unchanged)

	deep, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	builder := NewTestDependencyBuilder(kernelQuerier{kernel}, root)
	require.NoError(t, builder.Build(ctx))
	require.ElementsMatch(t, tests, builder.GetTestFiles())
	for _, path := range tests {
		module := moduleIDForPath(path)
		impact := builder.GetImpactedTests([]string{"fn:" + module + ".target"})
		require.Len(t, impact, 1, path)
		require.Equal(t, path, impact[0].TestFile)
		require.Equal(t, "fn:"+module+".test_target", impact[0].TestRef)
		require.Equal(t, "high", impact[0].Priority)
	}
	require.Empty(t, builder.GetImpactedTests([]string{"fn:ordinary.target"}))

	scope := NewFileScope(root)
	require.NoError(t, scope.Open(abs))
	var marked, testRefs []string
	for _, fact := range scope.ScopeFacts() {
		switch fact.Predicate {
		case "code_element":
			ref := types.ExtractString(fact.Args[0])
			if SymbolBareName(ref) == "test_target" {
				testRefs = append(testRefs, ref)
			}
		case "is_test_function":
			marked = append(marked, types.ExtractString(fact.Args[0]))
		}
	}
	// Scope includes the neighboring .mts file. Both fitted source refs
	// must carry the marker, and neither target helper may have one.
	require.ElementsMatch(t, []string{
		"ts:typed/adapter.test.cts:test_target",
		"ts:typed/parser.spec.mts:test_target",
	}, testRefs)
	require.ElementsMatch(t, testRefs, marked)

	// An ancestor outside the workspace must not make ordinary source a test.
	require.NoError(t, scope.Open(filepath.Join(root, filepath.FromSlash(ordinary))))
	var ordinaryRefs []string
	for _, fact := range scope.ScopeFacts() {
		require.NotEqual(t, "is_test_function", fact.Predicate, fact)
		if fact.Predicate == "code_element" {
			ordinaryRefs = append(ordinaryRefs, types.ExtractString(fact.Args[0]))
		}
	}
	require.Contains(t, ordinaryRefs, "ts:src/ordinary.mjs:test_target")

	fileFacts, err := NewCodeElementFacts(root).FileFacts(ordinary)
	require.NoError(t, err)
	require.NotEmpty(t, fileFacts)
	for _, fact := range fileFacts {
		require.NotEqual(t, "is_test_function", fact.Predicate, fact)
	}
}
