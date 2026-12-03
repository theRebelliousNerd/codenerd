package snapshot_test

import (
	"math"
	"os"
	"strings"
	"testing"

	"codenerd/internal/persist/factsnap"
	"codenerd/internal/persist/snapshot"
	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

func TestFloatSnapshotPreservesTypeAndExactBits(t *testing.T) {
	input := []types.Fact{
		{Predicate: "snapshot_number", Args: []any{"same", int64(2)}},
		{Predicate: "snapshot_number", Args: []any{"same", float64(2)}},
		{Predicate: "snapshot_number", Args: []any{"negative", float64(-2)}},
		{Predicate: "snapshot_number", Args: []any{"fraction", 0.125}},
		{Predicate: "snapshot_number", Args: []any{"zero", float64(0)}},
		{Predicate: "snapshot_number", Args: []any{"zero", math.Copysign(0, -1)}},
		{Predicate: "snapshot_number", Args: []any{"smallest", math.SmallestNonzeroFloat64}},
	}
	for _, codec := range []factsnap.Codec{factsnap.CodecGzip, factsnap.CodecZstd} {
		t.Run(factsnap.CodecName(codec), func(t *testing.T) {
			root := t.TempDir()
			file, err := snapshot.Export(root, "numbers", input, codec)
			if err != nil {
				t.Fatal(err)
			}
			if checked, err := snapshot.Verify(root, "numbers"); err != nil || checked != file {
				t.Fatalf("Verify = %q, %v; want %q", checked, err, file)
			}
			facts, _, err := snapshot.Import(root, "numbers")
			if err != nil || len(facts) != len(input) {
				t.Fatalf("Import = %v, %v", facts, err)
			}
			atoms := make([]ast.Atom, 0, len(facts))
			store := factstore.NewSimpleInMemoryStore()
			for _, fact := range facts {
				atom, err := fact.ToAtom()
				if err != nil {
					t.Fatal(err)
				}
				atoms = append(atoms, atom)
				store.Add(atom)
			}
			for _, fact := range input {
				want, err := fact.ToAtom()
				if err != nil {
					t.Fatal(err)
				}
				matches := 0
				for _, atom := range atoms {
					if atom.Equals(want) {
						matches++
					}
				}
				if matches != 1 {
					c := want.Args[1].(ast.Constant)
					t.Errorf("%v with Mangle type %d and value bits %#x appears %d times; want one", want, c.Type, c.NumValue, matches)
				}
				if !store.Contains(want) {
					t.Errorf("reassertion into the Mangle store lost %v", want)
				}
			}
		})
	}
}

func TestSnapshotRetainsLargestFiniteFloat(t *testing.T) {
	root := t.TempDir()
	input := types.Fact{Predicate: "snapshot_number", Args: []any{"largest", math.MaxFloat64}}
	if _, err := snapshot.Export(root, "largest", []types.Fact{input}, factsnap.CodecGzip); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.Verify(root, "largest"); err != nil {
		t.Fatal(err)
	}
	facts, _, err := snapshot.Import(root, "largest")
	if err != nil || len(facts) != 1 || facts[0].Args[1] != math.MaxFloat64 {
		t.Fatalf("Import = %v, %v; want the largest finite float", facts, err)
	}
}

func TestSnapshotExportRefusesNonFiniteFloat(t *testing.T) {
	root := t.TempDir()
	for _, value := range []float64{math.NaN(), math.Inf(-1), math.Inf(1)} {
		path, err := snapshot.Export(root, "finite", []types.Fact{{Predicate: "snapshot_number", Args: []any{"bad", value}}}, factsnap.CodecGzip)
		if path != "" || err == nil || !strings.Contains(err.Error(), "nonfinite float") {
			t.Errorf("Export(%v) = %q, %v; want a nonfinite float error", value, path, err)
		}
	}
	files, err := os.ReadDir(snapshot.Dir(root))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".lock") {
			t.Errorf("failed exports published %s", file.Name())
		}
	}
}
