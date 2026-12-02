// audit_test_bodies rejects Go tests whose bodies contain only logging or are
// empty. Passing this check is not a claim of behavioral coverage; it closes
// the specific log-only placeholder failure without rewarding test counts.
// Run with -inventory and an optional root for a non-enforcing TSV of
// top-level test bodies, including source build constraints. Unclassified
// bodies require review; the report does not execute or prove assertions.
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func inert(body *ast.BlockStmt) bool {
	if body == nil {
		return true
	}
	for _, stmt := range body.List {
		if _, ok := stmt.(*ast.EmptyStmt); ok {
			continue
		}
		expr, ok := stmt.(*ast.ExprStmt)
		if !ok {
			return false
		}
		call, ok := expr.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		switch sel.Sel.Name {
		case "Log", "Logf", "Skip", "Skipf", "SkipNow", "Helper":
		default:
			return false
		}
	}
	return true
}

func walkTestFiles(root string, visit func(*token.FileSet, *ast.File)) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if (strings.HasPrefix(d.Name(), ".") && d.Name() != ".") || d.Name() == "vendor" || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if strings.HasPrefix(filepath.Base(path), ".") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		visit(fset, file)
		return nil
	})
}

func audit(root string) ([]string, error) {
	var failures []string
	err := walkTestFiles(root, func(fset *token.FileSet, file *ast.File) {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
				continue
			}
			if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
				continue
			}
			if _, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr); !ok {
				continue
			}
			if inert(fn.Body) {
				failures = append(failures, fmt.Sprintf("%s: %s has no executable behavior beyond logging", fset.Position(fn.Pos()), fn.Name.Name))
			}
		}
	})
	sort.Strings(failures)
	return failures, err
}

func main() {
	inventory := flag.Bool("inventory", false, "report test body classifications as TSV without enforcing the gate")
	flag.Parse()
	if flag.NArg() > 1 {
		fmt.Fprintln(os.Stderr, "usage: audit_test_bodies [-inventory] [root]")
		os.Exit(2)
	}
	root := "."
	if flag.NArg() == 1 {
		root = flag.Arg(0)
	}
	if *inventory {
		if err := reportInventory(os.Stdout, root); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	failures, err := audit(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, f := range failures {
		fmt.Println(f)
	}
	if len(failures) > 0 {
		os.Exit(1)
	}
	fmt.Println("OK: no empty or log-only Go tests")
}
