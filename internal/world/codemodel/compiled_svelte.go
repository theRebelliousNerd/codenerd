package codemodel

import sitter "github.com/smacker/go-tree-sitter"

const (
	KindSvelteElement Kind = "svelte_element"
	KindSvelteScript  Kind = "svelte_script"
	KindSvelteStyle   Kind = "svelte_style"
)

// Svelte markup branches are syntax containers. Their tag names come from
// authored opening nodes. Expression text and raw script/style bodies do not
// create elements or bindings.
func svelteRegions(node *sitter.Node, source []byte) []compiledDecl {
	switch node.Type() {
	case "document", "if_statement", "else_if_statement", "else_statement",
		"each_statement", "else_each_statement", "await_statement", "then_statement",
		"catch_statement", "key_statement":
		return []compiledDecl{{body: node, descend: true}}
	case "element":
		return append(svelteRegion(node, source), compiledDecl{body: node, descend: true})
	case "script_element", "style_element":
		return svelteRegion(node, source)
	default:
		return nil
	}
}

func svelteRegion(node *sitter.Node, source []byte) []compiledDecl {
	open := node.NamedChild(0)
	if !nodeOK(open) || (open.Type() != "start_tag" && open.Type() != "self_closing_tag") {
		return nil
	}
	name := open.NamedChild(0)
	if !nodeOK(name) || name.Type() != "tag_name" {
		return nil
	}
	kind := KindSvelteElement
	// Qualify markup keys so an authored <header> cannot collide with the
	// file-level header address. Keep script and style region keys concise.
	keyPrefix := "element."
	if node.Parent().Type() == "document" {
		switch node.Type() {
		case "script_element":
			kind, keyPrefix = KindSvelteScript, ""
		case "style_element":
			kind, keyPrefix = KindSvelteStyle, ""
		}
	}
	region := compiledDecl{name: name, kind: kind, keySeparator: keyPrefix}
	if open.Type() == "self_closing_tag" || svelteVoidTag(name.Content(source)) {
		// The grammar can attach trailing trivia to a void element.
		region.span = open
	} else {
		region.body = node.NamedChild(1)
	}
	return []compiledDecl{region}
}

func svelteVoidTag(name string) bool {
	switch name {
	case "area", "base", "br", "col", "command", "embed", "hr", "img", "input",
		"keygen", "link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}
