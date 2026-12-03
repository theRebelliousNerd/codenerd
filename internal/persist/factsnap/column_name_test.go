package factsnap

import (
	"path/filepath"
	"testing"

	"codenerd/internal/types"
)

func TestSnapshotLiteralPercentNamesSurviveBothCodecs(t *testing.T) {
	names := []types.MangleAtom{"/chapter%41", "/chapterA", "/part%2Ftwo", "/part/two", "/rate%25", "/exact%"}
	for _, codec := range []Codec{CodecGzip, CodecZstd} {
		t.Run(CodecName(codec), func(t *testing.T) {
			for _, name := range names {
				t.Run(string(name[1:]), func(t *testing.T) {
					fact := types.Fact{Predicate: "written_name", Args: []any{name}}
					path, err := WritePath(filepath.Join(t.TempDir(), "named"), []types.Fact{fact}, Options{Codec: codec})
					if err != nil {
						t.Fatal(err)
					}
					got, err := Read(path)
					if err != nil || len(got) != 1 || len(got[0].Args) != 1 || got[0].Args[0] != name {
						t.Fatalf("snapshot of %q read %v, error %v", name, got, err)
					}
				})
			}
		})
	}
}
