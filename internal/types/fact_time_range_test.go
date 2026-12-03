package types

import (
	"math"
	"strings"
	"testing"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
)

func TestFactNativeTimeKeepsExactNanosecondRange(t *testing.T) {
	minimum, maximum := time.Unix(0, math.MinInt64).UTC(), time.Unix(0, math.MaxInt64).UTC()
	for _, instant := range []time.Time{minimum, maximum, minimum.In(time.FixedZone("west", -5*60*60)), time.Unix(-1, 1).UTC()} {
		fact := Fact{Predicate: "observation_time", Args: []any{instant}}
		atom, err := fact.ToAtom()
		if err != nil || !atom.Args[0].(ast.Constant).Equals(ast.Time(instant.UnixNano())) {
			t.Fatalf("representable time %s changed: %v, %v", instant, atom, err)
		}
		if got, want := fact.MangleSource(), "observation_time("+ast.Time(instant.UnixNano()).String()+")."; got != want {
			t.Fatalf("source for %s = %q, want %q", instant, got, want)
		}
	}
	for _, instant := range []time.Time{minimum.Add(-time.Nanosecond), maximum.Add(time.Nanosecond), {}, time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)} {
		fact := Fact{Predicate: "observation_time", Args: []any{"source", instant}}
		if atom, err := fact.ToAtom(); err == nil || !strings.Contains(err.Error(), "index 1") {
			t.Errorf("unrepresentable time %s produced %v, error %v", instant, atom, err)
		}
		if got := fact.MangleSource(); got != "" {
			t.Errorf("generated source containing an unrepresentable time %s: %s", instant, got)
		}
		if !strings.Contains(fact.String(), instant.Format(time.RFC3339Nano)) {
			t.Errorf("display lost the supplied instant %s", instant)
		}
	}
}
