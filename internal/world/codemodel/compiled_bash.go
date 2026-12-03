package codemodel

import sitter "github.com/smacker/go-tree-sitter"

// bashDeclarations inventories top-level definitions with a literal name
// and brace body. It does not descend into commands or nested functions:
// dynamic commands and conditional definitions have no binding model here.
func bashDeclarations(n *sitter.Node, source []byte) []compiledDecl {
	if n.Type() != "function_definition" {
		return nil
	}
	name, body := n.ChildByFieldName("name"), n.ChildByFieldName("body")
	if !nodeOK(name) || name.Type() != "word" || !nodeOK(body) || body.Type() != "compound_statement" {
		return nil
	}
	// Delimiter characters are not part of the supported CodeDOM name
	// subset. Shell words with expansion or quoting are not literal names.
	for _, c := range name.Content(source) {
		if c != '_' && c != '-' && c != '.' &&
			(c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return nil
		}
	}
	return []compiledDecl{{name: name, body: body, kind: KindFunction}}
}
