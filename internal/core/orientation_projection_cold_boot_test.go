package core

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
)

func TestOrientationProjectionColdBootPreservesNativeScalarRows(t *testing.T) {
	workspace := t.TempDir()
	path := writeProjection(t, workspace, "Decl sample_time(When, Span) bound [/time, /duration].\n"+
		"sample_time(fn:time:from_unix_nanos(1), fn:duration:from_nanos(7)).\n")
	want := []Fact{{Predicate: "sample_time", Args: []any{time.Unix(0, 1).UTC(), 7 * time.Nanosecond}}}
	for pass := 0; pass < 2; pass++ {
		orientationProjectionCacheMu.Lock()
		delete(orientationProjectionCache, path)
		orientationProjectionCacheMu.Unlock()
		_, observed, err := loadOrientationProjection(path)
		if err != nil || !reflect.DeepEqual(observed, want) {
			t.Fatalf("pass %d: projected rows = %#v, want %#v, err = %v", pass, observed, want, err)
		}
		if _, err := os.Stat(projectionCachePath(path)); err != nil {
			t.Fatalf("pass %d: durable cache: %v", pass, err)
		}
	}
	orientationProjectionCacheMu.Lock()
	delete(orientationProjectionCache, path)
	orientationProjectionCacheMu.Unlock()
	kernel, err := NewRealKernelWithWorkspace(workspace)
	if err != nil {
		t.Fatal(err)
	}
	inspected := false
	_, err = kernel.queryContext(context.Background(), "sample_time", func(_ []Fact, atoms []ast.Atom) error {
		inspected = true
		if len(atoms) != 1 || len(atoms[0].Args) != 2 ||
			!ast.Time(1).Equals(atoms[0].Args[0]) || !ast.Duration(7).Equals(atoms[0].Args[1]) {
			t.Fatalf("booted store atoms = %v, want one exact native row", atoms)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !inspected {
		t.Fatal("query did not inspect the booted store")
	}
}
