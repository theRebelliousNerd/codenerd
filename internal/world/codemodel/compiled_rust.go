package codemodel

import (
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

func rustCompiledDecls(n *sitter.Node, source []byte) []compiledDecl {
	d := compiledDecl{
		name: n.ChildByFieldName("name"), body: n.ChildByFieldName("body"),
		exported: compiledHasModifier(n, "pub"),
	}
	switch n.Type() {
	case "function_item", "function_signature_item":
		d.kind = KindFunction
		if list := n.Parent(); list != nil {
			if scope := list.Parent(); scope != nil && (scope.Type() == "impl_item" || scope.Type() == "trait_item") {
				d.kind = KindMethod
			}
		}
	case "struct_item":
		d.kind, d.descend = KindStruct, true
	case "union_item":
		d.kind, d.descend = KindType, true
	case "enum_item":
		d.kind, d.descend = KindEnum, true
	case "enum_variant":
		d.kind = KindVariant
	case "field_declaration":
		d.kind = KindField
	case "trait_item":
		d.kind, d.descend = KindInterface, true
	case "mod_item":
		d.kind, d.descend = KindNamespace, true
	case "macro_definition":
		d.kind = KindMacro
	case "type_item", "associated_type":
		d.kind = KindType
	case "const_item":
		d.kind = KindConst
	case "static_item":
		d.kind = KindVar
	case "impl_item":
		// An impl owns declarations, but does not redeclare the type.
		d.name, d.descend = n.ChildByFieldName("type"), true
		if trait := n.ChildByFieldName("trait"); trait != nil && d.body != nil && d.name != nil &&
			!trait.HasError() && !d.name.HasError() {
			// The type/trait spelling is syntactic. Keep it separate from
			// inherent methods even when the member names coincide.
			owner := strings.ReplaceAll(d.name.Content(source), "::", ".") +
				" as " + strings.ReplaceAll(trait.Content(source), "::", ".")
			d.name = nil
			d.qualifier = owner
		}
	default:
		return nil
	}
	return []compiledDecl{d}
}
