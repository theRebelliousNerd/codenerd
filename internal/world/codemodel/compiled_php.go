package codemodel

import sitter "github.com/smacker/go-tree-sitter"

func phpDeclarations(n *sitter.Node, _ []byte) []compiledDecl {
	d := compiledDecl{name: n.ChildByFieldName("name"), body: n.ChildByFieldName("body"), exported: true}
	switch n.Type() {
	case "namespace_definition":
		d.kind, d.descend, d.absoluteOwner = KindNamespace, d.body != nil, true
	case "class_declaration":
		d.kind, d.descend = KindClass, true
	case "interface_declaration":
		d.kind, d.descend = KindInterface, true
	case "trait_declaration":
		d.kind, d.descend = KindTrait, true
	case "enum_declaration":
		d.kind, d.descend = KindEnum, true
	case "enum_case":
		d.kind = KindVariant
	case "function_definition":
		d.kind = KindFunction
	case "method_declaration":
		d.kind, d.exported = KindMethod, phpPublic(n)
	case "const_declaration":
		return phpConstants(n)
	case "compound_statement", "enum_declaration_list":
		// Only namespace and enum bodies are walked by the classifier.
		// Function/method bodies do not descend, so their conditional or
		// deferred declarations never acquire a top-level ref.
		d.body, d.descend = n, true
	default:
		return nil
	}
	return []compiledDecl{d}
}

func phpPublic(n *sitter.Node) bool {
	return !compiledHasModifier(n, "private") && !compiledHasModifier(n, "protected")
}

func phpConstants(n *sitter.Node) []compiledDecl {
	var out []compiledDecl
	exported := phpPublic(n)
	for i := 0; i < int(n.NamedChildCount()); i++ {
		element := n.NamedChild(i)
		if element.Type() != "const_element" {
			continue
		}
		name := directToken(element, "name")
		if name != nil {
			out = append(out, compiledDecl{name: name, kind: KindConst, span: element, exported: exported})
		}
	}
	if len(out) == 1 {
		out[0].span = n
	}
	return out
}
