package factsnap

import (
	"fmt"
	"math"
	"slices"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

// SimpleColumn writes the String of each argument. The pinned formatter
// prints whole floats as integers, which the reader gives a different type.
// Project a floating-point spelling only for serialization, after the store
// has kept the original atoms distinct.
type snapshotColumnStore struct {
	factstore.ReadOnlyFactStore
}

func (s snapshotColumnStore) GetFacts(query ast.Atom, visit func(ast.Atom) error) error {
	return s.ReadOnlyFactStore.GetFacts(query, func(fact ast.Atom) error {
		var args []ast.BaseTerm
		for i, arg := range fact.Args {
			c, ok := arg.(ast.Constant)
			if !ok || c.Type != ast.Float64Type {
				continue
			}
			value, _ := c.Float64Value()
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return fmt.Errorf("%s/%d argument %d: nonfinite float", fact.Predicate.Symbol, fact.Predicate.Arity, i+1)
			}
			if value != math.Trunc(value) {
				continue
			}
			if args == nil {
				args = slices.Clone(fact.Args)
			}
			args[i] = wholeFloatLiteral{Constant: c}
		}
		if args != nil {
			fact.Args = args
		}
		return visit(fact)
	})
}

type wholeFloatLiteral struct{ ast.Constant }

func (f wholeFloatLiteral) String() string { return f.Constant.String() + ".0" }
