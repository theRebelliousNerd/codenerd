package codemodel

import (
	"bytes"
	"context"
	"regexp"
	"sort"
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

// The pinned grammar expects an automatic semicolon before the closing brace
// of a compact interface even when Kotlin permits the final abstract member
// to terminate there. Validate with an explicit separator in a shadow buffer.
// A clean, structurally identical tree witnesses the omission. Extraction
// still uses the original tree, including its exact source positions.
func validateKotlinCompactInterfaces(parser *sitter.Parser, root *sitter.Node, source []byte) bool {
	var insertions []int
	var visit func(*sitter.Node)
	visit = func(n *sitter.Node) {
		if !n.HasError() {
			return
		}
		for i := 0; i < int(n.ChildCount()); i++ {
			visit(n.Child(i))
		}
		if separator, ok := kotlinCompactInterfaceSeparator(n, source); ok {
			insertions = append(insertions, int(separator))
		}
	}
	visit(root)
	if len(insertions) == 0 {
		return false
	}
	// The depth-first walk visits closing braces in source order.
	compatible := make([]byte, 0, len(source)+len(insertions))
	cursor := 0
	for i, at := range insertions {
		compatible = append(compatible, source[cursor:at]...)
		insertions[i] = len(compatible)
		compatible = append(compatible, ';')
		cursor = at
	}
	compatible = append(compatible, source[cursor:]...)
	tree, err := parser.ParseCtx(context.Background(), nil, compatible)
	if tree == nil {
		return false
	}
	defer tree.Close()
	validated := tree.RootNode()
	return err == nil && !validated.HasError() && kotlinSameValidationTree(root, validated, insertions)
}

// The explicit semicolon, like the missing automatic semicolon, is hidden
// in the Kotlin grammar. All visible nodes must retain their original type
// and source range, and no original visible error or missing token can pass.
func kotlinSameValidationTree(original, validated *sitter.Node, insertions []int) bool {
	unshift := func(offset uint32) uint32 {
		return offset - uint32(sort.SearchInts(insertions, int(offset)))
	}
	if original.IsError() || original.IsMissing() ||
		original.Type() != validated.Type() || original.ChildCount() != validated.ChildCount() ||
		original.StartByte() != unshift(validated.StartByte()) ||
		original.EndByte() != unshift(validated.EndByte()) {
		return false
	}
	for i := 0; i < int(original.ChildCount()); i++ {
		if !kotlinSameValidationTree(original.Child(i), validated.Child(i), insertions) {
			return false
		}
	}
	return true
}

func kotlinCompactInterfaceSeparator(body *sitter.Node, source []byte) (uint32, bool) {
	if !kotlinInterfaceBody(body) || body.IsError() || body.ChildCount() < 3 {
		return 0, false
	}
	closing := body.Child(int(body.ChildCount()) - 1)
	if closing.Type() != "}" || closing.IsMissing() {
		return 0, false
	}
	last := closing.PrevSibling()
	for last != nil && last.Type() == "multiline_comment" && !last.HasError() {
		last = last.PrevSibling()
	}
	if !kotlinNominalAbstractMethod(last) {
		return 0, false
	}
	gap := closing.PrevSibling().EndByte()
	end := closing.StartByte()
	if gap > end {
		return 0, false
	}
	for _, b := range source[gap:end] {
		if b != ' ' && b != '\t' {
			return 0, false
		}
	}
	return end, true
}

// This only proposes offsets. The Kotlin tree must show that every offset
// is between two eligible declarations before the shadow parse is used.
var kotlinAdjacentMethodHint = regexp.MustCompile(`:[ 	]*[A-Za-z_][A-Za-z_0-9]*[ 	]+(fun)[ 	]`)

func reparseKotlinAdjacentMethods(parser *sitter.Parser, root *sitter.Node, source []byte) *sitter.Tree {
	var offsets []int
	var collect func(*sitter.Node)
	collect = func(n *sitter.Node) {
		if !n.HasError() {
			return
		}
		if n.IsError() {
			start := int(n.StartByte())
			for _, match := range kotlinAdjacentMethodHint.FindAllSubmatchIndex(source[start:n.EndByte()], -1) {
				offsets = append(offsets, start+match[2]-1)
			}
			return
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			collect(n.NamedChild(i))
		}
	}
	collect(root)
	if len(offsets) == 0 {
		return nil
	}

	// Replace one byte of horizontal whitespace at each proposed boundary.
	// This keeps the original positions for every node, including its lines
	// and byte offsets, and leaves all original declaration text untouched.
	shadow := bytes.Clone(source)
	for _, offset := range offsets {
		shadow[offset] = ';'
	}
	tree, err := parser.ParseCtx(context.Background(), nil, shadow)
	if tree == nil {
		return nil
	}
	parsed := tree.RootNode()
	if err == nil && kotlinProveAdjacentMethodBoundaries(parsed, source, offsets, nil) &&
		(!parsed.HasError() || validateKotlinCompactInterfaces(parser, parsed, shadow)) {
		return tree
	}
	tree.Close()
	return nil
}

type kotlinWrittenRange struct{ start, end uint32 }

const kotlinMaxParserGaps = 4

// The pinned parser can retain a complete first method in an error node,
// then resume at the next method's parameter list. The complete method's
// end provides a candidate separator without scanning for declaration text.
// Each accepted separator must recover two adjacent interface members and
// preserve the complete method's original source span.
func reparseKotlinParserGaps(parser *sitter.Parser, root *sitter.Node, source []byte) *sitter.Tree {
	anchors := make(map[int]kotlinWrittenRange)
	kotlinCollectMethodGaps(root, source, anchors)
	if len(anchors) == 0 || len(anchors) > kotlinMaxParserGaps {
		return nil
	}
	shadow := bytes.Clone(source)
	offsets := make([]int, 0, len(anchors))
	for offset := range anchors {
		shadow[offset] = ';'
		offsets = append(offsets, offset)
	}
	sort.Ints(offsets)
	tree, err := parser.ParseCtx(context.Background(), nil, shadow)
	if tree == nil {
		return nil
	}
	parsed := tree.RootNode()
	if err == nil && kotlinProveAdjacentMethodBoundaries(parsed, source, offsets, anchors) &&
		(!parsed.HasError() || validateKotlinCompactInterfaces(parser, parsed, shadow)) {
		return tree
	}
	tree.Close()
	return nil
}

func kotlinCollectMethodGaps(n *sitter.Node, source []byte, anchors map[int]kotlinWrittenRange) {
	if len(anchors) > kotlinMaxParserGaps || !n.HasError() {
		return
	}
	if n.IsError() || kotlinInterfaceBody(n) {
		for i := 0; i+1 < int(n.ChildCount()); i++ {
			method, next := n.Child(i), n.Child(i+1)
			if next.IsError() && next.ChildCount() > 0 {
				next = next.Child(0)
			}
			if !kotlinNominalAbstractMethod(method) || next.Type() != "(" || next.IsMissing() {
				continue
			}
			end, limit := method.EndByte(), next.StartByte()
			pos := end
			for pos < limit && (source[pos] == ' ' || source[pos] == '\t') {
				pos++
			}
			if pos > end && pos < limit {
				anchors[int(pos-1)] = kotlinWrittenRange{method.StartByte(), end}
				if len(anchors) > kotlinMaxParserGaps {
					return
				}
			}
		}
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		kotlinCollectMethodGaps(n.NamedChild(i), source, anchors)
	}
}

func kotlinProveAdjacentMethodBoundaries(root *sitter.Node, source []byte, offsets []int, anchors map[int]kotlinWrittenRange) bool {
	proven := 0
	var walk func(*sitter.Node)
	walk = func(n *sitter.Node) {
		if proven == len(offsets) || int(n.EndByte()) <= offsets[proven] || int(n.StartByte()) > offsets[proven]+1 {
			return
		}
		if kotlinNominalAbstractMethod(n) && int(n.StartByte()) == offsets[proven]+1 {
			if kotlinInterfaceBody(n.Parent()) {
				previous := n.PrevNamedSibling()
				if kotlinNominalAbstractMethod(previous) && int(previous.EndByte()) <= offsets[proven] &&
					len(bytes.Trim(source[previous.EndByte():n.StartByte()], " \t")) == 0 {
					anchor, anchored := anchors[offsets[proven]]
					if !anchored || (kotlinWrittenRange{previous.StartByte(), previous.EndByte()}) == anchor {
						proven++
					}
				}
			}
		}
		for i := 0; i < int(n.NamedChildCount()); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return proven == len(offsets)
}

func kotlinInterfaceBody(body *sitter.Node) bool {
	if body == nil || body.Type() != "class_body" {
		return false
	}
	owner := body.Parent()
	return owner != nil && owner.Type() == "class_declaration" && kotlinChild(owner, "interface") != nil
}

func kotlinNominalAbstractMethod(n *sitter.Node) bool {
	return n != nil && n.Type() == "function_declaration" && !n.HasError() &&
		n.ChildCount() > 0 && n.Child(int(n.ChildCount())-1).Type() == "user_type" &&
		kotlinChild(n, "function_body") == nil
}
