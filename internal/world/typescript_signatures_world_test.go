package world

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

func TestTypeScriptSignatureVisibilityUsesNames(t *testing.T) {
	parser := NewTreeSitterParser()
	defer parser.Close()
	const file = "api.d.ts"
	source := []byte("export declare function external(): void;\ndeclare function local(): void;\n")
	facts, err := parser.ParseTypeScript(file, source)
	require.NoError(t, err)
	got := make(map[string]types.MangleAtom)
	for _, fact := range facts {
		if fact.Predicate != "symbol_graph" || types.ExtractString(fact.Args[1]) != "/function_signature" {
			continue
		}
		visibility, ok := fact.Args[2].(types.MangleAtom)
		require.Truef(t, ok, "visibility for %v has type %T", fact.Args[0], fact.Args[2])
		got[types.ExtractString(fact.Args[0])] = visibility
	}
	require.Equal(t, map[string]types.MangleAtom{
		file + ":signature external": "/public",
		file + ":signature local":    "/private",
	}, got)
}

func TestTypeScriptSignatureWorldProjectionAndCache(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const file = "api.d.ts"
	const ref = file + ":signature compute"
	writeWorkspaceFile(t, root, file, "export declare function compute(value: number): number;\n")
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	defer db.Close()
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	first, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, first.Full)

	fast, _, err := db.LoadWorldFactsForFile(file, "fast")
	require.NoError(t, err)
	require.True(t, signatureFact(fast, "symbol_graph", 0, ref, 1))
	scope, err := NewCodeElementFacts(root).FileFacts(file)
	require.NoError(t, err)
	var observed bool
	for _, row := range scope {
		if row.Args[0] != ref {
			continue
		}
		if row.Predicate == "code_element" {
			require.Equal(t, "/function_signature", types.ExtractString(row.Args[1]))
			observed = true
		}
		if row.Predicate == "code_interactable" {
			require.Equal(t, "/view", types.ExtractString(row.Args[1]))
		}
	}
	require.True(t, observed)
	cache := NewFileCache(root)
	cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, file)), 0)
	require.NoError(t, cache.Save())
	migration, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, migration.ChangedFiles, 1)

	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{file}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	facts, stamp, err := db.LoadWorldFactsForFile(file, "deep")
	require.NoError(t, err)
	require.True(t, signatureFact(facts, "code_defines", 1, ref, 2))
	for _, f := range facts {
		require.NotEqual(t, "code_calls", f.Predicate)
	}
	_, old, ok := strings.Cut(stamp, "|")
	require.True(t, ok)
	require.NoError(t, db.ReplaceWorldFactsForFile(file, "deep", old, facts))
	rebuild, err := EnsureDeepFactsInRoot(ctx, root, []string{file}, db, 1)
	require.NoError(t, err)
	require.Equal(t, 1, rebuild.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, rebuild))
	reuse, err := EnsureDeepFactsInRoot(ctx, root, []string{file}, db, 1)
	require.NoError(t, err)
	require.Zero(t, reuse.FilesParsed)
}

func signatureFact(rows []store.WorldFactInput, predicate string, idIndex int, ref string, kindIndex int) bool {
	for _, row := range rows {
		if row.Predicate == predicate && types.ExtractString(row.Args[idIndex]) == ref &&
			types.ExtractString(row.Args[kindIndex]) == "/function_signature" {
			return true
		}
	}
	return false
}

func TestTypeScriptSignatureMigratesAliasAndTSXRows(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	fixtures := map[string]string{
		"modules/first.d.mts":  "export declare function first(): string;\nexport interface FirstShape { a: string }\n",
		"modules/second.d.cts": "export declare function second(): number;\nexport interface SecondShape { b: number }\n",
		"ui/widget.tsx":        "export declare function paint(): string;\nexport function Widget() { return <main>{decorate()}</main>; }\n",
	}
	names := map[string]string{
		"modules/first.d.mts": "first", "modules/second.d.cts": "second", "ui/widget.tsx": "paint",
	}
	for file, source := range fixtures {
		writeWorkspaceFile(t, root, file, source)
	}
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	defer db.Close()
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	first, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, first.Full)
	cache := NewFileCache(root)
	paths := make([]string, 0, len(fixtures))
	for file := range fixtures {
		paths = append(paths, file)
		ref := file + ":signature " + names[file]
		fast, stamp, err := db.LoadWorldFactsForFile(file, "fast")
		require.NoError(t, err)
		require.True(t, signatureFact(fast, "symbol_graph", 0, ref, 1), file)
		beforeSignature := slices.DeleteFunc(fast, func(row store.WorldFactInput) bool {
			return row.Predicate == "symbol_graph" && types.ExtractString(row.Args[0]) == ref
		})
		require.NoError(t, db.ReplaceWorldFactsForFile(file, "fast", stamp, beforeSignature))
		cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, file)), scriptAliasFastVersion)
	}
	require.NoError(t, cache.Save())
	migrated, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, migrated.ChangedFiles, len(fixtures))
	for file := range fixtures {
		rows, _, err := db.LoadWorldFactsForFile(file, "fast")
		require.NoError(t, err)
		require.True(t, signatureFact(rows, "symbol_graph", 0, file+":signature "+names[file], 1), file)
		require.True(t, slices.ContainsFunc(rows, func(row store.WorldFactInput) bool {
			return row.Predicate == "file_topology" && types.ExtractString(row.Args[0]) == file &&
				types.ExtractString(row.Args[2]) == "/typescript"
		}), file)
	}
	steady, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, steady.Unchanged)

	initial, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, initial))
	for _, file := range paths {
		rows, stamp, err := db.LoadWorldFactsForFile(file, "deep")
		require.NoError(t, err)
		ref := file + ":signature " + names[file]
		require.True(t, signatureFact(rows, "code_defines", 1, ref, 2), file)
		beforeSignature := slices.DeleteFunc(rows, func(row store.WorldFactInput) bool {
			return row.Predicate == "code_defines" && types.ExtractString(row.Args[1]) == ref
		})
		previousStamp, ok := strings.CutPrefix(stamp, typeScriptDeepProjectionStamp)
		require.True(t, ok, stamp)
		if filepath.Ext(file) == ".tsx" {
			previousStamp = "tsx1|" + previousStamp
		}
		// Ordinary interface or TSX implementation rows make the seeded
		// older cache reusable if the projection check is missed.
		require.NotEmpty(t, beforeSignature)
		require.NoError(t, db.ReplaceWorldFactsForFile(file, "deep", previousStamp, beforeSignature))
	}
	rebuild, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 1)
	require.NoError(t, err)
	require.Equal(t, len(fixtures), rebuild.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, rebuild))
	for file := range fixtures {
		rows, _, err := db.LoadWorldFactsForFile(file, "deep")
		require.NoError(t, err)
		require.True(t, signatureFact(rows, "code_defines", 1, file+":signature "+names[file], 2), file)
	}
	require.True(t, slices.ContainsFunc(rebuild.NewFacts, func(row core.Fact) bool {
		return row.Predicate == "code_calls" && row.Args[0] == "widget.Widget" && row.Args[1] == "widget.decorate"
	}))
	reuse, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 1)
	require.NoError(t, err)
	require.Zero(t, reuse.FilesParsed)

	// A lower AST ceiling must remove signature rows once without changing
	// alias topology or reporting the unchanged files every subsequent scan.
	scanner.config.MaxASTFileBytes = 1
	overLimit, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, overLimit.ChangedFiles, len(fixtures))
	for file := range fixtures {
		fast, _, err := db.LoadWorldFactsForFile(file, "fast")
		require.NoError(t, err)
		require.False(t, signatureFact(fast, "symbol_graph", 0, file+":signature "+names[file], 1), file)
		require.True(t, slices.ContainsFunc(fast, func(row store.WorldFactInput) bool {
			return row.Predicate == "file_topology" && types.ExtractString(row.Args[2]) == "/typescript"
		}), file)
	}
	steady, err = scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, steady.Unchanged)
	scanner.config.MaxASTFileBytes = 0
	backUnderLimit, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, backUnderLimit.ChangedFiles, len(fixtures))

}

func TestTypeScriptSignatureFastVersionsRespectSizeLimit(t *testing.T) {
	s := NewScanner()
	s.config.MaxASTFileBytes = 64
	for _, file := range []string{"api.d.ts", "component.tsx"} {
		require.Equal(t, typeScriptSignatureFastVersion, s.fastSymbolProjectionVersion(file, 64))
		require.Zero(t, s.fastSymbolProjectionVersion(file, 65))
	}
	for _, file := range []string{"api.d.mts", "api.d.cts"} {
		require.Equal(t, typeScriptSignatureFastVersion, s.fastSymbolProjectionVersion(file, 64))
		require.Equal(t, scriptImportAliasFastVersion, s.fastSymbolProjectionVersion(file, 65))
	}
	for _, file := range []string{"script.mjs", "script.cjs"} {
		require.Equal(t, scriptImportAliasFastVersion, s.fastSymbolProjectionVersion(file, 65))
	}
	require.Equal(t, scriptAliasFastVersion, s.fastSymbolProjectionVersion("api.pyi", 65))
}
