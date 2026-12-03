package types

import (
	"fmt"
	"math"
	"strings"

	"codeberg.org/TauCeti/mangle-go/ast"
)

// MarshalMangle writes the constants admitted by ToAtom as a source fact.
func (f Fact) MarshalMangle() (string, error) {
	atom, err := f.ToAtom()
	if err != nil {
		return "", err
	}
	buf := make([]byte, 0, len(f.Predicate)+2+24*len(atom.Args))
	buf = append(buf, f.Predicate...)
	buf = append(buf, '(')
	for i, arg := range atom.Args {
		if i != 0 {
			buf = append(buf, ", "...)
		}
		text, err := FactConstantSource(arg.(ast.Constant)) // ToAtom constructs only constants.
		if err != nil {
			return "", fmt.Errorf("Fact(%s): argument at index %d: %w", f.Predicate, i, err)
		}
		buf = append(buf, text...)
	}
	return string(append(buf, ')', '.')), nil
}

// FactConstantSource renders a scalar fact argument for the pinned Mangle
// lexer. Both the text exporter and SimpleColumn store these source terms.
func FactConstantSource(c ast.Constant) (string, error) {
	switch c.Type {
	case ast.Float64Type:
		value, _ := c.Float64Value()
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return "", fmt.Errorf("nonfinite float %v", value)
		}
		return string(appendMangleFloat(nil, value)), nil
	case ast.NameType:
		// ast.Name checks path segments but also accepts punctuation that
		// delimits terms in source. Other characters must satisfy CONSTANT_CHAR.
		for _, ch := range c.Symbol {
			if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || strings.ContainsRune("/.-_~%", ch) {
				continue
			}
			return "", fmt.Errorf("name %q cannot be written as a Mangle constant", c.Symbol)
		}
		return c.Symbol, nil
	case ast.StringType:
		escaped, err := ast.Escape(c.Symbol, false)
		if err != nil {
			return "", err
		}
		// The parser normalizes literal carriage returns before unescaping.
		return `"` + strings.ReplaceAll(escaped, "\r", `\x0d`) + `"`, nil
	case ast.NumberType, ast.TimeType, ast.DurationType:
		return c.String(), nil
	default:
		return "", fmt.Errorf("unsupported fact constant type %v", c.Type)
	}
}
