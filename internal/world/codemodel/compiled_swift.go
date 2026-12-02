package codemodel

import (
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

func swiftDeclarations(n *sitter.Node, src []byte) []compiledDecl {
	d := compiledDecl{name: n.ChildByFieldName("name"), body: n.ChildByFieldName("body"), exported: swiftPublic(n)}
	switch n.Type() {
	case "class_declaration", "protocol_declaration":
		keyword := n.ChildByFieldName("declaration_kind")
		if keyword == nil || d.name == nil || d.body == nil {
			return nil
		}
		switch keyword.Type() {
		case "struct":
			d.kind = KindStruct
		case "class":
			d.kind = KindClass
		case "actor":
			d.kind = KindActor
		case "enum":
			d.kind = KindEnum
		case "protocol":
			d.kind = KindProtocol
		case "extension":
			d.kind, d.namePrefix = KindExtension, keyword
			// Keep a separate written scope for each extension header. This
			// does not resolve the extended type or evaluate its constraints.
			header := strings.Join(strings.Fields(string(src[keyword.StartByte():d.body.StartByte()])), " ")
			d.keySuffix = "@" + Revision(header)
		default:
			return nil
		}
		d.descend = true
	case "function_declaration", "protocol_function_declaration":
		d.kind = KindFunction
		if swiftMember(n) {
			d.kind = KindMethod
		}
	case "init_declaration", "deinit_declaration", "subscript_declaration":
		d.kind = KindMethod
		keyword := strings.TrimSuffix(n.Type(), "_declaration")
		// Subscripts also have a name field for the return type.
		d.name = swiftDirectChild(n, keyword)
		if d.body == nil {
			d.body = swiftDirectChild(n, "computed_property")
		}
	case "typealias_declaration", "associatedtype_declaration":
		d.kind = KindType
	case "macro_declaration":
		d.kind = KindMacro
		d.name = swiftDirectChild(n, "simple_identifier")
		d.body = n.ChildByFieldName("definition")
	case "property_declaration", "protocol_property_declaration":
		d.kind = KindVar
		if swiftMember(n) {
			d.kind = KindField
		} else if binding := swiftDirectChild(n, "value_binding_pattern"); binding != nil &&
			swiftDirectChild(binding, "let") != nil {
			d.kind = KindConst
		}
		d.body = n.ChildByFieldName("computed_value")
		return swiftNamedChildren(n, d, "pattern")
	case "enum_entry":
		d.kind = KindVariant
		return swiftNamedChildren(n, d, "simple_identifier")
	default:
		return nil
	}
	return []compiledDecl{d}
}

// Swift's grammar marks each binding or enum name separately. Every element
// shares the declaration span. Do not guess names inside compound patterns.
func swiftNamedChildren(n *sitter.Node, template compiledDecl, childType string) []compiledDecl {
	var decls []compiledDecl
	for i := 0; i < int(n.ChildCount()); i++ {
		child := n.Child(i)
		if n.FieldNameForChild(i) != "name" || child.Type() != childType {
			continue
		}
		if childType == "pattern" {
			child = child.ChildByFieldName("bound_identifier")
			if child == nil || child.Type() != "simple_identifier" {
				continue
			}
		}
		decl := template
		decl.name = child
		decls = append(decls, decl)
	}
	return decls
}

func swiftMember(n *sitter.Node) bool {
	if parent := n.Parent(); parent != nil {
		switch parent.Type() {
		case "class_body", "enum_class_body", "protocol_body":
			return true
		}
	}
	return false
}

func swiftDirectChild(n *sitter.Node, kind string) *sitter.Node {
	for i := 0; i < int(n.ChildCount()); i++ {
		if child := n.Child(i); child.Type() == kind {
			return child
		}
	}
	return nil
}

func swiftPublic(n *sitter.Node) bool {
	if modifiers := swiftDirectChild(n, "modifiers"); modifiers != nil {
		for i := 0; i < int(modifiers.NamedChildCount()); i++ {
			visibility := modifiers.NamedChild(i)
			if visibility.Type() == "visibility_modifier" &&
				(swiftDirectChild(visibility, "public") != nil || swiftDirectChild(visibility, "open") != nil) {
				return true
			}
		}
	}
	return false
}
