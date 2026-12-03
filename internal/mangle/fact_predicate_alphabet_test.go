package mangle

import (
	"strings"
	"testing"

	"codenerd/internal/types"
)

func TestFactPredicateNamesMatchPinnedGrammarSubset(t *testing.T) {
	validator := NewAtomValidator()
	for _, tc := range []struct {
		name             string
		grammar, factAPI bool
	}{
		{"a", true, true},
		{"snake_case_9", true, true},
		{"mixedCase9", true, true},
		{"now_value", true, true},
		{"pkg.predicate", true, false},
		{":local", true, false},
		{"", false, false},
		{"1start", false, false},
		{"_start", false, false},
		{"Upper", false, false},
		{"a-dash", false, false},
		{"éclair", false, false},
		{"fäct", false, false},
		{"fÄct", false, false},
		{"p٢", false, false},
		{"p２", false, false},
		{"p\xff", false, false},
		{"temporal", false, false},
		{"descr", false, false},
		{"inclusion", false, false},
		{"now", false, false},
		{"opt", false, false},
		{"bound", false, false},
		{"let", false, false},
		{"do", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.name + "()"
			unit, parseErr := ParseUnit(strings.NewReader(text + "."))
			parsed := parseErr == nil && len(unit.Clauses) == 1 &&
				unit.Clauses[0].Head.Predicate.Symbol == tc.name
			if parsed != tc.grammar {
				t.Fatalf("pinned parser accepted exact predicate: %t, want %t (error %v)", parsed, tc.grammar, parseErr)
			}
			atom, err := (types.Fact{Predicate: tc.name}).ToAtom()
			if (err == nil) != tc.factAPI {
				t.Errorf("Fact.ToAtom: got %v, want accepted=%t", err, tc.factAPI)
			}
			if err == nil && parsed && !atom.Equals(unit.Clauses[0].Head) {
				t.Errorf("typed fact %v differs from parsed head %v", atom, unit.Clauses[0].Head)
			}
			if result := validator.ValidateAtom(text); result.Valid != tc.factAPI {
				t.Errorf("ValidateAtom: got %+v, want accepted=%t", result, tc.factAPI)
			}
		})
	}
}
