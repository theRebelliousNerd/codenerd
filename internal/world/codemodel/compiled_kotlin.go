package codemodel

import (
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

// The pinned Kotlin grammar has no declaration fields. Prefer direct
// declaration children and keep executable statements outside the walk.
func kotlinDeclarations(n *sitter.Node, source []byte) []compiledDecl {
	d := compiledDecl{exported: kotlinModifier(n, source, "visibility_modifier", "public")}
	switch n.Type() {
	case "class_declaration", "object_declaration", "companion_object":
		d.name = kotlinChild(n, "type_identifier")
		d.body = kotlinChild(n, "class_body", "enum_class_body")
		d.kind, d.descend = KindClass, true
		switch {
		case n.Type() == "object_declaration" || n.Type() == "companion_object":
			d.kind = KindObject
		case kotlinChild(n, "interface") != nil:
			d.kind = KindInterface
		case kotlinChild(n, "enum") != nil:
			d.kind = KindEnum
		}
		if n.Type() == "companion_object" && d.name == nil {
			// Kotlin supplies the scope name. There is no written object
			// identifier to publish as a positional declaration.
			d.ownerSuffix = "Companion"
		}
		if params := kotlinChild(n, "primary_constructor"); params != nil && d.name != nil {
			return []compiledDecl{d, {name: d.name, body: params, descend: true}}
		}
	case "primary_constructor":
		d.body, d.descend = n, true
	case "function_declaration":
		d.name = kotlinChild(n, "simple_identifier")
		d.body = kotlinChild(n, "function_body")
		d.kind = KindFunction
		if kotlinMember(n) {
			d.kind = KindMethod
		}
		d.ownerSuffix = kotlinExtensionScope(n, d.name, source)
	case "secondary_constructor":
		d.name, d.kind = kotlinChild(n, "constructor"), KindMethod
		d.body = kotlinChild(n, "function_body", "{")
	case "property_declaration":
		binding := kotlinChild(n, "variable_declaration")
		if binding == nil {
			return nil
		}
		d.name, d.kind = kotlinChild(binding, "simple_identifier"), KindVar
		if kotlinModifier(n, source, "property_modifier", "const") {
			d.kind = KindConst
		} else if kotlinMember(n) {
			d.kind = KindField
		}
		d.ownerSuffix = kotlinExtensionScope(n, binding, source)
		d.body = kotlinChild(n, "getter", "setter")
	case "class_parameter":
		if kotlinChild(n, "binding_pattern_kind") == nil {
			return nil
		}
		d.name, d.kind = kotlinChild(n, "simple_identifier"), KindField
	case "type_alias":
		d.name, d.kind = kotlinChild(n, "type_identifier"), KindType
	case "enum_entry":
		d.name, d.kind = kotlinChild(n, "simple_identifier"), KindVariant
	default:
		return nil
	}
	return []compiledDecl{d}
}

func kotlinPackage(root *sitter.Node, source []byte) string {
	if header := kotlinChild(root, "package_header"); header != nil && !header.HasError() {
		if name := kotlinChild(header, "identifier"); name != nil {
			return compiledNamespaceKey(name.Content(source))
		}
	}
	return ""
}

func kotlinMember(n *sitter.Node) bool {
	if parent := n.Parent(); parent != nil {
		return parent.Type() == "class_body" || parent.Type() == "enum_class_body"
	}
	return false
}

func kotlinModifier(n *sitter.Node, source []byte, group, value string) bool {
	if mods := kotlinChild(n, "modifiers"); mods != nil {
		for i := 0; i < int(mods.NamedChildCount()); i++ {
			candidate := mods.NamedChild(i)
			if candidate.Type() == group && candidate.Content(source) == value {
				return true
			}
		}
	}
	return false
}

func kotlinExtensionScope(n, name *sitter.Node, source []byte) string {
	if name == nil {
		return ""
	}
	for i := 2; i < int(n.ChildCount()); i++ {
		if n.Child(i).StartByte() != name.StartByte() || n.Child(i-1).Type() != "." {
			continue
		}
		receiver := n.Child(i - 2)
		if receiver.HasError() || receiver.IsMissing() {
			return ""
		}
		return "extension " + strings.Join(strings.Fields(receiver.Content(source)), " ")
	}
	return ""
}

func kotlinChild(n *sitter.Node, kinds ...string) *sitter.Node {
	for i := 0; i < int(n.ChildCount()); i++ {
		child := n.Child(i)
		for _, kind := range kinds {
			if child.Type() == kind {
				return child
			}
		}
	}
	return nil
}
