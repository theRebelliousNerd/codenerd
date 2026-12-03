package core

import (
	"context"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
)

func TestKernelTemporalSourceRejectsWrapBeforeWrite(t *testing.T) {
	kernel := setupMockKernel(t)
	kernel.AppendSchema("Decl clock_sample(When,Span) bound [/time, /duration].")
	if err := kernel.AssertString(`clock_sample(fn:time:add(fn:time:from_unix_nanos(2),fn:duration:from_nanos(3)),fn:duration:mult(fn:duration:parse("2ns"),3))`); err != nil {
		t.Fatal(err)
	}
	if err := kernel.AssertString(`clock_sample(fn:time:add(fn:time:from_unix_nanos(9223372036854775807),fn:duration:from_nanos(1)),fn:duration:from_nanos(6))`); err == nil {
		t.Error("accepted a timestamp beyond signed nanoseconds")
	}
	inspected := false
	_, err := kernel.queryContext(context.Background(), "clock_sample", func(_ []Fact, atoms []ast.Atom) error {
		inspected = true
		if len(atoms) != 1 || len(atoms[0].Args) != 2 || !ast.Time(5).Equals(atoms[0].Args[0]) || !ast.Duration(6).Equals(atoms[0].Args[1]) {
			t.Fatalf("stored atoms = %v, want clock_sample at 5ns with span 6ns", atoms)
		}
		return nil
	})
	if err != nil || !inspected {
		t.Fatalf("could not inspect records: %v", err)
	}
}
