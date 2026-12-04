package world

import (
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"

	"github.com/stretchr/testify/require"
)

func TestGraphQLWorldDeclarationsAndRawSpecFingerprints(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const schema = "api/schema.graphql"
	const operations = "api/catalog.gql"
	const query = schema + ":Query"
	const extend = schema + ":extend.Query"
	const source = "\"a  b\"\r\ntype Query { items: [String!]! }\r\nextend type Query { size: Int }\r\n"
	writeWorkspaceFile(t, root, schema, source)
	writeWorkspaceFile(t, root, operations, "query Catalog { items }")
	abs := physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(schema)))
	factory := DefaultParserFactory(root)
	elems, err := factory.Parse(abs, []byte(source))
	require.NoError(t, err)
	require.Len(t, elems, 2)
	require.Equal(t, []ActionType{ActionView}, elems[0].Actions)
	require.Equal(t, query, elems[0].Ref)
	require.Equal(t, extend, elems[1].Ref)
	require.Equal(t, "\"a  b\"\ntype Query { items: [String!]! }", elems[0].Body)

	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	_, err = scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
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
			}
		}
		return lang, refs
	}
	lang, refs := fast(schema)
	require.Equal(t, "/graphql", lang)
	require.ElementsMatch(t, []string{query, extend}, refs)
	lang, refs = fast(operations)
	require.Equal(t, "/graphql", lang)
	require.Empty(t, refs)
	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{schema, operations}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, schema, query, 1)
	findCompiledDefinition(t, kernel, schema, extend, 1)
	findCompiledDefinition(t, kernel, operations, operations+":Catalog", 0)

	index := NewStructureIndex(root)
	snapshot := func() map[string]string {
		t.Helper()
		elements, _, _, _, err := index.SpecSnapshot(ctx, nil)
		require.NoError(t, err)
		out := make(map[string]string)
		for _, element := range elements {
			out[element.Ref] = element.Fingerprint
		}
		return out
	}
	original := snapshot()
	require.Equal(t, codemodel.Fingerprint(codemodel.LangGraphQL, source), original[schema+":header"])
	require.Equal(t, codemodel.Fingerprint(codemodel.LangGraphQL, "\"a  b\"\r\ntype Query { items: [String!]! }"), original[query])
	require.NoError(t, os.WriteFile(abs, []byte("\"a b\"\r\ntype Query { items: [String!]! }\r\nextend type Query { size: Int }\r\n"), 0o644))
	edited := snapshot()
	require.NotEqual(t, original[schema+":header"], edited[schema+":header"])
	require.NotEqual(t, original[query], edited[query])
	require.Equal(t, original[extend], edited[extend])

	require.NoError(t, os.WriteFile(abs, []byte("type Query { invalid:"), 0o644))
	_, err = scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	_, refs = fast(schema)
	require.Empty(t, refs)
	findCompiledDefinition(t, kernel, schema, query, 0)
	findCompiledDefinition(t, kernel, schema, extend, 0)
}
