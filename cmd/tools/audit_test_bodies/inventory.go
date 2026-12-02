package main

import (
	"encoding/csv"
	"go/ast"
	"go/token"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func reportInventory(out io.Writer, root string) error {
	tsv := csv.NewWriter(out)
	tsv.Comma = '\t'
	_ = tsv.Write([]string{"file", "line", "test", "build_constraint", "body"})
	err := walkTestFiles(root, func(fset *token.FileSet, file *ast.File) {
		tags := "none"
		for _, group := range file.Comments {
			if group.Pos() >= file.Package {
				break
			}
			for _, comment := range group.List {
				if expr, ok := strings.CutPrefix(comment.Text, "//go:build "); ok {
					tags = expr
				}
			}
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			param, ok := testParam(file, fn)
			if !ok {
				continue
			}
			p := fset.PositionFor(fn.Pos(), false)
			path, err := filepath.Rel(root, p.Filename)
			if err != nil {
				path = p.Filename
			}
			_ = tsv.Write([]string{filepath.ToSlash(path), strconv.Itoa(p.Line), fn.Name.Name, tags, inventoryBody(fn.Body, param)})
		}
	})
	if err != nil {
		return err
	}
	tsv.Flush()
	return tsv.Error()
}

// Match top-level Go test signatures, including an import alias for testing.
func testParam(file *ast.File, fn *ast.FuncDecl) (string, bool) {
	suffix, ok := strings.CutPrefix(fn.Name.Name, "Test")
	first, _ := utf8.DecodeRuneInString(suffix)
	if !ok || fn.Name.Name == "TestMain" || unicode.IsLower(first) || fn.Recv != nil ||
		fn.Type.TypeParams.NumFields() != 0 || fn.Type.Results.NumFields() != 0 || fn.Type.Params.NumFields() != 1 {
		return "", false
	}
	param := fn.Type.Params.List[0]
	star, ok := param.Type.(*ast.StarExpr)
	if !ok {
		return "", false
	}
	for _, imp := range file.Imports {
		if path, err := strconv.Unquote(imp.Path.Value); err != nil || path != "testing" {
			continue
		}
		alias := "testing"
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		switch typ := star.X.(type) {
		case *ast.SelectorExpr:
			pkg, ok := typ.X.(*ast.Ident)
			if !ok || pkg.Name != alias || typ.Sel.Name != "T" {
				continue
			}
		case *ast.Ident:
			if alias != "." || typ.Name != "T" {
				continue
			}
		default:
			continue
		}
		if len(param.Names) == 0 {
			return "", true
		}
		return param.Names[0].Name, true
	}
	return "", false
}

// Classify only bodies whose visible calls are setup/logging/skip on testing.T
// with no potentially executing arguments. Unclassified is not a pass.
func inventoryBody(body *ast.BlockStmt, param string) string {
	parallel := false
	if body != nil {
		for _, stmt := range body.List {
			if _, ok := stmt.(*ast.EmptyStmt); ok {
				continue
			}
			expr, ok := stmt.(*ast.ExprStmt)
			if !ok {
				return "unclassified"
			}
			call, ok := expr.X.(*ast.CallExpr)
			if !ok {
				return "unclassified"
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return "unclassified"
			}
			receiver, ok := sel.X.(*ast.Ident)
			if !ok || receiver.Name != param {
				return "unclassified"
			}
			switch sel.Sel.Name {
			case "Parallel":
				parallel = true
			case "Log", "Logf", "Skip", "Skipf", "SkipNow", "Helper":
			default:
				return "unclassified"
			}
			for _, arg := range call.Args {
				if _, ok := arg.(*ast.BasicLit); !ok {
					return "unclassified"
				}
			}
		}
	}
	if parallel {
		return "parallel_logging_only"
	}
	return "empty_logging_or_skip_only"
}
