package core

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
)

func newTypedEDBKernel(t *testing.T) *RealKernel {
	t.Helper()
	kernel := newRealKernelBase()
	kernel.AppendPolicy(`
		Decl typed_edb(Value) bound [/any].
		Decl typed_number(Value) bound [/number].
		Decl typed_text(Value) bound [/string].
		Decl typed_integer_present() bound [].
		Decl typed_float_present() bound [].
		Decl normalized_number_present() bound [].
		typed_integer_present() :- typed_edb(2).
		typed_float_present() :- typed_edb(2.0).
		normalized_number_present() :- typed_number(2).
	`)
	if err := kernel.Evaluate(); err != nil {
		t.Fatal(err)
	}
	return kernel
}

func TestTypedEDBIdentityAcrossWritesAndRetraction(t *testing.T) {
	facts := []Fact{
		{Predicate: "typed_edb", Args: []any{int64(2)}},
		{Predicate: "typed_edb", Args: []any{float64(2)}},
	}
	wanted := []string{"typed_edb(2)", "typed_edb(2.0)"}
	var sameContent string
	for _, via := range []string{"assert", "bulk", "reverse bulk"} {
		t.Run(via, func(t *testing.T) {
			kernel := newTypedEDBKernel(t)
			switch via {
			case "assert":
				for _, fact := range facts {
					if err := kernel.Assert(fact); err != nil {
						t.Fatal(err)
					}
				}
			case "bulk", "reverse bulk":
				batch := []Fact{facts[0], facts[1], facts[0], facts[1]}
				if via == "reverse bulk" {
					slices.Reverse(batch)
				}
				if err := kernel.LoadFacts(batch); err != nil {
					t.Fatal(err)
				}
			}
			for _, query := range wanted {
				assertTypedEDBQueryCount(t, kernel, query, 1)
			}
			assertTypedEDBQueryCount(t, kernel, "typed_integer_present", 1)
			assertTypedEDBQueryCount(t, kernel, "typed_float_present", 1)
			state := mustFingerprint(t, kernel)
			if sameContent == "" {
				sameContent = state
			} else if state != sameContent {
				t.Errorf("write order or method changed the typed EDB fingerprint")
			}
			if err := kernel.RetractExactFactsBatch(facts[1:]); err != nil {
				t.Fatal(err)
			}
			assertTypedEDBQueryCount(t, kernel, wanted[0], 1)
			assertTypedEDBQueryCount(t, kernel, wanted[1], 0)
			assertTypedEDBQueryCount(t, kernel, "typed_integer_present", 1)
			assertTypedEDBQueryCount(t, kernel, "typed_float_present", 0)
			if err := kernel.RetractExactFact(facts[0]); err != nil {
				t.Fatal(err)
			}
			assertTypedEDBQueryCount(t, kernel, wanted[0], 0)
		})
	}
}

func TestTypedEDBIdentityOfNamesTemporalAndContainers(t *testing.T) {
	kernel := newTypedEDBKernel(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	floats := []float64{1.25, math.Nextafter(1.25, 2)}
	pairs := []struct {
		value any
		term  ast.Constant
	}{
		{MangleAtom("/marker"), mustNameForTypedEDB(t, "/marker")},
		{types.MangleString("/marker"), ast.String("/marker")},
		{time.Second, ast.Duration(int64(time.Second))},
		{"1s", ast.String("1s")},
		{at, ast.Time(at.UnixNano())},
		{at.String(), ast.String(at.String())},
		{int64(0), ast.Number(0)},
		{float64(0), ast.Float64(0)},
		{floats[0], ast.Float64(floats[0])},
		{floats[1], ast.Float64(floats[1])},
		{[]any{true}, ast.String(`[true]`)},
		{[]any{"/true"}, ast.String(`["/true"]`)},
		{[]int(nil), ast.String("null")},
		{[]int{}, ast.String("[]")},
	}
	batch := make([]Fact, 0, len(pairs))
	for _, pair := range pairs {
		batch = append(batch, Fact{Predicate: "typed_edb", Args: []any{pair.value}})
	}
	if err := kernel.LoadFacts(batch); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, kernel, "typed_edb(V)", len(pairs))
	kernel.mu.RLock()
	defer kernel.mu.RUnlock()
	for _, pair := range pairs {
		query := ast.NewAtom("typed_edb", pair.term)
		count := 0
		if err := kernel.store.GetFacts(query, func(atom ast.Atom) error {
			if !atom.Equals(query) {
				return fmt.Errorf("returned different typed atom %v", atom)
			}
			count++
			return nil
		}); count != 1 || err != nil {
			t.Errorf("typed %T %v: %d witnesses, %v", pair.value, pair.value, count, err)
		}
	}
}

func TestTypedEDBIdentityPreservesNormalizedSupport(t *testing.T) {
	kernel := newTypedEDBKernel(t)
	integer := Fact{Predicate: "typed_number", Args: []any{int64(2)}}
	float := Fact{Predicate: "typed_number", Args: []any{float64(2)}}
	if err := kernel.AssertBatch([]Fact{integer, float}); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, kernel, "typed_number(2)", 1)
	assertTypedEDBQueryCount(t, kernel, "typed_number(2.0)", 0)
	assertTypedEDBQueryCount(t, kernel, "normalized_number_present", 1)
	if err := kernel.RetractExactFact(integer); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, kernel, "normalized_number_present", 1)
	if err := kernel.RetractExactFact(float); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, kernel, "normalized_number_present", 0)
}

func TestTypedEDBIdentityChecksCollidingNameAdmission(t *testing.T) {
	kernel := newTypedEDBKernel(t)
	if err := kernel.Assert(Fact{Predicate: "typed_text", Args: []any{"/marker"}}); err != nil {
		t.Fatal(err)
	}
	if err := kernel.Assert(Fact{Predicate: "typed_text", Args: []any{MangleAtom("/marker")}}); err == nil {
		t.Error("an explicit name cannot bypass a text declaration by sharing the plain string's key")
	}
	assertTypedEDBQueryCount(t, kernel, `typed_text("/marker")`, 1)
}

func TestTypedEDBIdentityFingerprintKeepsNullAndEmptyApart(t *testing.T) {
	a, b := newTypedEDBKernel(t), newTypedEDBKernel(t)
	for _, tc := range []struct {
		kernel *RealKernel
		value  []int
		query  string
	}{{a, nil, `typed_edb("null")`}, {b, []int{}, `typed_edb("[]")`}} {
		if err := tc.kernel.Assert(Fact{Predicate: "typed_edb", Args: []any{tc.value}}); err != nil {
			t.Fatal(err)
		}
		assertTypedEDBQueryCount(t, tc.kernel, tc.query, 1)
	}
	if mustFingerprint(t, a) == mustFingerprint(t, b) {
		t.Error("null and empty JSON values have the same kernel fingerprint")
	}
}

func assertTypedEDBQueryCount(t *testing.T, kernel *RealKernel, query string, want int) {
	t.Helper()
	if found, err := kernel.Query(query); len(found) != want || err != nil {
		t.Errorf("Query(%s) = %v, %v; want %d witnesses", query, found, err, want)
	}
}

func mustNameForTypedEDB(t *testing.T, symbol string) ast.Constant {
	t.Helper()
	value, err := ast.Name(symbol)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

type edbJSONPointer struct {
	Value int `json:"value,omitempty"`
}

type edbJSONProjection int

type edbJSONText string

func (edbJSONProjection) String() string { return "same diagnostic" }

func (v edbJSONProjection) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct{ Projected int }{int(v)})
}

func TestTypedEDBIdentityUsesAdmittedJSONFallback(t *testing.T) {
	kernel := newTypedEDBKernel(t)
	values := []any{ast.Number(1), ast.Number(2), &edbJSONPointer{3}, &edbJSONPointer{4}, edbJSONProjection(5), edbJSONProjection(6)}
	queries := make([]string, 0, len(values))
	for _, value := range values {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		queries = append(queries, fmt.Sprintf("typed_edb(%q)", string(encoded)))
	}
	for _, value := range values[:3] {
		if err := kernel.Assert(Fact{Predicate: "typed_edb", Args: []any{value}}); err != nil {
			t.Fatal(err)
		}
	}
	batch := make([]Fact, 0, len(values))
	for _, value := range values {
		batch = append(batch, Fact{Predicate: "typed_edb", Args: []any{value}})
	}
	if err := kernel.LoadFacts(batch); err != nil {
		t.Fatal(err)
	}
	for _, query := range queries {
		assertTypedEDBQueryCount(t, kernel, query, 1)
	}
	for _, explicit := range []any{[]int(nil), map[string]any{}} {
		if err := kernel.Assert(Fact{Predicate: "typed_edb", Args: []any{explicit}}); err != nil {
			t.Fatal(err)
		}
	}
	var invalid []Fact
	for _, value := range []any{(*edbJSONPointer)(nil), &edbJSONPointer{}} {
		fact := Fact{Predicate: "typed_edb", Args: []any{value}}
		if err := kernel.Assert(fact); err == nil {
			t.Errorf("invalid same-type %v bypassed admission", value)
		}
		invalid = append(invalid, fact)
	}
	if err := kernel.RetractExactFactsBatch(invalid); err != nil {
		t.Fatal(err)
	}
	for _, query := range queries {
		assertTypedEDBQueryCount(t, kernel, query, 1)
	}
	assertTypedEDBQueryCount(t, kernel, `typed_edb("null")`, 1)
	assertTypedEDBQueryCount(t, kernel, `typed_edb("{}")`, 1)
	if err := kernel.RetractExactFactsBatch([]Fact{batch[1], batch[3], batch[5]}); err != nil {
		t.Fatal(err)
	}
	for i, query := range queries {
		assertTypedEDBQueryCount(t, kernel, query, 1-i%2)
	}
}

func TestTypedEDBIdentityRetainsIndependentJSONAliasSupport(t *testing.T) {
	kernel := newTypedEDBKernel(t)
	fallback := Fact{Predicate: "typed_edb", Args: []any{json.RawMessage("[1]")}}
	container := Fact{Predicate: "typed_edb", Args: []any{[]int{1}}}
	if err := kernel.AssertBatch([]Fact{fallback, container}); err != nil {
		t.Fatal(err)
	}
	const query = `typed_edb("[1]")`
	assertTypedEDBQueryCount(t, kernel, query, 1)
	if err := kernel.RetractExactFact(fallback); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, kernel, query, 1)
	if err := kernel.RetractExactFactsBatch([]Fact{container}); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, kernel, query, 0)
}

func TestTypedEDBIdentityFingerprintsCustomJSONOutput(t *testing.T) {
	pairs := []struct {
		left, right any
	}{
		{edbJSONProjection(1), edbJSONProjection(2)},
		{types.MangleString("marker"), edbJSONText("marker")},
		{time.Second, uint64(time.Second)},
	}
	for _, pair := range pairs {
		left := fingerprintOfTypedEDBValue(t, pair.left)
		right := fingerprintOfTypedEDBValue(t, pair.right)
		if left == right {
			t.Errorf("different admitted outputs from %T(%v) and %T(%v) have one fingerprint", pair.left, pair.left, pair.right, pair.right)
		}
	}
}

func fingerprintOfTypedEDBValue(t *testing.T, value any) string {
	t.Helper()
	kernel := newTypedEDBKernel(t)
	fact := Fact{Predicate: "typed_edb", Args: []any{value}}
	if err := kernel.Assert(fact); err != nil {
		t.Fatal(err)
	}
	want, err := fact.ToAtom()
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := mustFingerprint(t, kernel)
	if !kernel.store.Contains(want) {
		t.Fatalf("kernel failed to retain %v", want)
	}
	return fingerprint
}

type edbJSONStruct struct {
	Payload any             `json:"payload"`
	Raw     json.RawMessage `json:"raw,omitempty"`
}

type edbJSONSlice []any

type edbJSONMapWithPointerMarshaler map[any]any

func (*edbJSONMapWithPointerMarshaler) MarshalJSON() ([]byte, error) {
	return []byte(`{"key":2,"key":1}`), nil
}

func TestTypedEDBIdentityStableCollidingJSONMapNames(t *testing.T) {
	value := map[any]any{"1": "text", 1: "native", int64(1): "wide"}
	if _, err := json.Marshal(value); err != nil {
		t.Skipf("the configured JSON encoder does not support mixed map keys: %v", err)
	}
	raw := json.RawMessage(`{"a":"second","a":"first"}`)
	custom := edbJSONMapWithPointerMarshaler(value)
	var deep any = value
	for range 20 {
		deep = []any{deep}
	}
	const object = `{"1":"native","1":"text","1":"wide"}`
	for _, tc := range []struct {
		name string
		host any
		wire string
	}{
		{"top_level", value, object},
		{"nested_explicit", map[string]any{"entries": []any{value, raw}}, `{"entries":[` + object + `,` + string(raw) + `]}`},
		{"struct", edbJSONStruct{Payload: value}, `{"payload":` + object + `}`},
		{"struct_pointer", &edbJSONStruct{Payload: value, Raw: raw}, `{"payload":` + object + `,"raw":` + string(raw) + `}`},
		{"array", [1]any{value}, `[` + object + `]`},
		{"named_slice", edbJSONSlice{value}, `[` + object + `]`},
		{"typed_map", map[string]edbJSONStruct{"holder": {Payload: value}}, `{"holder":{"payload":` + object + `}}`},
		{"map_below_map", map[any]any{2: value}, `{"2":` + object + `}`},
		{"invalid_UTF8_tie", map[string]any{"\xff": "b", "\xfe": "a"}, `{"�":"a","�":"b"}`},
		{"map_value_with_pointer_marshaler", custom, object},
		{"map_pointer_with_custom_marshaler", &custom, `{"key":2,"key":1}`},
		{"deep", deep, strings.Repeat("[", 20) + object + strings.Repeat("]", 20)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fact := Fact{Predicate: "typed_edb", Args: []any{tc.host}}
			kernel := newTypedEDBKernel(t)
			query := fmt.Sprintf("typed_edb(%q)", tc.wire)
			for range 16 {
				atom, err := fact.ToAtom()
				if err != nil || !ast.String(tc.wire).Equals(atom.Args[0]) {
					t.Fatalf("public conversion = %v, %v; want %s", atom, err, tc.wire)
				}
				if err := kernel.Assert(fact); err != nil {
					t.Fatal(err)
				}
				assertTypedEDBSourceRoundTrip(t, fact, atom)
			}
			assertTypedEDBQueryCount(t, kernel, "typed_edb(V)", 1)
			assertTypedEDBQueryCount(t, kernel, query, 1)
			if err := kernel.RetractExactFactsBatch([]Fact{fact}); err != nil {
				t.Fatal(err)
			}
			assertTypedEDBQueryCount(t, kernel, "typed_edb(V)", 0)
		})
	}
}

func TestTypedEDBIdentityPreservesEscapedJSONKeys(t *testing.T) {
	value := map[string]any{"\xff": map[int]string{1: "one"}, "\x00field": "NUL"}
	want, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	fact := Fact{Predicate: "typed_edb", Args: []any{value}}
	atom, err := fact.ToAtom()
	if err != nil || !ast.String(string(want)).Equals(atom.Args[0]) {
		t.Fatalf("public conversion = %v, %v; want exact standard JSON %q", atom, err, want)
	}
	assertTypedEDBSourceRoundTrip(t, fact, atom)
	kernel := newTypedEDBKernel(t)
	if err := kernel.Assert(fact); err != nil {
		t.Fatal(err)
	}
	query := fmt.Sprintf("typed_edb(%q)", string(want))
	assertTypedEDBQueryCount(t, kernel, query, 1)
	if err := kernel.RetractExactFactsBatch([]Fact{fact}); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, kernel, "typed_edb(V)", 0)
}

func TestTypedEDBIdentityOrdinaryScalarSourceRoundTrip(t *testing.T) {
	fact := Fact{Predicate: "typed_edb", Args: []any{int64(42)}}
	atom, err := fact.ToAtom()
	if err != nil {
		t.Fatal(err)
	}
	assertTypedEDBSourceRoundTrip(t, fact, atom)
}

func assertTypedEDBSourceRoundTrip(t *testing.T, fact Fact, atom ast.Atom) {
	t.Helper()
	for _, source := range []string{fact.String(), fact.MangleSource()} {
		unit, err := parseUnit(strings.NewReader(source))
		if err != nil || len(unit.Clauses) != 1 || !unit.Clauses[0].Head.Equals(atom) {
			t.Fatalf("textual fact %q did not round-trip to %v: %v", source, atom, err)
		}
	}
}

type edbOpaqueJSONCycle map[string]any

func (edbOpaqueJSONCycle) MarshalJSON() ([]byte, error) {
	return []byte("{}"), nil
}

func TestTypedEDBIdentityKeepsOpaqueNestedJSON(t *testing.T) {
	value := make(edbOpaqueJSONCycle)
	value["self"] = value
	fact := Fact{Predicate: "typed_edb", Args: []any{[]any{value}}}
	literal := Fact{Predicate: "typed_edb", Args: []any{types.MangleString("[{}]")}}
	atom, err := fact.ToAtom()
	if err != nil || !ast.String("[{}]").Equals(atom.Args[0]) {
		t.Fatalf("public conversion = %v, %v; want opaque marshaler output", atom, err)
	}
	kernel := newTypedEDBKernel(t)
	if err := kernel.AssertBatch([]Fact{fact, literal}); err != nil {
		t.Fatal(err)
	}
	const query = `typed_edb("[{}]")`
	assertTypedEDBQueryCount(t, kernel, query, 1)
	mustFingerprint(t, kernel)
	if err := kernel.RetractExactFact(fact); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, kernel, query, 1)
	if err := kernel.RetractExactFact(literal); err != nil {
		t.Fatal(err)
	}
	assertTypedEDBQueryCount(t, kernel, query, 0)
}
