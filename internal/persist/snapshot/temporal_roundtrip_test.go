package snapshot_test

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/persist/factsnap"
	"codenerd/internal/persist/snapshot"
	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/symbols"
)

func TestTemporalSnapshotRoundTripReassertsExactTerms(t *testing.T) {
	input := types.Fact{Predicate: "snapshot_clock", Args: []any{
		time.Date(2026, time.February, 2, 4, 40, 0, 123456789, time.FixedZone("fixture", 2*60*60)),
		3*time.Second + 17*time.Nanosecond,
		time.Unix(-1, 123456789),
		-11 * time.Nanosecond,
		types.MangleAtom("/sample"), types.MangleString("/sample"),
		int64(9007199254740993), 0.25, []string{"/sample", "text"}, true,
	}}
	want, err := input.ToAtom()
	if err != nil {
		t.Fatal(err)
	}
	for _, codec := range []factsnap.Codec{factsnap.CodecGzip, factsnap.CodecZstd} {
		t.Run(factsnap.CodecName(codec), func(t *testing.T) {
			root := t.TempDir()
			file, err := snapshot.Export(root, "clock", []types.Fact{input}, codec)
			if err != nil {
				t.Fatal(err)
			}
			if checked, err := snapshot.Verify(root, "clock"); err != nil || checked != file {
				t.Fatalf("Verify = %q, %v; want %q", checked, err, file)
			}
			facts, path, err := snapshot.Import(root, "clock")
			if err != nil || path != file || len(facts) != 1 {
				t.Fatalf("Import = %v, %q, %v", facts, path, err)
			}
			got, err := facts[0].ToAtom()
			if err != nil {
				t.Fatal(err)
			}
			for i, arg := range want.Args {
				if !arg.Equals(got.Args[i]) {
					t.Errorf("argument %d changed: before %v, after %v (decoded as %T)", i+1, arg, got.Args[i], facts[0].Args[i])
				}
			}

			kernel, err := core.NewRealKernelWithWorkspace(root)
			if err != nil {
				t.Fatal(err)
			}
			kernel.AppendPolicy(fmt.Sprintf(`
				Decl snapshot_clock(T, D, PreEpoch, Negative, Name, Text, N, Fraction, Container, Flag)
					bound [/time, /duration, /time, /duration, /name, /string, /number, /float64, /string, /name].
				Decl snapshot_clock_exact(V) bound [/string].
				snapshot_clock_exact("restored") :- snapshot_clock(T, D, P, N, _, _, _, _, _, _),
					T = %s, D = %s, P = %s, N = %s.
			`, want.Args[0], want.Args[1], want.Args[2], want.Args[3]))
			if err := kernel.Evaluate(); err != nil {
				t.Fatal(err)
			}
			if err := kernel.LoadFacts(facts); err != nil {
				t.Fatal(err)
			}
			if rows, err := kernel.Query(`snapshot_clock_exact("restored")`); err != nil || len(rows) != 1 {
				t.Errorf("reasserted temporal fact has no exact typed witness: %v, %v", rows, err)
			}
		})
	}
}

func TestSnapshotImportRejectsNativeTermsWithoutFactRepresentation(t *testing.T) {
	label, number := ast.String("label"), ast.Number(7)
	field, err := ast.Name("/field")
	if err != nil {
		t.Fatal(err)
	}
	nested := ast.List([]ast.Constant{ast.Time(-1), ast.Duration(17)})
	for _, tc := range []struct {
		name, diagnostic string
		term             ast.BaseTerm
	}{
		{"bytes", "unsupported Mangle byte string", ast.Bytes([]byte{0x61, 0x00, 0xff})},
		{"pair", "unsupported structured Mangle constant", ast.Pair(&label, &number)},
		{"nested list", "unsupported structured Mangle constant", ast.List([]ast.Constant{nested})},
		{"map", "unsupported structured Mangle constant", *ast.Map(map[*ast.Constant]*ast.Constant{&label: &nested})},
		{"struct", "unsupported structured Mangle constant", *ast.Struct(map[*ast.Constant]*ast.Constant{&field: &nested})},
		{"variable", "nonconstant Mangle term", ast.Variable{Symbol: "Unbound"}},
		{"nested variable", "nonconstant Mangle term", ast.ApplyFn{
			Function: symbols.Plus,
			Args:     []ast.BaseTerm{number, ast.Variable{Symbol: "Unbound"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "native"+factsnap.ExtGzip)
			native := factstore.NewSimpleInMemoryStore()
			native.Add(ast.NewAtom("readable_prefix", label))
			native.Add(ast.NewAtom("native_argument", label, tc.term))
			var compressed bytes.Buffer
			writer := gzip.NewWriter(&compressed)
			if err := (factstore.SimpleColumn{Deterministic: true}).WriteTo(native, writer); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, compressed.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(compressed.Bytes())
			sidecar := fmt.Sprintf("%x  %s\n", digest, filepath.Base(file))
			if err := os.WriteFile(file+factsnap.ExtSHA256, []byte(sidecar), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := snapshot.Verify(root, file); err != nil {
				t.Fatalf("native fixture checksum invalid: %v", err)
			}
			facts, path, err := snapshot.Import(root, file)
			if facts != nil || path != file || err == nil || !strings.Contains(err.Error(), tc.diagnostic) ||
				!strings.Contains(err.Error(), "native_argument") || !strings.Contains(err.Error(), "argument 2") {
				t.Errorf("Import = %v, %q, %v; want no facts and an indexed representation error", facts, path, err)
			}
		})
	}
}
