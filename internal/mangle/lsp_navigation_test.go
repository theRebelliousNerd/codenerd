package mangle

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func lspRequest(method, params string) LSPRequest {
	return LSPRequest{Method: method, Params: json.RawMessage(params)}
}

func lspOpen(t *testing.T, s *LSPServer, uri, source string) {
	t.Helper()
	require.Nil(t, s.handleRequest(lspRequest("textDocument/didOpen",
		fmt.Sprintf(`{"textDocument":{"uri":%q,"text":%q,"version":1}}`, uri, source))))
}

func lspAt(s *LSPServer, method, uri string, line, col int) *LSPResponse {
	return s.handleRequest(lspRequest("textDocument/"+method,
		fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d},"context":{"includeDeclaration":true}}`, uri, line, col)))
}

func TestLSPNavigationUsesActualMangleTokens(t *testing.T) {
	s := NewLSPServer(nil)
	const uri = "file:///test/tokens.mg"
	lspOpen(t, s, uri, "  Decl # split declaration\n"+
		"    pkg.edge(X).\n"+
		"  Decl pkg.edge(X, Y).\n"+
		"  Decl decoy(X).\n"+
		"  path(X) ⟸\n"+
		"    label(\"😀 decoy(X) /fake\"), pkg.edge(X), # decoy(X)\n"+
		"    !decoy(X),\n"+
		"    X = fn:plus(1, 2).\n"+
		"  broken(X.\n"+
		"  pkg.edge(/kept).\n")

	def := lspAt(s, "definition", uri, 5, 36)
	require.NotNil(t, def)
	require.Nil(t, def.Error)
	loc, ok := def.Result.(map[string]any)
	require.True(t, ok, "definition inside full qualified symbol: %+v", def)
	pos := loc["range"].(map[string]any)["start"].(map[string]int)
	require.Equal(t, map[string]int{"line": 1, "character": 4}, pos)

	refs := lspAt(s, "references", uri, 3, 8).Result.([]map[string]any)
	require.Len(t, refs, 2, "declaration and negated call, excluding literal and comment")
	require.Equal(t, map[string]int{"line": 6, "character": 5}, refs[0]["range"].(map[string]any)["start"])
	require.Nil(t, lspAt(s, "definition", uri, 5, 17).Result, "the literal is opaque")
	require.Nil(t, lspAt(s, "definition", uri, 5, 49).Result, "the comment is opaque")
	require.Empty(t, s.GetReferences("plus"), "builtin applications are not predicate references")
	require.Empty(t, s.GetReferences("/fake"), "a literal is not a name constant")
	qualified := lspAt(s, "references", uri, 5, 36).Result.([]map[string]any)
	require.Len(t, qualified, 3, "two calls and the declaration for only arity one")
	body := qualified[0]["range"].(map[string]any)
	require.Equal(t, map[string]int{"line": 5, "character": 32}, body["start"])
	require.Equal(t, map[string]int{"line": 5, "character": 40}, body["end"])
	require.Len(t, s.GetReferences("/kept"), 1, "valid statements after a malformed span remain indexed")
}

func TestLSPNavigationHoverTracksDocumentOwnership(t *testing.T) {
	s := NewLSPServer(nil)
	const first, second, call = "file:///test/first.mg", "file:///test/second.mg", "file:///test/call.mg"
	lspOpen(t, s, second, "Decl pick(FromSecond).\n")
	lspOpen(t, s, first, "Decl pick(FromFirst).\n")
	lspOpen(t, s, call, "pick(\"value\").\n")
	require.Nil(t, s.handleRequest(lspRequest("textDocument/didChange",
		fmt.Sprintf(`{"textDocument":{"uri":%q,"version":2},"contentChanges":[{"text":"Decl other(X)."}]}`, first))))
	hover := lspAt(s, "hover", call, 0, 1)
	require.NotNil(t, hover.Result)
	require.Contains(t, fmt.Sprint(hover.Result), "FromSecond")
	require.NotContains(t, fmt.Sprint(hover.Result), "FromFirst")
	require.Nil(t, s.handleRequest(lspRequest("textDocument/didClose",
		fmt.Sprintf(`{"textDocument":{"uri":%q}}`, second))))
	require.Nil(t, lspAt(s, "hover", call, 0, 1).Result)
	require.Empty(t, strings.TrimSpace(s.GetHover(call, 1, 1)))
}

func TestLSPNavigationReusesIdenticalContent(t *testing.T) {
	s := NewLSPServer(nil)
	const uri = "file:///test/identical.mg"
	const text = "Decl item(X).\nitem(/one)."
	lspOpen(t, s, uri, text)
	prior := s.documents[uri]
	require.Nil(t, s.handleRequest(lspRequest("textDocument/didChange",
		fmt.Sprintf(`{"textDocument":{"uri":%q,"version":2},"contentChanges":[{"text":%q}]}`, uri, text))))
	require.Same(t, prior, s.documents[uri])
	require.Equal(t, 2, s.documents[uri].Version)
	require.Len(t, lspAt(s, "references", uri, 1, 1).Result, 2)
}
