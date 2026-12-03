package codemodel

import (
	"slices"
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

// Lua's grammar separates written declarations from anonymous function values.
// Only complete declarations in the outer chunk contribute source elements.
func luaDeclarations(node *sitter.Node, source []byte) []compiledDecl {
	if node.Type() != "function_declaration" || node.HasError() || node.Parent().Type() != "chunk" {
		return nil
	}
	name := node.ChildByFieldName("name")
	if !nodeOK(name) {
		return nil
	}
	body := node.ChildByFieldName("body")
	if body == nil {
		// Empty functions still have a written 'end' token. Keep it in
		// the element range while using its start to delimit the signature.
		body = node.Child(int(node.ChildCount()) - 1)
	}
	decl := compiledDecl{name: name, body: body, kind: KindFunction}
	switch name.Type() {
	case "identifier":
		return []compiledDecl{decl}
	case "dot_index_expression":
		decl.name = name.ChildByFieldName("field")
	case "method_index_expression":
		decl.name = name.ChildByFieldName("method")
		decl.kind = KindMethod
		decl.keySeparator = ":"
	default:
		return nil
	}
	decl.qualifier = luaWrittenOwner(name.ChildByFieldName("table"), source)
	if decl.qualifier == "" || !nodeOK(decl.name) {
		return nil
	}
	return []compiledDecl{decl}
}

func luaWrittenOwner(node *sitter.Node, source []byte) string {
	var parts []string
	for nodeOK(node) {
		switch node.Type() {
		case "identifier":
			parts = append(parts, node.Content(source))
			slices.Reverse(parts)
			return strings.Join(parts, ".")
		case "dot_index_expression":
			field := node.ChildByFieldName("field")
			if !nodeOK(field) {
				return ""
			}
			parts = append(parts, field.Content(source))
			node = node.ChildByFieldName("table")
		default:
			return ""
		}
	}
	return ""
}
