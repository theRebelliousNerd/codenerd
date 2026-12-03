package factsnap

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"codenerd/internal/types"
	"github.com/klauspost/compress/zstd"
)

func TestReadColumnLongGeneratedValue(t *testing.T) {
	for _, codec := range []Codec{CodecGzip, CodecZstd} {
		t.Run(CodecName(codec), func(t *testing.T) {
			want := strings.Repeat("Project documentation with λ and an escaped newline.\n", 2048)
			file, err := WritePath(filepath.Join(t.TempDir(), "world"), []types.Fact{{Predicate: "snapshot_document", Args: []any{want}}, {Predicate: "snapshot_ready"}}, Options{Codec: codec})
			if err != nil {
				t.Fatal(err)
			}
			got, err := Read(file)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 || got[0].Predicate != "snapshot_ready" || got[1].Predicate != "snapshot_document" || !reflect.DeepEqual(got[1].Args, []any{want}) {
				t.Fatalf("wrong snapshot facts (%d rows)", len(got))
			}
		})
	}
}

func writeColumnReadFixture(t *testing.T, codec Codec, source string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "world"+map[Codec]string{CodecGzip: ExtGzip, CodecZstd: ExtZstd}[codec])
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var writer io.WriteCloser
	if codec == CodecGzip {
		writer = gzip.NewWriter(f)
	} else {
		writer, err = zstd.NewWriter(f)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = io.WriteString(writer, source); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadColumnFixtureOrderAndErrors(t *testing.T) {
	for _, codec := range []Codec{CodecGzip, CodecZstd} {
		t.Run(CodecName(codec), func(t *testing.T) {
			file := writeColumnReadFixture(t, codec, "4\nz_row 2 3\np_false 0 0\np_true 0 2\na_row 1 1\n/a%2Fb\n/a%2Fb\n/a%2Fb\n1\n1\n1.0\n\"/a/b\"\n")
			got, err := Read(file)
			if err != nil {
				t.Fatal(err)
			}
			want := []types.Fact{
				{Predicate: "z_row", Args: []any{types.MangleAtom("/a/b"), int64(1)}},
				{Predicate: "z_row", Args: []any{types.MangleAtom("/a/b"), int64(1)}},
				{Predicate: "z_row", Args: []any{types.MangleAtom("/a/b"), float64(1)}},
				{Predicate: "p_true", Args: []any{}},
				{Predicate: "a_row", Args: []any{types.MangleString("/a/b")}},
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %#v, want %#v", got, want)
			}
			// Older sidecar-free exports can use CRLFs or omit the final newline.
			timestamp := writeColumnReadFixture(t, codec, "1\r\nz_row 1 2\r\nfn:time:parse_rfc3339(\"1677-09-21T00:12:43.145224192Z\")\r\nfn:time:parse_rfc3339(\"2262-04-11T23:47:16.854775807Z\")")
			got, err = Read(timestamp)
			if err != nil {
				t.Fatal(err)
			}
			want = []types.Fact{
				{Predicate: "z_row", Args: []any{time.Unix(0, -1<<63).UTC()}},
				{Predicate: "z_row", Args: []any{time.Unix(0, 1<<63-1).UTC()}},
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %#v, want native timestamp boundaries %#v", got, want)
			}
			for _, tc := range []struct{ name, source, message string }{
				{"invalid term", "1\nz_row 1 1\n[\n", "z_row"},
				{"partial term", "1\nz_row 1 1\n1 2\n", "z_row"},
				{"unsupported constant", "1\nz_row 1 1\nb\"data\"\n", "unsupported"},
				{"invalid predicate", "1\n/C 0 1\n", "predicate"},
				{"negative count", "1\nz_row 1 -1\n", "count"},
				{"duplicate header", "2\nz_row 1 1\nz_row 1 1\n1\n2\n", "duplicate"},
				{"short column", "1\nz_row 1 2\n1\n", "z_row"},
				{"trailing body", "1\nz_row 0 1\n1\n", "trailing"},
				{"time before range", "1\nz_row 1 1\nfn:time:parse_rfc3339(\"1500-01-01T00:00:00Z\")\n", "range"},
				{"time after range", "1\nz_row 1 1\nfn:time:parse_rfc3339(\"2500-01-01T00:00:00Z\")\n", "range"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					file := writeColumnReadFixture(t, codec, tc.source)
					got, err := Read(file)
					if err == nil || !strings.Contains(err.Error(), tc.message) || got != nil {
						t.Fatalf("got %#v, %v; want %q error", got, err, tc.message)
					}
				})
			}
			t.Run("truncated compressed footer", func(t *testing.T) {
				file := writeColumnReadFixture(t, codec, "1\nz_row 0 1\n")
				st, err := os.Stat(file)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.Truncate(file, st.Size()-1); err != nil {
					t.Fatal(err)
				}
				if got, err := Read(file); err == nil || got != nil {
					t.Fatalf("got %#v, %v; want no rows and compression error", got, err)
				}
			})
		})
	}
}

func BenchmarkReadColumnSnapshot(b *testing.B) {
	for _, codec := range []Codec{CodecGzip, CodecZstd} {
		for _, predicates := range []int{4, 32, 128} {
			b.Run(fmt.Sprintf("%s/pred%d", CodecName(codec), predicates), func(b *testing.B) {
				var rows []types.Fact
				for i := 0; i < predicates; i++ {
					for j := 0; j < 24; j++ {
						rows = append(rows, types.Fact{Predicate: fmt.Sprintf("world_relation_%d", i), Args: []any{fmt.Sprintf("module/%d/file_%d.go", i, j), int64(j), "Project notes for this entry."}})
					}
				}
				file, err := WritePath(filepath.Join(b.TempDir(), "world"), rows, Options{Codec: codec})
				if err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				for b.Loop() {
					got, err := Read(file)
					if err != nil || len(got) != len(rows) {
						b.Fatalf("decoded %d/%d: %v", len(got), len(rows), err)
					}
				}
			})
		}
	}
}
