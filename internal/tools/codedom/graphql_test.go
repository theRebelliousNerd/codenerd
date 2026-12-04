package codedom_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGraphQLDeclarationsThroughRegisteredReaders(t *testing.T) {
	const schema = "api/schema.graphql"
	const operation = "api/list.gql"
	const broken = "api/broken.graphql"
	const source = `"Catalog" type Query { list: [Result!]! } extend type Query { size: Int } union Result = Query | Page type Page { title: String }`
	reg, _ := structWorkspace(t, map[string]string{
		schema: source, operation: "query List { list { __typename } }",
		broken: "type Hidden { id: ID }\ninput Broken { thing:",
	})
	const ref = schema + ":extend.Query"
	list := run(t, reg, "get_elements", map[string]any{"path": schema})
	require.Contains(t, list, "graphql_type")
	require.Contains(t, list, ref)
	require.Contains(t, list, schema+":Result")
	require.Contains(t, run(t, reg, "find_symbol", map[string]any{"name": ref}), ref)
	out := run(t, reg, "get_element", map[string]any{"ref": ref})
	header, body, found := strings.Cut(out, "\n")
	require.True(t, found)
	require.Contains(t, header, schema+":1-1")
	require.Equal(t, "1  extend type Query { size: Int }\n", body)

	out = run(t, reg, "get_elements", map[string]any{"path": operation})
	require.Contains(t, out, "parses")
	require.NotContains(t, out, operation+":List")
	out = run(t, reg, "get_elements", map[string]any{"path": broken})
	require.Contains(t, out, "schema declarations unavailable")
	require.NotContains(t, out, broken+":Hidden")
	require.NotContains(t, out, "replace_element")
}
