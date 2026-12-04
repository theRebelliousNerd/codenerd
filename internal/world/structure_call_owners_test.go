package world

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/world/codemodel"
)

func TestStructureCallOwnerSweepMatchesLinear(t *testing.T) {
	f := &structFile{pkg: "fixture"}
	addSymbol := func(start, end int, kind string) {
		key := fmt.Sprintf("decl-%d", len(f.symbols))
		f.symbols = append(f.symbols, StructSymbol{
			ID: "fixture." + key, Key: key, Kind: kind, startByte: start, endByte: end,
		})
	}
	addSymbol(100, 120, "method")
	addSymbol(95, 115, "overlap")
	addSymbol(100, 120, "duplicate")
	addSymbol(100, 101, string(codemodel.KindSyntaxError))
	addSymbol(101, 100, "recovered")
	addSymbol(90, 140, "class")
	addSymbol(500, 500, "empty")
	addSymbol(1_000, math.MaxInt, "wide")
	addSymbol(0, math.MaxInt, "sentinel-sized")

	queries := []callOwnerQuery{
		{start: 100, end: 101}, // Equal spans and the syntax-error exclusion.
		{start: 115, end: 120}, // One overlap no longer contains the call.
		{start: 95, end: 130},  // Outer declaration only.
		{start: 102, end: 99},  // Reversed recovered range.
		{start: 500, end: 500}, // Empty declaration and call.
		{start: 999, end: math.MaxInt},
		{start: 1_000, end: math.MaxInt},
		{start: -1, end: 0},
	}
	random := rand.New(rand.NewPCG(9, 13))
	for range 500 {
		start, end := random.IntN(2_000)-12_000, random.IntN(2_000)-12_000
		addSymbol(start, end, "random")
	}
	for range 2_000 {
		start, end := random.IntN(3_000)-12_500, random.IntN(3_000)-12_500
		queries = append(queries, callOwnerQuery{start: start, end: end})
	}
	for i := range queries {
		queries[i].call = i
	}
	want := make([]StructCall, len(queries))
	for i, q := range queries {
		want[i].Caller, want[i].callerKey = f.callOwner(q.start, q.end)
		f.calls = append(f.calls, StructCall{Line: i + 1})
	}
	f.assignCallOwners(queries)
	for i, call := range f.calls {
		if call.Caller != want[i].Caller || call.callerKey != want[i].callerKey || call.Line != i+1 {
			t.Fatalf("call %d: got %q/%q at %d, want %q/%q at %d",
				i, call.Caller, call.callerKey, call.Line, want[i].Caller, want[i].callerKey, i+1)
		}
	}
}

func BenchmarkStructureCallOwnerLookup(b *testing.B) {
	const declarations = 2400
	f := &structFile{pkg: "fixture", symbols: make([]StructSymbol, declarations+1)}
	f.symbols[0] = StructSymbol{ID: "fixture.Class", startByte: 0, endByte: declarations * 128}
	queries := make([]callOwnerQuery, 0, declarations*4)
	for i := range declarations {
		start := i * 128
		key := fmt.Sprintf("Decl%d", i)
		f.symbols[i+1] = StructSymbol{ID: "fixture." + key, Key: key, startByte: start, endByte: start + 127}
		for j := range 4 {
			queries = append(queries, callOwnerQuery{start: start + j*8, end: start + 32, call: len(queries)})
		}
	}
	f.calls = make([]StructCall, len(queries))
	b.Run("Linear", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			for _, q := range queries {
				f.calls[q.call].Caller, f.calls[q.call].callerKey = f.callOwner(q.start, q.end)
			}
		}
	})
	b.Run("Sweep", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			// Production owns an unsorted private query slice for the file.
			f.assignCallOwners(slices.Clone(queries))
		}
	})
}

func TestStructureCallOwnerParsersUseInnermostDeclaration(t *testing.T) {
	for _, tc := range []struct {
		path, prologue, declaration string
	}{
		{path: "api.go", prologue: "package api\n", declaration: "func route%d() { func() { target() }() }\n"},
		{path: "api.js", prologue: "class API {\n", declaration: "  route%d() { target() }\n"},
		{path: "api.ts", prologue: "class API {\n", declaration: "  route%d(): void { target() }\n"},
		{path: "api.py", prologue: "class API:\n", declaration: "    def route%d(self):\n        target()\n"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			const count = callOwnerSweepSymbols * 2
			var source strings.Builder
			source.WriteString(tc.prologue)
			for i := range count {
				fmt.Fprintf(&source, tc.declaration, i)
			}
			if tc.path == "api.js" || tc.path == "api.ts" {
				source.WriteString("}\n")
			}
			f := parseStructSource([]byte(source.String()), t.TempDir()+"/"+tc.path, tc.path, "fixture", nil)
			if !f.parsed || len(f.symbols) < count || len(f.calls) != count {
				t.Fatalf("parsed=%t, symbols=%d, calls=%d, errors=%v", f.parsed, len(f.symbols), len(f.calls), f.errors)
			}
			for i, c := range f.calls {
				suffix := fmt.Sprintf(".route%d", i)
				if c.File != tc.path || c.Name != "target" || !strings.HasSuffix(c.Caller, suffix) || !strings.HasSuffix("."+c.callerKey, suffix) {
					t.Fatalf("call %d: wrong source owner %+v", i, c)
				}
			}
		})
	}
}
