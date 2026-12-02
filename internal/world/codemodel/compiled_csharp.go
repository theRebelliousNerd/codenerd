package codemodel

import sitter "github.com/smacker/go-tree-sitter"

func csharpCompiledDecls(n *sitter.Node, src []byte) []compiledDecl {
	name := n.ChildByFieldName("name")
	body := n.ChildByFieldName("body")
	decl := compiledDecl{name: name, body: body, exported: csharpPublic(n, src)}
	switch n.Type() {
	case "namespace_declaration", "file_scoped_namespace_declaration":
		decl.kind, decl.descend = KindNamespace, body != nil
	case "class_declaration", "record_declaration":
		decl.kind, decl.descend = KindClass, body != nil
		if directToken(n, "struct") != nil {
			decl.kind = KindStruct
		}
	case "struct_declaration":
		decl.kind, decl.descend = KindStruct, body != nil
	case "interface_declaration":
		decl.kind, decl.descend = KindInterface, body != nil
	case "enum_declaration":
		decl.kind, decl.descend = KindEnum, body != nil
	case "enum_member_declaration":
		decl.kind = KindConst
	case "delegate_declaration":
		decl.kind = KindType
	case "method_declaration", "constructor_declaration", "destructor_declaration":
		decl.kind = KindMethod
	case "conversion_operator_declaration":
		decl.kind, decl.name = KindMethod, n.ChildByFieldName("type")
		decl.namePrefix = directToken(n, "operator")
	case "operator_declaration":
		decl.kind, decl.name = KindMethod, n.ChildByFieldName("operator")
	case "property_declaration", "indexer_declaration", "event_declaration":
		decl.kind, decl.body = KindVar, n.ChildByFieldName("accessors")
		if value := n.ChildByFieldName("value"); decl.body == nil && value != nil && value.Type() == "arrow_expression_clause" {
			decl.body = value
		}
		if n.Type() == "indexer_declaration" {
			decl.name = directToken(n, "this")
		}
	case "field_declaration", "event_field_declaration":
		return csharpFields(n, src, decl.exported)
	case "enum_member_declaration_list":
		return []compiledDecl{{body: n, descend: true}}
	default:
		return nil
	}
	return []compiledDecl{decl}
}

func csharpFields(n *sitter.Node, src []byte, exported bool) []compiledDecl {
	kind := KindVar
	var variables *sitter.Node
	for i := 0; i < int(n.NamedChildCount()); i++ {
		child := n.NamedChild(i)
		switch child.Type() {
		case "variable_declaration":
			variables = child
		case "modifier":
			if child.Content(src) == "const" {
				kind = KindConst
			}
		}
	}
	if variables == nil {
		return nil
	}
	var out []compiledDecl
	for i := 0; i < int(variables.NamedChildCount()); i++ {
		child := variables.NamedChild(i)
		if child.Type() == "variable_declarator" {
			if name := child.ChildByFieldName("name"); name != nil && !name.IsMissing() {
				out = append(out, compiledDecl{name: name, kind: kind, exported: exported})
			}
		}
	}
	return out
}

func csharpPublic(n *sitter.Node, src []byte) bool {
	for i := 0; i < int(n.NamedChildCount()); i++ {
		child := n.NamedChild(i)
		if child.Type() == "modifier" && child.Content(src) == "public" {
			return true
		}
	}
	return false
}

func directToken(n *sitter.Node, token string) *sitter.Node {
	for i := 0; i < int(n.ChildCount()); i++ {
		if child := n.Child(i); child.Type() == token {
			return child
		}
	}
	return nil
}
