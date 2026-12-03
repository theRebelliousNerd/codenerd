package world

import (
	"path/filepath"
	"strings"

	"codenerd/internal/core"
	"codenerd/internal/world/codemodel"

	sitter "github.com/smacker/go-tree-sitter"
)

func conventionalEntryPointFacts(path string) []core.Fact {
	switch filepath.Base(path) {
	case "__main__.py", "index.js", "index.ts":
		return []core.Fact{entryPointFact(path)}
	default:
		return nil
	}
}

func entryPointFact(path string) core.Fact {
	return core.Fact{Predicate: "entry_point", Args: []any{path}}
}

// goEntryPoint is source evidence for a Go command. Build selection, package
// consistency across files, type checking, and linking belong to the Go toolchain.
func goEntryPoint(path string, content []byte, root *sitter.Node) bool {
	base := filepath.Base(path)
	if filepath.Ext(base) != ".go" || strings.HasSuffix(base, "_test.go") ||
		strings.HasPrefix(base, "_") || strings.HasPrefix(base, ".") || root.HasError() {
		return false
	}
	pkg := childOfType(root, "package_clause")
	if pkg == nil {
		return false
	}
	name := childOfType(pkg, "package_identifier")
	if name == nil || name.Content(content) != "main" {
		return false
	}

	for i := 0; i < int(root.NamedChildCount()); i++ {
		fn := root.NamedChild(i)
		if fn.Type() != "function_declaration" {
			continue
		}
		name := fn.ChildByFieldName("name")
		if name != nil && name.Content(content) == "main" &&
			fn.ChildByFieldName("body") != nil && fn.ChildByFieldName("type_parameters") == nil &&
			emptyGoParameters(fn.ChildByFieldName("parameters")) {
			result := fn.ChildByFieldName("result")
			if result == nil || emptyGoParameters(result) {
				return true
			}
		}
	}
	return false
}

func emptyGoParameters(node *sitter.Node) bool {
	if node == nil || node.Type() != "parameter_list" {
		return false
	}
	for i := 0; i < int(node.NamedChildCount()); i++ {
		if node.NamedChild(i).Type() != "comment" {
			return false
		}
	}
	return true
}

// Legacy scanners accepted Go filename suffixes and unqualified main symbols
// from all of these languages. Refresh their cached owner rows once. The Go
// version differs across the AST size bound so a config change can add or
// retire structural evidence even when the source bytes did not change.
func (s *Scanner) entryPointProjectionVersion(path string, size int64) int {
	switch codemodel.LanguageOf(path) {
	case codemodel.LangGo:
		if s.config.MaxASTFileBytes > 0 && size > s.config.MaxASTFileBytes {
			return 1
		}
		return 2
	case codemodel.LangPython, codemodel.LangJavaScript, codemodel.LangTypeScript, codemodel.LangTSX:
		return 1
	default:
		return 0
	}
}
