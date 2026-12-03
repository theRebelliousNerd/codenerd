package codemodel

import (
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

func scalaDeclarations(node *sitter.Node, source []byte) []compiledDecl {
	switch node.Type() {
	case "template_body":
		return []compiledDecl{{descend: true, body: node}}
	case "package_clause":
		if body, name := node.ChildByFieldName("body"), scalaPackageName(node, source); body != nil && name != "" {
			return []compiledDecl{{descend: true, body: body, qualifier: name}}
		}
		return nil
	}
	if node.HasError() {
		return nil
	}
	name := node.ChildByFieldName("name")
	if !scalaOrdinaryName(name, source) {
		return nil
	}
	decl := compiledDecl{name: name, body: node.ChildByFieldName("body")}
	switch node.Type() {
	case "class_definition":
		decl.kind, decl.descend = KindClass, true
	case "trait_definition":
		decl.kind, decl.descend = KindTrait, true
	case "object_definition":
		decl.kind, decl.descend = KindObject, true
		// A class and its companion object occupy distinct written scopes.
		decl.keySuffix = "#object"
	case "function_declaration", "function_definition":
		parent := node.Parent()
		if parent.Type() == "template_body" && parent.Parent().Type() != "package_clause" {
			decl.kind = KindMethod
		} else if node.Type() == "function_definition" {
			decl.kind = KindFunction
		} else {
			return nil
		}
	default:
		return nil
	}
	return []compiledDecl{decl}
}

func scalaOrdinaryName(node *sitter.Node, source []byte) bool {
	return nodeOK(node) && node.Type() == "identifier" && !strings.HasPrefix(node.Content(source), "`")
}

func scalaPackageName(node *sitter.Node, source []byte) string {
	parent := node.Parent()
	if parent.Type() != "compilation_unit" &&
		(parent.Type() != "template_body" || parent.Parent().Type() != "package_clause") {
		return ""
	}
	name := node.ChildByFieldName("name")
	if !nodeOK(name) || name.Type() != "package_identifier" {
		return ""
	}
	var parts []string
	for i := 0; i < int(name.NamedChildCount()); i++ {
		part := name.NamedChild(i)
		if !scalaOrdinaryName(part, source) {
			return ""
		}
		parts = append(parts, part.Content(source))
	}
	return strings.Join(parts, ".")
}
