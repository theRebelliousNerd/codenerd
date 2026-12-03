package codemodel

import (
	"strings"
	"unicode"

	sitter "github.com/smacker/go-tree-sitter"
)

// PowerShell's program owns one direct statement list. Do not descend into
// script blocks, conditional declarations, or class bodies.
func powerShellDeclarations(node *sitter.Node, source []byte) []compiledDecl {
	if node.Type() == "statement_list" && node.Parent().Type() == "program" {
		return []compiledDecl{{body: node, descend: true}}
	}
	if node.Type() != "function_statement" || node.HasError() || node.Parent().Type() != "statement_list" ||
		node.Parent().Parent().Type() != "program" {
		return nil
	}
	keyword := node.Child(0).Type()
	if keyword != "function" && keyword != "filter" {
		return nil
	}
	end := node.Child(int(node.ChildCount()) - 1)
	if end.Type() != "}" || end.IsMissing() {
		return nil
	}
	var name, openBrace *sitter.Node
	for i := 1; i < int(node.ChildCount()); i++ {
		child := node.Child(i)
		switch child.Type() {
		case "function_name":
			name = child
		case "{":
			openBrace = child
		}
	}
	if !nodeOK(name) || !nodeOK(openBrace) || !powerShellLiteralName(name.Content(source)) {
		return nil
	}
	return []compiledDecl{{name: name, body: openBrace, kind: KindFunction}}
}

func powerShellLiteralName(name string) bool {
	if scope, identifier, scoped := strings.Cut(name, ":"); scoped {
		switch strings.ToLower(scope) {
		case "global", "local", "private", "script":
			name = identifier
		default:
			return false
		}
	}
	var hasLetterOrDigit bool
	for _, r := range name {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			hasLetterOrDigit = true
		case r == '-' || r == '_' || r == '.' || unicode.IsMark(r):
		default:
			return false
		}
	}
	return hasLetterOrDigit
}
