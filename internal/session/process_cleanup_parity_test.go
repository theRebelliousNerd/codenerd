package session

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// Every subprocess the session package starts goes through processutil's
// wrappers. The rule is processutil's (internal/processutil/agents.md): a
// raw Run, Start, Output or CombinedOutput on a CommandContext command skips
// the kill scope and the bounded pipe wait.
func TestSessionSubprocesses_UseProcessutilWrappers(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	raw := map[string]bool{"Run": true, "Start": true, "Output": true, "CombinedOutput": true}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		// Names bound to exec.Command / exec.CommandContext in this file.
		cmds := map[string]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, rhs := range as.Rhs {
				if isExecCommand(rhs) && i < len(as.Lhs) {
					if id, ok := as.Lhs[i].(*ast.Ident); ok {
						cmds[id.Name] = true
					}
				}
			}
			return true
		})
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !raw[sel.Sel.Name] {
				return true
			}
			switch x := sel.X.(type) {
			case *ast.Ident:
				if cmds[x.Name] {
					t.Errorf("%s: raw %s.%s(); use processutil.%s", fset.Position(call.Pos()), x.Name, sel.Sel.Name, wrapperFor(sel.Sel.Name))
				}
			case *ast.CallExpr:
				// processutil.NonInteractive(cmd).CombinedOutput() is still the raw method.
				if isExecCommand(x) || isSelector(x.Fun, "processutil", "NonInteractive") {
					t.Errorf("%s: raw .%s() on a command; use processutil.%s", fset.Position(call.Pos()), sel.Sel.Name, wrapperFor(sel.Sel.Name))
				}
			}
			return true
		})
	}
}

func isExecCommand(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	return ok && (isSelector(call.Fun, "exec", "Command") || isSelector(call.Fun, "exec", "CommandContext"))
}

func isSelector(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

func wrapperFor(method string) string {
	if method == "Output" {
		return "CombinedOutput (or Run with a buffer)"
	}
	return method
}
