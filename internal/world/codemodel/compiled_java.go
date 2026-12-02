package codemodel

import sitter "github.com/smacker/go-tree-sitter"

func javaPackage(root *sitter.Node, source []byte) string {
	for i := 0; i < int(root.NamedChildCount()); i++ {
		n := root.NamedChild(i)
		if n.Type() != "package_declaration" || n.HasError() {
			continue
		}
		for j := 0; j < int(n.NamedChildCount()); j++ {
			part := n.NamedChild(j)
			if part.Type() == "identifier" || part.Type() == "scoped_identifier" {
				return part.Content(source)
			}
		}
	}
	return ""
}

func javaCompiledDecls(n *sitter.Node, _ []byte) []compiledDecl {
	name, body := n.ChildByFieldName("name"), n.ChildByFieldName("body")
	d := compiledDecl{name: name, body: body, exported: compiledHasModifier(n, "public")}
	switch n.Type() {
	case "record_declaration":
		d.kind, d.descend = KindClass, true
		return []compiledDecl{d, {name: name, body: n.ChildByFieldName("parameters"), descend: true}}
	case "class_declaration":
		d.kind, d.descend = KindClass, true
	case "interface_declaration", "annotation_type_declaration":
		d.kind, d.descend = KindInterface, true
	case "enum_declaration":
		d.kind, d.descend = KindEnum, true
	case "method_declaration", "constructor_declaration", "compact_constructor_declaration", "annotation_type_element_declaration":
		d.kind = KindMethod
	case "formal_parameters":
		return []compiledDecl{{body: n, descend: true}}
	case "enum_constant":
		d.kind = KindVariant
	case "formal_parameter", "spread_parameter":
		// The record header is the only parameter list we descend into.
		if n.Type() == "spread_parameter" {
			for i := 0; i < int(n.NamedChildCount()); i++ {
				if child := n.NamedChild(i); child.Type() == "variable_declarator" {
					d.name = child.ChildByFieldName("name")
					break
				}
			}
		}
		d.kind = KindField
	case "field_declaration", "constant_declaration":
		kind := KindField
		if n.Type() == "constant_declaration" || compiledHasModifier(n, "final") {
			kind = KindConst
		}
		var out []compiledDecl
		for i := 0; i < int(n.NamedChildCount()); i++ {
			v := n.NamedChild(i)
			if v.Type() == "variable_declarator" {
				out = append(out, compiledDecl{name: v.ChildByFieldName("name"), kind: kind, exported: d.exported})
			}
		}
		return out
	default:
		return nil
	}
	return []compiledDecl{d}
}
