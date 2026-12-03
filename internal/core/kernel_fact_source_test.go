package core

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
)

func TestFactSourceQueryPatternsKeepBindingMarkers(t *testing.T) {
	pattern, err := ParseFactString(`sample_row(Value, "?literal")`)
	if err != nil {
		t.Fatal(err)
	}
	want := []any{"?Value", types.MangleString("?literal")}
	if !reflect.DeepEqual(pattern.Args, want) {
		t.Fatalf("pattern args %#v, want %#v", pattern.Args, want)
	}
}

func TestFactSourceBulkKeepsNativeScalarTerms(t *testing.T) {
	content := `sample_row(fn:plus(2, 3), fn:time:from_unix_nanos(1), fn:duration:from_nanos(7), /native/name, "/native/name").
derived_row(Value) :- input_row(Value).
sample_row(0, 0, 0, "/x.go", /x.go).`
	rows, err := ParseFactsFromString(content)
	if err != nil || len(rows) != 2 {
		t.Fatalf("bulk rows = %#v, err = %v", rows, err)
	}
	pathName, err := ast.Name("/x.go")
	if err != nil {
		t.Fatal(err)
	}
	want := [][]ast.Constant{
		{ast.Number(5), ast.Time(1), ast.Duration(7), types.MangleConstantFromString("/native/name"), ast.String("/native/name")},
		{ast.Number(0), ast.Number(0), ast.Number(0), ast.String("/x.go"), pathName},
	}
	for i, row := range rows {
		atom, err := row.ToAtom()
		if err != nil {
			t.Fatal(err)
		}
		for j, expected := range want[i] {
			if !expected.Equals(atom.Args[j]) {
				t.Errorf("row %d argument %d = %v, want %v (%v)", i, j, atom.Args[j], expected, expected.Type)
			}
		}
	}
}

func TestKernelGroundFactSourceKeepsQuotedNameIdentity(t *testing.T) {
	kernel := setupMockKernel(t)
	kernel.AppendSchema("Decl sample_text(Value) bound [/string].")
	if err := kernel.AssertString(`sample_text("/example")`); err != nil {
		t.Fatal(err)
	}
	rows, err := kernel.Query(`sample_text("/example")`)
	if err != nil || len(rows) != 1 {
		t.Fatalf("quoted name-shaped string matched %v, err %v", rows, err)
	}
	if err := kernel.AssertString(`sample_text(/example)`); err == nil {
		t.Fatal("AssertString relabeled a Mangle name as a string")
	}
	if err := kernel.AssertString(`sample_text(Value)`); err == nil {
		t.Fatal("AssertString accepted an unbound argument")
	}
	path := filepath.Join(t.TempDir(), "facts.mg")
	if err := os.WriteFile(path, []byte("sample_text(\"valid\").\nsample_text(Value).\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := kernel.LoadFactsFromFile(path); err == nil {
		t.Fatal("LoadFactsFromFile accepted a non-ground source unit")
	}
	rows, err = kernel.Query("sample_text")
	if err != nil || len(rows) != 1 {
		t.Fatalf("failed source writes changed the held rows: %v, %v", rows, err)
	}
}

func TestOrientationProjectionRequiresGroundRows(t *testing.T) {
	text := "Decl sample_head(Head) bound [/string].\nsample_head(Head).\n"
	projection, err := parseProjectionText("fixture.mg", []byte(text))
	if err == nil || projection.facts != nil || !strings.Contains(err.Error(), "fixture.mg") {
		t.Fatalf("invalid projection yielded %v, %v", projection.facts, err)
	}
}

func TestOrientationProjectionPreservesNativeScalarRows(t *testing.T) {
	text := []byte("Decl sample_time(When, Span) bound [/time, /duration].\n" +
		"sample_time(fn:time:from_unix_nanos(1), fn:duration:from_nanos(7)).\n")
	projection, err := parseProjectionText("fixture.mg", text)
	want := []Fact{{Predicate: "sample_time", Args: []any{time.Unix(0, 1).UTC(), 7 * time.Nanosecond}}}
	if err != nil || !reflect.DeepEqual(projection.facts, want) {
		t.Fatalf("native projection rows = %#v, want %#v, err = %v", projection.facts, want, err)
	}
}

func TestFactSourceSingleRejectsNonFactClauses(t *testing.T) {
	for _, source := range []string{
		`derived_row(Value) :- input_row(Value)`,
		`sample_row(1). sample_row(2)`,
		`Decl sample_row(Value). sample_row(1)`,
	} {
		if _, err := ParseFactString(source); err == nil {
			t.Errorf("query parser accepted %q", source)
		}
		if _, err := ParseGroundFactString(source); err == nil {
			t.Errorf("ground parser accepted %q", source)
		}
	}
}

func TestFactSourceChecksTimeRangeBeforeGroundEvaluation(t *testing.T) {
	valid := `sample_time(fn:time:parse_rfc3339("1970-01-01T00:00:00.000000001Z"))`
	row, err := ParseGroundFactString(valid)
	if err != nil || !reflect.DeepEqual(row.Args, []any{time.Unix(0, 1).UTC()}) {
		t.Fatalf("time fact = %#v, err = %v", row, err)
	}
	for _, source := range []string{
		`sample_time(fn:time:parse_rfc3339("2500-01-01T00:00:00Z"))`,
		`sample_time(fn:time:now())`,
		`sample_time(["cannot", "be stored as a Mangle list"])`,
	} {
		if _, err := ParseGroundFactString(source); err == nil {
			t.Errorf("ground parser accepted %q", source)
		}
	}
}
