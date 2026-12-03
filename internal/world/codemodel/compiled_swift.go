package codemodel

import (
	"bytes"
	"context"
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

// The pinned Swift grammar recovers typed throws inconsistently. Use its
// throws tokens to locate candidates, and accept a shadow parse only when
// every candidate lands in a declaration's throws clause and the entire
// shadow tree parses cleanly. Blanking preserves byte and line offsets. The
// original source still supplies spans, signatures, and revisions.
func reparseSwiftTypedThrows(parser *sitter.Parser, root *sitter.Node, source []byte) (*sitter.Tree, map[uint32]uint32) {
	var compatible []byte
	candidates := make(map[uint32]uint32)
	walkSwiftThrows(root, func(n *sitter.Node) {
		if n.Content(source) != "throws" {
			return
		}
		i := int(n.EndByte())
		for i < len(source) && (source[i] == ' ' || source[i] == '\t') {
			i++
		}
		if i == len(source) || source[i] != '(' {
			return
		}
		span := swiftThrownType{remaining: source[i+1:]}
		if !span.nominal(0) || !span.take(')') {
			return
		}
		if compatible == nil {
			compatible = bytes.Clone(source)
		}
		end := len(source) - len(span.remaining)
		for j := i; j < end; j++ {
			if compatible[j] != '\n' && compatible[j] != '\r' {
				compatible[j] = ' '
			}
		}
		candidates[n.StartByte()] = uint32(end)
	})
	if compatible == nil {
		return nil, nil
	}
	tree, err := parser.ParseCtx(context.Background(), nil, compatible)
	if tree == nil {
		return nil, nil
	}
	if err == nil && !tree.RootNode().HasError() {
		ends := make(map[uint32]uint32)
		walkSwiftThrows(tree.RootNode(), func(n *sitter.Node) {
			end, ok := candidates[n.StartByte()]
			if !ok || !swiftDeclarationThrows(n) {
				return
			}
			parent := n.Parent()
			// A protocol requirement without a return type or body can
			// end at the throws token in the shadow tree.
			if end > parent.EndByte() {
				ends[parent.StartByte()] = end
			}
			delete(candidates, n.StartByte())
		})
		if len(candidates) == 0 {
			return tree, ends
		}
	}
	tree.Close()
	return nil, nil
}

func walkSwiftThrows(n *sitter.Node, visit func(*sitter.Node)) {
	if n.Type() == "throws" {
		visit(n)
	}
	for i := 0; i < int(n.ChildCount()); i++ {
		walkSwiftThrows(n.Child(i), visit)
	}
}

func swiftDeclarationThrows(n *sitter.Node) bool {
	parent := n.Parent()
	if parent == nil {
		return false
	}
	switch parent.Type() {
	case "function_declaration", "protocol_function_declaration", "init_declaration":
	default:
		return false
	}
	preceding := n.PrevSibling()
	if preceding != nil && preceding.Type() == "async" {
		preceding = preceding.PrevSibling()
	}
	return preceding != nil && preceding.Type() == ")" && !preceding.IsMissing()
}

// swiftThrownType recognizes a conservative subset of Swift types: ASCII
// capitalized nominal names, qualification, and nested generic arguments.
type swiftThrownType struct {
	remaining []byte
}

func (s *swiftThrownType) nominal(depth int) bool {
	if depth == 32 || !s.identifier() {
		return false
	}
	for {
		if s.take('<') {
			for {
				if !s.nominal(depth + 1) {
					return false
				}
				if s.take('>') {
					break
				}
				if !s.take(',') {
					return false
				}
				if s.take('>') {
					break // Swift allows a trailing generic argument comma.
				}
			}
		}
		if !s.take('.') {
			return true
		}
		if !s.identifier() {
			return false
		}
	}
}

func (s *swiftThrownType) identifier() bool {
	s.skipSpace()
	if len(s.remaining) == 0 || s.remaining[0] < 'A' || s.remaining[0] > 'Z' {
		return false
	}
	s.remaining = s.remaining[1:]
	for len(s.remaining) > 0 {
		c := s.remaining[0]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			break
		}
		s.remaining = s.remaining[1:]
	}
	return true
}

func (s *swiftThrownType) take(token byte) bool {
	s.skipSpace()
	if len(s.remaining) == 0 || s.remaining[0] != token {
		return false
	}
	s.remaining = s.remaining[1:]
	return true
}

func (s *swiftThrownType) skipSpace() {
	for len(s.remaining) > 0 {
		switch s.remaining[0] {
		case ' ', '\t', '\r', '\n':
			s.remaining = s.remaining[1:]
		default:
			return
		}
	}
}
