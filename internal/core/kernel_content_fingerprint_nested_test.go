package core

import (
	"encoding/json"
	"fmt"
	"testing"
)

func nestedFingerprintValue(depth int, leaf any) any {
	for n := 0; n < depth; n++ {
		leaf = map[string]any{"config": []any{leaf}, "active": true}
	}
	return leaf
}

func TestContentFingerprint_NestedJSONContainers(t *testing.T) {
	a, b := typedFingerprintKernel(t), typedFingerprintKernel(t)
	initial := mustFingerprint(t, a)
	payload := func(number any, opaque string) Fact {
		return Fact{Predicate: "fp_value", Args: []any{nestedFingerprintValue(12, map[string]any{
			"number": number, "override": json.RawMessage(opaque),
		})}}
	}
	original := payload(int64(1), `{"key":1,"key":2}`)
	if err := a.Assert(original); err != nil {
		t.Fatal(err)
	}
	want := mustFingerprint(t, a)
	for _, tc := range []struct {
		name  string
		fact  Fact
		equal bool
	}{
		{"same content by bulk load", payload(int64(1), `{"key":1,"key":2}`), true},
		{"same JSON different Go type", payload(float64(1), `{"key":1,"key":2}`), false},
		{"opaque JSON order changes wire", payload(int64(1), `{"key":2,"key":1}`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := b.LoadFacts([]Fact{tc.fact}); err != nil {
				t.Fatal(err)
			}
			if (mustFingerprint(t, b) == want) != tc.equal {
				t.Fatalf("fingerprint equality, want %v", tc.equal)
			}
			if err := b.RetractExactFact(tc.fact); err != nil {
				t.Fatal(err)
			}
			if got := mustFingerprint(t, b); got != initial {
				t.Fatalf("retraction left fingerprint %s, want %s", got, initial)
			}
		})
	}
}

func BenchmarkEDBNestedFingerprint(b *testing.B) {
	for _, depth := range []int{1, 6, 24} {
		b.Run(fmt.Sprintf("depth%d", depth), func(b *testing.B) {
			f := Fact{Predicate: "fp_value", Args: []any{nestedFingerprintValue(depth, "endpoint")}}
			b.Run("Digest", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					_ = edbDigest(f)
				}
			})
			for _, batch := range []bool{false, true} {
				name := "Assert"
				if batch {
					name = "LoadFacts"
				}
				b.Run(name+"AndFingerprint", func(b *testing.B) {
					k := newRealKernelBase()
					k.AppendPolicy(typedFingerprintPolicy)
					if err := k.Evaluate(); err != nil {
						b.Fatal(err)
					}
					b.ReportAllocs()
					for b.Loop() {
						var err error
						if batch {
							err = k.LoadFacts([]Fact{f})
						} else {
							err = k.Assert(f)
						}
						if err != nil {
							b.Fatal(err)
						}
						if _, err = k.ContentFingerprint(); err != nil {
							b.Fatal(err)
						}
						if err = k.RetractExactFact(f); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		})
	}
}
