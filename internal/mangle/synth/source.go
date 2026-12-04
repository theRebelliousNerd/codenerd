package synth

import (
	"math"

	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
)

func renderClause(clause ast.Clause) string {
	buf := appendSourceTerm(nil, clause.Head)
	if clause.Premises != nil {
		buf = append(buf, " :- "...)
		for i, term := range clause.Premises {
			if i > 0 {
				buf = append(buf, ", "...)
			}
			buf = appendSourceTerm(buf, term)
		}
	}
	if clause.Transform != nil {
		buf = append(buf, " |> "...)
		for i, stmt := range clause.Transform.Statements {
			if i > 0 {
				buf = append(buf, ", "...)
			}
			if stmt.Var == nil {
				buf = append(buf, "do "...)
			} else {
				buf = append(buf, "let "...)
				buf = append(buf, stmt.Var.Symbol...)
				buf = append(buf, " = "...)
			}
			buf = appendSourceTerm(buf, stmt.Fn)
		}
	}
	return string(append(buf, '.'))
}

// The pinned AST's String methods are display-oriented. Recurse into the
// shapes built by synth so a float literal in any argument reaches the
// source formatter instead of being printed as an integer token.
func appendSourceTerm(buf []byte, term ast.Term) []byte {
	switch term := term.(type) {
	case ast.Atom:
		return appendSourceCall(buf, term.Predicate.Symbol, term.Args)
	case ast.ApplyFn:
		return appendSourceCall(buf, term.Function.Symbol, term.Args)
	case ast.NegAtom:
		return appendSourceTerm(append(buf, '!'), term.Atom)
	case ast.Eq:
		buf = appendSourceTerm(buf, term.Left)
		return appendSourceTerm(append(buf, " = "...), term.Right)
	case ast.Ineq:
		buf = appendSourceTerm(buf, term.Left)
		return appendSourceTerm(append(buf, " != "...), term.Right)
	case ast.Constant:
		if term.Type == ast.Float64Type {
			return types.AppendMangleFloatLiteral(buf, math.Float64frombits(uint64(term.NumValue)))
		}
	}
	return append(buf, term.String()...)
}

func appendSourceCall(buf []byte, symbol string, args []ast.BaseTerm) []byte {
	buf = append(buf, symbol...)
	buf = append(buf, '(')
	for i, arg := range args {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = appendSourceTerm(buf, arg)
	}
	return append(buf, ')')
}
