package core

import (
	"math"
	"testing"
	"time"
)

func TestTypedEDBRejectsTimeThatWrapsOntoHeldFact(t *testing.T) {
	kernel := newTypedEDBKernel(t)
	// The first nanosecond after the maximum wraps to the minimum in int64.
	minimum := time.Unix(0, math.MinInt64).UTC()
	beyond := time.Unix(0, math.MaxInt64).Add(time.Nanosecond).UTC()
	held := Fact{Predicate: "typed_edb", Args: []any{minimum}}
	invalid := Fact{Predicate: "typed_edb", Args: []any{beyond}}
	if err := kernel.Assert(held); err != nil {
		t.Fatal(err)
	}
	baseline := mustFingerprint(t, kernel)
	if err := kernel.Assert(invalid); err == nil {
		t.Error("an instant outside the signed nanosecond range was acknowledged as already held")
	}
	if err := kernel.RetractExactFactsBatch([]Fact{invalid}); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, kernel, "typed_edb(V)", 1)
	if got := mustFingerprint(t, kernel); got != baseline {
		t.Fatal("an out-of-range retraction changed the held fingerprint")
	}
	if err := kernel.RetractExactFact(held); err != nil {
		t.Fatal(err)
	}
	if err := kernel.LoadFacts([]Fact{invalid, held}); err != nil {
		t.Fatal(err)
	}
	if got := mustFingerprint(t, kernel); got != baseline {
		t.Fatal("bulk load did not retain the representable time")
	}
	for _, fact := range kernel.GetBaseFacts() {
		if fact.Predicate == "typed_edb" && !fact.Args[0].(time.Time).Equal(minimum) {
			t.Fatalf("bulk load stored the unrepresentable instant: %v", fact)
		}
	}
}
