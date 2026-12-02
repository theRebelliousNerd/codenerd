//go:build cgo

package gates

import (
	"context"
	"fmt"
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
	"github.com/smacker/go-tree-sitter/javascript"
	"github.com/smacker/go-tree-sitter/python"
	"github.com/smacker/go-tree-sitter/rust"
	"github.com/smacker/go-tree-sitter/typescript/tsx"
	"github.com/smacker/go-tree-sitter/typescript/typescript"
)

func parseTestDeclarations(path, ext string, source []byte) (int, error) {
	var language *sitter.Language
	switch ext {
	case ".py":
		language = python.GetLanguage()
	case ".rs":
		language = rust.GetLanguage()
	case ".js", ".jsx", ".mjs", ".cjs":
		language = javascript.GetLanguage()
	case ".ts", ".mts", ".cts":
		language = typescript.GetLanguage()
	case ".tsx":
		language = tsx.GetLanguage()
	default:
		return 0, nil
	}
	parser := sitter.NewParser()
	defer parser.Close()
	parser.SetLanguage(language)
	tree, err := parser.ParseCtx(context.Background(), nil, source)
	if err != nil {
		return 0, fmt.Errorf("%s: parse test declarations: %w", path, err)
	}
	if tree == nil {
		return 0, fmt.Errorf("%s: test parser returned no syntax tree", path)
	}
	defer tree.Close()
	root := tree.RootNode()
	if root.HasError() {
		return 0, fmt.Errorf("%s: syntax error while parsing test declarations", path)
	}
	switch ext {
	case ".py":
		return pythonTests(root, source), nil
	case ".rs":
		return rustTests(root, source), nil
	default:
		return jsTests(root, source), nil
	}
}

func pythonTests(scope *sitter.Node, source []byte) int {
	if scope == nil {
		return 0
	}
	total := 0
	for i := 0; i < int(scope.NamedChildCount()); i++ {
		node := scope.NamedChild(i)
		if node.Type() == "decorated_definition" {
			node = node.ChildByFieldName("definition")
			if node == nil {
				continue
			}
		}
		switch node.Type() {
		case "function_definition":
			if strings.HasPrefix(testNodeText(node.ChildByFieldName("name"), source), "test") {
				total++
			}
		case "class_definition":
			if strings.HasPrefix(testNodeText(node.ChildByFieldName("name"), source), "Test") {
				total += pythonTests(node.ChildByFieldName("body"), source)
			}
		}
	}
	return total
}

func rustTests(scope *sitter.Node, source []byte) int {
	if scope == nil {
		return 0
	}
	total := 0
	testAttr := false
	for i := 0; i < int(scope.NamedChildCount()); i++ {
		node := scope.NamedChild(i)
		switch node.Type() {
		case "attribute_item":
			testAttr = testAttr || rustTestAttribute(node, source)
			continue
		case "line_comment", "block_comment":
			continue
		case "function_item":
			if testAttr {
				total++
			}
		case "mod_item":
			total += rustTests(node.ChildByFieldName("body"), source)
		}
		testAttr = false
	}
	return total
}

func rustTestAttribute(item *sitter.Node, source []byte) bool {
	for i := 0; i < int(item.NamedChildCount()); i++ {
		attr := item.NamedChild(i)
		if attr.Type() != "attribute" {
			continue
		}
		var path *sitter.Node
		hasArgs := false
		for j := 0; j < int(attr.NamedChildCount()); j++ {
			child := attr.NamedChild(j)
			switch child.Type() {
			case "line_comment", "block_comment":
			case "identifier", "scoped_identifier":
				if path != nil {
					return false
				}
				path = child
			case "token_tree":
				hasArgs = true
			default:
				return false
			}
		}
		if path == nil {
			return false
		}
		if path.Type() == "identifier" {
			return !hasArgs && path.Content(source) == "test"
		}
		return testNodeText(path.ChildByFieldName("path"), source) == "tokio" &&
			testNodeText(path.ChildByFieldName("name"), source) == "test"
	}
	return false
}

func testNodeText(node *sitter.Node, source []byte) string {
	if node == nil {
		return ""
	}
	return node.Content(source)
}

func jsTests(root *sitter.Node, source []byte) int {
	total := 0
	cursor := sitter.NewTreeCursor(root)
	defer cursor.Close()
	for {
		node := cursor.CurrentNode()
		if node.Type() == "call_expression" && jsTestCall(node, source) {
			total++
		}
		if cursor.GoToFirstChild() {
			continue
		}
		for !cursor.GoToNextSibling() {
			if !cursor.GoToParent() {
				return total
			}
		}
	}
}

func jsTestCall(call *sitter.Node, source []byte) bool {
	args := call.ChildByFieldName("arguments")
	if args == nil || args.Type() != "arguments" {
		return false
	}
	n := 0
	for i := 0; i < int(args.NamedChildCount()); i++ {
		arg := args.NamedChild(i)
		if arg.Type() == "comment" {
			continue
		}
		if n == 0 && arg.Type() != "string" && arg.Type() != "template_string" {
			return false
		}
		n++
	}
	fn := call.ChildByFieldName("function")
	return n >= 2 && jsTestRunner(fn, source, true)
}

func jsTestRunner(node *sitter.Node, source []byte, allowEachCall bool) bool {
	if node == nil {
		return false
	}
	switch node.Type() {
	case "identifier":
		name := node.Content(source)
		return name == "it" || name == "test"
	case "member_expression":
		switch testNodeText(node.ChildByFieldName("property"), source) {
		case "only", "skip", "concurrent", "fails", "failing":
			return jsTestRunner(node.ChildByFieldName("object"), source, allowEachCall)
		}
	case "call_expression":
		// Whether passed an array or a tagged template, .each produces a
		// registration function. The .each setup itself contributes no test.
		fn := node.ChildByFieldName("function")
		if allowEachCall && fn != nil && fn.Type() == "member_expression" &&
			testNodeText(fn.ChildByFieldName("property"), source) == "each" {
			return jsTestRunner(fn.ChildByFieldName("object"), source, false)
		}
	}
	return false
}
