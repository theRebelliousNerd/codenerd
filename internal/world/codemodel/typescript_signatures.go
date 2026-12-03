package codemodel

import sitter "github.com/smacker/go-tree-sitter"

// TypeScriptSignatures collects written function signatures from an existing
// TypeScript or TSX tree. These elements have source identity and no runtime
// binding. The caller supplies exactly the source used to build the tree.
func TypeScriptSignatures(root *sitter.Node, source string) []Element {
	s := newScrape("", "", "", source, LangTypeScript)
	var out []Element
	var visit func(n, span *sitter.Node, owner string, exported bool)
	visit = func(n, span *sitter.Node, owner string, exported bool) {
		if !nodeOK(n) {
			return
		}
		switch n.Type() {
		case "function_signature":
			name := field(n, "name")
			if n.HasError() || !nodeOK(name) || name.Type() != "identifier" {
				return
			}
			if span == nil {
				span = n
			}
			if span.HasError() {
				return
			}
			start, doc := s.leadingDoc(span)
			e := Element{
				Name: s.text(name), Kind: KindFunctionSignature, Receiver: owner,
				Start: start, End: int(span.EndByte()), Doc: doc,
				NameStart: int(name.StartByte()), NameEnd: int(name.EndByte()),
				namedExport: exported, Exported: exported,
			}
			s.place(&e, span)
			out = append(out, e)
		case "program", "statement_block":
			for i := 0; i < int(n.NamedChildCount()); i++ {
				visit(n.NamedChild(i), nil, owner, false)
			}
		case "export_statement":
			visit(field(n, "declaration"), n, owner, true)
		case "ambient_declaration":
			if span == nil {
				span = n
			}
			for i := 0; i < int(n.NamedChildCount()); i++ {
				child := n.NamedChild(i)
				if child.Type() == "statement_block" {
					visit(child, nil, "global", false)
				} else {
					visit(child, span, owner, exported)
				}
			}
		case "internal_module", "module":
			name := s.text(field(n, "name"))
			if name == "" {
				return
			}
			if owner != "" {
				name = owner + "." + name
			}
			visit(field(n, "body"), nil, name, false)
		}
	}
	visit(root, nil, "", false)
	assignKeys(out, goBaseKey)
	return out
}
