package codemodel

import (
	"context"
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

// ECMAScriptHasModuleSyntax reports the top-level ESM evidence shared by
// CodeDOM and the dependency scanners when considering CommonJS lookup.
func ECMAScriptHasModuleSyntax(root *sitter.Node) bool {
	for i := range int(root.NamedChildCount()) {
		kind := root.NamedChild(i).Type()
		if kind == "import_statement" || kind == "export_statement" {
			return true
		}
	}
	return false
}

// ECMAScriptModuleSource reads a complete authored module request node.
// A require is direct and literal. Comments, string contents, template text,
// member calls, and computed arguments cannot masquerade as module requests.
func ECMAScriptModuleSource(node *sitter.Node, source []byte) (specifier string, require bool) {
	var literal *sitter.Node
	switch node.Type() {
	case "import_statement", "export_statement", "import_require_clause":
		literal = field(node, "source")
		require = node.Type() == "import_require_clause"
	case "call_expression":
		callee := field(node, "function")
		if !nodeOK(callee) {
			return "", false
		}
		require = callee.Type() == "identifier" && callee.Content(source) == "require"
		if !require && callee.Type() != "import" {
			return "", false
		}
		args := field(node, "arguments")
		if !nodeOK(args) {
			return "", false
		}
		for i := range int(args.NamedChildCount()) {
			arg := args.NamedChild(i)
			if arg.Type() == "comment" {
				continue
			}
			if literal != nil {
				if require {
					return "", false
				}
				break // A dynamic import can also pass options.
			}
			literal = arg
		}
	default:
		return "", false
	}
	if !nodeOK(literal) || literal.Type() != "string" || node.HasError() {
		return "", false
	}
	raw := literal.Content(source)
	if len(raw) < 2 {
		return "", false
	}
	specifier = raw[1 : len(raw)-1]
	if strings.ContainsRune(specifier, '\\') {
		// This source-only pass does not interpret JavaScript escapes.
		return "", false
	}
	return specifier, require
}

// ScanECMAScriptModuleSources parses the supplied bounded bytes using the
// source path's grammar. An incomplete JavaScript prefix cannot establish
// the absence of ESM syntax. The scan does not load targets or build bindings.
func ScanECMAScriptModuleSources(ctx context.Context, path string, source []byte, completeSource bool, visit func(specifier string, viaRequire bool)) {
	parser := sitter.NewParser()
	defer parser.Close()
	parser.SetLanguage(scriptGrammar(path))
	tree, err := parser.ParseCtx(ctx, nil, source)
	if err != nil || tree == nil {
		return
	}
	defer tree.Close()
	root := tree.RootNode()
	commonJSLookup := LanguageOf(path) != LangJavaScript || completeSource && !ECMAScriptHasModuleSyntax(root)
	var walk func(*sitter.Node)
	walk = func(node *sitter.Node) {
		if specifier, require := ECMAScriptModuleSource(node, source); specifier != "" {
			visit(specifier, require && commonJSLookup)
		}
		for i := range int(node.NamedChildCount()) {
			walk(node.NamedChild(i))
		}
	}
	walk(root)
}
