package factsnap

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

// SimpleColumn writes each argument as source. Keep the native atoms in the
// store and override a spelling only when the reader would change its value.
type snapshotColumnStore struct {
	factstore.ReadOnlyFactStore
}

func (s snapshotColumnStore) GetFacts(query ast.Atom, visit func(ast.Atom) error) error {
	return s.ReadOnlyFactStore.GetFacts(query, func(fact ast.Atom) error {
		var args []ast.BaseTerm
		for i, arg := range fact.Args {
			c, ok := arg.(ast.Constant)
			if !ok {
				continue
			}
			var literal string
			var err error
			switch c.Type {
			case ast.Float64Type:
				value, _ := c.Float64Value()
				if math.IsNaN(value) || math.IsInf(value, 0) {
					err = fmt.Errorf("nonfinite float")
				} else if value == math.Trunc(value) {
					literal = c.String() + ".0"
				}
			case ast.NameType:
				_, err = types.FactConstantSource(c)
				// SimpleColumn readers unescape names once before parsing them.
				// Escape literal percent signs so /part%2Ftwo stays distinct
				// from the name /part/two in both old and new readers.
				if err == nil && strings.Contains(c.Symbol, "%") {
					literal = strings.ReplaceAll(c.Symbol, "%", "%25")
				}
			case ast.StringType:
				if strings.ContainsRune(c.Symbol, '\r') || !utf8.ValidString(c.Symbol) {
					literal, err = types.FactConstantSource(c)
				}
			}
			if err != nil {
				return fmt.Errorf("%s/%d argument %d: %w", fact.Predicate.Symbol, fact.Predicate.Arity, i+1, err)
			}
			if literal != "" {
				if args == nil {
					args = slices.Clone(fact.Args)
				}
				args[i] = snapshotLiteral{c, literal}
			}
		}
		if args != nil {
			fact.Args = args
		}
		return visit(fact)
	})
}

type snapshotLiteral struct {
	ast.Constant
	source string
}

func (f snapshotLiteral) String() string { return f.source }
