package core

import (
	"encoding/json"
	"strconv"
	"testing"
)

// The identity encoder preserves common scalar spellings and separates typed
// identity where the old display format would collide.
func TestCanonKeys_TypedIdentity(t *testing.T) {
	k := &RealKernel{}
	for _, tc := range []struct {
		v    any
		want string
		key  string
	}{
		{MangleAtom("/ok"), "/ok", ""},
		{"plain text", strconv.Quote("plain text"), ""},
		{"quote\" and \\slash", strconv.Quote("quote\" and \\slash"), ""},
		{"nbsp and​zero-width", strconv.Quote("nbsp and​zero-width"), ""},
		{"bad\xffutf8", strconv.Quote("bad\xffutf8"), ""},
		{int64(-42), "-42", ""},
		{uint16(7), "7", `host-json:"""uint16""7"`},
		{2.5, "2.5", "float:4004000000000000"},
		{json.Number("12"), "12", `host-json:"encoding/json""json.Number""12"`},
		{json.Number("1.5e3"), "1500", `host-json:"encoding/json""json.Number""1.5e3"`},
		{[]byte("raw"), strconv.Quote("raw"), `host-json:"""[]uint8"` + strconv.Quote(`"cmF3"`)},
		{true, "/true", ""},
		{nil, "null", "invalid-json"},
	} {
		if got := canonValue(tc.v); got != tc.want {
			t.Errorf("canonValue(%#v) = %q, want %q", tc.v, got, tc.want)
		}
		key := k.canonFact(Fact{Predicate: "p", Args: []any{tc.v, int64(1)}})
		wantArg := tc.key
		if wantArg == "" {
			wantArg = tc.want
		}
		if want := "p(" + wantArg + ",1)"; key != want {
			t.Errorf("canonFact key for %#v = %q, want %q", tc.v, key, want)
		}
	}
	punctuated := Fact{Predicate: "p", Args: []any{MangleAtom("/a,/b")}}
	separate := Fact{Predicate: "p", Args: []any{MangleAtom("/a"), MangleAtom("/b")}}
	if k.canonFact(punctuated) == k.canonFact(separate) {
		t.Error("punctuation inside a native name must preserve argument boundaries")
	}
}

func BenchmarkEDBIdentityScalarKey(b *testing.B) {
	kernel := new(RealKernel)
	fact := Fact{Predicate: "identity_row", Args: []any{"pkg/fixture.go", int64(23), MangleAtom("/declaration")}}
	b.ReportAllocs()
	for b.Loop() {
		if key := kernel.canonFact(fact); key == "" {
			b.Fatal("empty identity")
		}
	}
}
