//go:build !goexperiment.jsonv2

package core

import (
	"encoding/json"
	"fmt"
	"testing"
)

type legacyEDBKey int

func (k legacyEDBKey) MarshalText() ([]byte, error) {
	if k == 3 {
		return []byte("other"), nil
	}
	return []byte("same"), nil
}

func TestLegacyTypedEDBRejectsCollisionsAndKeepsUniqueMapIdentity(t *testing.T) {
	k := newTypedEDBKernel(t)
	collision := Fact{Predicate: "typed_edb", Args: []any{map[legacyEDBKey]string{1: "one", 2: "two"}}}
	if err := k.Assert(collision); err == nil {
		t.Fatal("Assert admitted colliding keys")
	}
	// Bulk loading skips rejected rows and keeps the rest of the batch.
	if err := k.LoadFacts([]Fact{collision}); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, k, "typed_edb(V)", 0)

	unique := Fact{Predicate: "typed_edb", Args: []any{[]any{
		map[legacyEDBKey]string{1: "one", 3: "three"},
		json.RawMessage(`{"raw":2,"raw":1}`),
	}}}
	const wire = `[{"other":"three","same":"one"},{"raw":2,"raw":1}]`
	if err := k.Assert(unique); err != nil {
		t.Fatal(err)
	}
	if err := k.LoadFacts([]Fact{unique}); err != nil {
		t.Fatal(err)
	}
	query := fmt.Sprintf("typed_edb(%q)", wire)
	assertTypedEDBQueryCount(t, k, query, 1)
	if err := k.RetractExactFact(unique); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, k, query, 0)
}
