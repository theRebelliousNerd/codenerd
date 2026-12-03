//go:build !goexperiment.jsonv2

package types

import (
	"encoding/json"
	"strings"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
)

type legacyFactKey int

func (k legacyFactKey) MarshalText() ([]byte, error) {
	if k == 3 {
		return []byte("other"), nil
	}
	return []byte("same"), nil
}

type legacyOpaqueJSON struct {
	calls *int
}

func (v legacyOpaqueJSON) MarshalJSON() ([]byte, error) {
	*v.calls++
	return []byte(`{"raw":2,"raw":1}`), nil
}

func TestLegacyFactJSONRejectsCollisionsWithoutLosingOpaqueJSON(t *testing.T) {
	colliding := map[legacyFactKey]string{1: "first", 2: "second"}
	wire, err := json.Marshal(colliding)
	if err != nil || strings.Count(string(wire), `"same":`) != 2 {
		t.Fatalf("expected upstream to accept both members: %s, %v", wire, err)
	}
	for _, value := range []any{
		colliding,
		map[string]any{"\xff": colliding},
		[]any{map[string]any{"payload": colliding}},
		&struct {
			Payload any `json:"wire_name"`
		}{colliding},
	} {
		fact := Fact{Predicate: "payload", Args: []any{value}}
		if _, err := MarshalFactJSON(value); err == nil || !strings.Contains(err.Error(), `duplicate member "same"`) {
			t.Errorf("%T: expected explicit collision error, got %v", value, err)
		}
		if _, err := fact.ToAtom(); err == nil {
			t.Errorf("%T: ToAtom admitted the ambiguous map", value)
		}
	}

	calls := 0
	valid := struct {
		Map     map[legacyFactKey]string `json:"map"`
		Raw     json.RawMessage          `json:"raw"`
		Custom  legacyOpaqueJSON         `json:"custom"`
		Ignored map[legacyFactKey]string `json:"-"`
	}{
		Map: map[legacyFactKey]string{1: "first", 3: "third"},
		Raw: json.RawMessage(`{"a":2,"a":1}`), Custom: legacyOpaqueJSON{&calls},
		Ignored: colliding,
	}
	fact := Fact{Predicate: "payload", Args: []any{valid}}
	a, err := fact.ToAtom()
	const want = `{"map":{"other":"third","same":"first"},"raw":{"a":2,"a":1},"custom":{"raw":2,"raw":1}}`
	if err != nil || !ast.String(want).Equals(a.Args[0]) {
		t.Fatalf("unique map and opaque siblings: got %v, %v, want %s", a, err, want)
	}
	if calls != 1 {
		t.Fatalf("custom marshaler ran %d times, want 1", calls)
	}
}
