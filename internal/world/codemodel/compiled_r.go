package codemodel

import (
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

func rDeclarations(node *sitter.Node, source []byte) []compiledDecl {
	if node.Type() != "binary_operator" || node.HasError() || node.Parent().Type() != "program" {
		return nil
	}
	operator := node.ChildByFieldName("operator")
	if !nodeOK(operator) {
		return nil
	}
	name, value := node.ChildByFieldName("lhs"), node.ChildByFieldName("rhs")
	switch operator.Type() {
	case "<-", "=":
	case "->":
		name, value = value, name
	default:
		return nil
	}
	// Quoted identifiers need R escape decoding. Keep the declaration
	// projection to ordinary binding names and direct function values.
	if !nodeOK(name) || name.Type() != "identifier" || strings.HasPrefix(name.Content(source), "`") {
		return nil
	}
	for nodeOK(value) && value.Type() == "parenthesized_expression" {
		value = value.ChildByFieldName("body")
	}
	if !nodeOK(value) || value.Type() != "function_definition" {
		return nil
	}
	return []compiledDecl{{name: name, body: value.ChildByFieldName("body"), kind: KindFunction}}
}
