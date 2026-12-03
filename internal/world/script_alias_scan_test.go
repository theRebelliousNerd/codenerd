package world

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"

	"github.com/stretchr/testify/require"
)

func TestScriptAliasesAcrossWorldReaders(t *testing.T) {
	type fixture struct {
		path, source, name, language, fastID string
	}
	fixtures := []fixture{
		{"stub.pyi", "def fetch(key: str) -> str: ...\n", "fetch", "python", "func:fetch"},
		{"declaration.d.ts", "export interface Message { text: string }\n", "Message", "typescript", "interface:Message"},
		{"module.mts", "export function main(value: number): number { return value; }\n", "main", "typescript", "func:main"},
		{"common.cts", "function load(name: string): string { return name; }\n", "load", "typescript", "func:load"},
		{"entry.mjs", "export function render() { return 5; }\n", "render", "javascript", "func:render"},
		{"entry.cjs", "function dispatch() { return 5; }\nmodule.exports = { dispatch };\n", "dispatch", "javascript", "func:dispatch"},
		{"component.tsx", "export function Widget() { return <main>{decorate()}</main>; }\n", "Widget", "typescript", "func:Widget"},
		{"component.jsx", "export function Page() { return <main><span /></main>; }\n", "Page", "javascript", "func:Page"},
	}
	ctx := t.Context()
	root := t.TempDir()
	var paths []string
	for _, f := range fixtures {
		writeWorkspaceFile(t, root, f.path, f.source)
		paths = append(paths, f.path)
	}
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, full.Full)
	policyLabels, err := kernel.Query("extension_language")
	require.NoError(t, err)

	deep, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 1)
	require.NoError(t, err)
	parser := NewASTParser()
	t.Cleanup(parser.Close)
	factory := DefaultParserFactory(root)
	for _, f := range fixtures {
		t.Run(f.path, func(t *testing.T) {
			abs := filepath.Join(root, f.path)
			require.True(t, slices.ContainsFunc(policyLabels, func(row core.Fact) bool {
				return types.ExtractString(row.Args[0]) == filepath.Ext(f.path) &&
					types.ExtractString(row.Args[1]) == "/"+f.language
			}), "missing policy language label")
			rows, _, err := db.LoadWorldFactsForFile(f.path, "fast")
			require.NoError(t, err)
			require.True(t, slices.ContainsFunc(rows, func(row store.WorldFactInput) bool {
				return row.Predicate == "file_topology" && types.ExtractString(row.Args[2]) == "/"+f.language
			}), "wrong topology for %s: %+v", f.path, rows)
			require.True(t, slices.ContainsFunc(rows, func(row store.WorldFactInput) bool {
				return row.Predicate == "symbol_graph" && types.ExtractString(row.Args[0]) == f.fastID
			}), "missing fast definition")
			require.True(t, slices.ContainsFunc(deep.NewFacts, func(row core.Fact) bool {
				return row.Predicate == "code_defines" && types.ExtractString(row.Args[0]) == f.path &&
					types.ExtractString(row.Args[1]) == moduleIDForPath(f.path)+"."+f.name
			}), "missing deep definition")
			facts, err := parser.ParseAs(abs, f.path)
			require.NoError(t, err)
			require.True(t, slices.ContainsFunc(facts, func(row core.Fact) bool {
				return row.Predicate == "symbol_graph" && types.ExtractString(row.Args[0]) == f.fastID
			}), "missing direct AST definition")
			elements, err := factory.Parse(abs, []byte(f.source))
			require.NoError(t, err)
			require.True(t, slices.ContainsFunc(elements, func(elem CodeElement) bool {
				return elem.Name == f.name
			}), "missing factory definition")
			model, ok := codemodel.Parse(f.path, f.source)
			require.True(t, ok)
			require.True(t, model.Parsed, "%+v", model.Errors)
			require.NotNil(t, model.Element(f.name))
		})
	}
}

func TestScriptAliasMigrationReplacesUnchangedTopology(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "entry.mjs"
	const source = "export function current() { return 42; }\n"
	writeWorkspaceFile(t, root, path, source)
	writeWorkspaceFile(t, root, "stable.js", "function stable() {}\n")
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, full.Full)

	rows, fingerprint, err := db.LoadWorldFactsForFile(path, "fast")
	require.NoError(t, err)
	var oldRows []store.WorldFactInput
	for _, row := range rows {
		switch row.Predicate {
		case "symbol_graph":
			require.NoError(t, kernel.RetractExactFact(core.Fact{Predicate: row.Predicate, Args: row.Args}))
			continue
		case "file_topology":
			require.NoError(t, kernel.RetractExactFact(core.Fact{Predicate: row.Predicate, Args: row.Args}))
			row.Args[2] = core.MangleAtom("/unknown")
			require.NoError(t, kernel.Assert(core.Fact{Predicate: row.Predicate, Args: row.Args}))
		}
		oldRows = append(oldRows, row)
	}
	require.NoError(t, db.ReplaceWorldFactsForFile(path, "fast", fingerprint, oldRows))
	cache := NewFileCache(root)
	cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, path)), 0)
	require.NoError(t, cache.Save())

	migrated, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, migrated.ChangedFiles, 1)
	rows, _, err = db.LoadWorldFactsForFile(path, "fast")
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(rows, func(row store.WorldFactInput) bool {
		return row.Predicate == "symbol_graph" && types.ExtractString(row.Args[0]) == "func:current"
	}))
	live, err := kernel.Query("file_topology")
	require.NoError(t, err)
	var languages []string
	for _, row := range live {
		if types.ExtractString(row.Args[0]) == path {
			languages = append(languages, types.ExtractString(row.Args[2]))
		}
	}
	require.Equal(t, []string{"/javascript"}, languages)
	steady, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, steady.Unchanged)
}

func TestTSXDeepMigrationReparsesUnchangedSource(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "component.tsx"
	writeWorkspaceFile(t, root, path, "export function Widget() { return <main>{decorate()}</main>; }\n")
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	result, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.Equal(t, 1, result.FilesParsed)

	// Seed a same-content cache entry from the former TypeScript grammar.
	rows, fingerprint, err := db.LoadWorldFactsForFile(path, "deep")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(fingerprint, typeScriptDeepProjectionStamp), fingerprint)
	oldRows := slices.DeleteFunc(rows, func(row store.WorldFactInput) bool {
		return row.Predicate == "code_calls"
	})
	require.NotEmpty(t, oldRows)
	require.NoError(t, db.ReplaceWorldFactsForFile(path, "deep", strings.TrimPrefix(fingerprint, typeScriptDeepProjectionStamp), oldRows))

	result, err = EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.Equal(t, 1, result.FilesParsed)
	require.True(t, slices.ContainsFunc(result.NewFacts, func(row core.Fact) bool {
		return row.Predicate == "code_calls" && types.ExtractString(row.Args[0]) == "component.Widget" &&
			types.ExtractString(row.Args[1]) == "component.decorate"
	}))
	cached, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.Zero(t, cached.FilesParsed)
}
