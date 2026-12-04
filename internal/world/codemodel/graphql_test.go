package codemodel

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGraphQLSourceRangesMatchGraphQLJS(t *testing.T) {
	rawSource, err := os.ReadFile("testdata/graphql/schema.txt")
	require.NoError(t, err)
	source := Normalize(string(rawSource))
	oracle, err := os.ReadFile("testdata/graphql/graphql-js-16.15.0.json")
	require.NoError(t, err)
	var rows []struct {
		Kind, Name, Body               string
		Start, End, NameStart, NameEnd int
	}
	require.NoError(t, json.Unmarshal(oracle, &rows))
	file, ok := ParseRootForStructure("schema.graphql", "", "", strings.ReplaceAll(source, "\n", "\r\n"))
	require.True(t, ok)
	require.NoError(t, file.Err)
	require.True(t, file.Parsed)
	require.Len(t, file.Elements, len(rows))
	kinds := map[string]Kind{
		"ObjectTypeDefinition": "graphql_type", "InterfaceTypeDefinition": "graphql_interface",
		"InputObjectTypeDefinition": "graphql_input", "EnumTypeDefinition": "graphql_enum",
		"UnionTypeDefinition": "graphql_union", "ScalarTypeDefinition": "graphql_scalar",
		"DirectiveDefinition": "graphql_directive",
	}
	for i, expected := range rows {
		e := &file.Elements[i]
		require.Equal(t, expected.Name, e.Name)
		require.Equal(t, expected.Body, file.Text(e))
		require.Equal(t, expected.Start, e.Start)
		require.Equal(t, expected.End, e.End)
		require.Equal(t, expected.NameStart, e.NameStart)
		require.Equal(t, expected.NameEnd, e.NameEnd)
		require.Equal(t, strings.Count(source[:expected.Start], "\n")+1, e.StartLine)
		require.Equal(t, strings.Count(source[:expected.End], "\n")+1, e.EndLine)
		if strings.HasSuffix(expected.Kind, "Extension") {
			require.Equal(t, Kind("graphql_extension"), e.Kind)
		} else {
			require.Equal(t, kinds[expected.Kind], e.Kind)
		}
		require.Same(t, e, file.Lookup(e.Key)[0])
		raw := strings.ReplaceAll(expected.Body, "\n", "\r\n")
		require.Equal(t, Fingerprint(LangGraphQL, raw), file.StructureFingerprint(e))
	}
	require.Len(t, file.Lookup("Query"), 4)
	for _, key := range []string{"Query#1", "Query#2", "extend.Query#1", "extend.Query#2", "directive.audit"} {
		require.NotNil(t, file.Element(key), key)
	}
}

func TestGraphQLExecutableAndMalformedDocuments(t *testing.T) {
	executable, ok := Parse("operations.gql", "query Catalog { id } fragment Detail on Product { id }")
	require.True(t, ok)
	require.True(t, executable.Parsed)
	require.Empty(t, executable.Elements)
	for _, src := range []string{
		"type Query { missing: }",
		"extend type Query",
		"schema",
		"input Input @filter(value: $var)",
		"type Valid { id: ID }\ntype Broken { value: ",
		"",
	} {
		file, ok := Parse("schema.graphql", src)
		require.True(t, ok)
		require.False(t, file.Parsed, src)
		require.NotEmpty(t, file.Errors, src)
		require.Empty(t, file.Elements, src)
	}
	// Each of gqlparser's public entry points handles a whole document of
	// one kind. Avoid claiming partial evidence when a mixed file is rejected.
	file, _ := Parse("mixed.graphql", "type Query { id: ID } query Catalog { id }")
	require.False(t, file.Parsed)
	require.Empty(t, file.Elements)
}
