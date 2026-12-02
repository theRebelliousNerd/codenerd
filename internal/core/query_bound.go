package core

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
)

// BoundQuery spells the pattern query for pred's rows whose arguments at the
// given positions equal the given values (strings or MangleAtom names).
// Each omitted position is a fresh variable. An invalid binding returns "".
// The kernel uses the store's argument index to answer the pattern.
//
// Before this, per-turn and per-file code asked for whole relations
// (dependency_link: 251k rows, code_calls: 136k on this repository) and
// filtered them in a loop, once per file the model opened.
func BoundQuery(pred string, arity int, bound map[int]any) string {
	if !validBoundBindings(arity, bound) {
		return ""
	}
	var b strings.Builder
	b.WriteString(pred)
	b.WriteByte('(')
	for i := range arity {
		if i > 0 {
			b.WriteString(", ")
		}
		switch v := bound[i].(type) {
		case MangleAtom:
			b.WriteString(string(v))
		case string:
			text, err := ast.Escape(v, false)
			if err != nil {
				return ""
			}
			b.WriteByte('"')
			// The parser normalizes a raw carriage return to a newline.
			b.WriteString(strings.ReplaceAll(text, "\r", `\x0d`))
			b.WriteByte('"')
		default:
			b.WriteString("V")
			b.WriteString(strconv.Itoa(i))
		}
	}
	b.WriteByte(')')
	return b.String()
}

// This matches the Mangle grammar's CONSTANT token. ast.Name only checks
// the shape of slash-separated parts and also accepts non-token characters.
var boundNameToken = regexp.MustCompile(`^(/[A-Za-z0-9._~%-]+)+$`)

func validBoundBindings(arity int, bound map[int]any) bool {
	if arity < 0 {
		return false
	}
	for pos, value := range bound {
		if pos < 0 || pos >= arity {
			return false
		}
		switch v := value.(type) {
		case string:
			if !utf8.ValidString(v) {
				return false
			}
		case MangleAtom:
			if !boundNameToken.MatchString(string(v)) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// QueryBound answers BoundQuery(pred, arity, bound) from the store's argument
// index. Invalid bindings yield no rows.
func (k *RealKernel) QueryBound(pred string, arity int, bound map[int]any) ([]Fact, error) {
	pattern := BoundQuery(pred, arity, bound)
	if pattern == "" {
		return nil, nil
	}
	return k.Query(pattern)
}

// QueryBound routes the bound query as Query routes its predicate.
func (c *CortexKernel) QueryBound(pred string, arity int, bound map[int]any) ([]types.Fact, error) {
	pattern := BoundQuery(pred, arity, bound)
	if pattern == "" {
		return nil, nil
	}
	return c.Query(pattern)
}

// BoundRows returns pred's rows whose arguments at the bound positions equal
// the bound values (a string, or a MangleAtom for a name constant). A querier
// with an argument index (QueryBound: the kernels) answers from it; any other
// querier -- a narrow interface, a test's fake that answers bare predicates --
// is asked for the predicate and its rows are filtered here by string-like
// value. Fact readback can erase the distinction between a Mangle name and a
// string with the same spelling. Indexed queries preserve that distinction.
func BoundRows(q interface {
	Query(predicate string) ([]Fact, error)
}, pred string, arity int, bound map[int]any) ([]Fact, error) {
	if !validBoundBindings(arity, bound) {
		return nil, nil
	}
	if indexed, ok := q.(interface {
		QueryBound(pred string, arity int, bound map[int]any) ([]Fact, error)
	}); ok {
		return indexed.QueryBound(pred, arity, bound)
	}
	rows, err := q.Query(pred)
	if err != nil {
		return nil, err
	}
	out := make([]Fact, 0, len(rows))
rows:
	for _, f := range rows {
		if len(f.Args) != arity {
			continue
		}
		for pos, want := range bound {
			if !matchesBoundValue(f.Args[pos], want) {
				continue rows
			}
		}
		out = append(out, f)
	}
	return out, nil
}

// matchesBoundValue accepts legacy plain-string readback. Explicit names
// supplied by a querier retain their type.
func matchesBoundValue(got, want any) bool {
	switch actual := got.(type) {
	case string:
		switch expected := want.(type) {
		case string:
			return actual == expected
		case MangleAtom:
			return actual == string(expected)
		}
	case MangleAtom:
		expected, ok := want.(MangleAtom)
		return ok && actual == expected
	}
	return false
}
