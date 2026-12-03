package world

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/core"
)

func BenchmarkSnapshotLanguage(b *testing.B) {
	root := b.TempDir()
	extensions := []string{".go", ".py", ".js", ".ts", ".md", ".rs", ".json", ".txt", ".unrecognized", ".mg"}
	files := make(map[string]os.FileInfo, 10000)
	for i := 0; i < 10000; i++ {
		path := filepath.Join(root, fmt.Sprintf("dir%02d/file%05d%s", i%24, i, extensions[i%len(extensions)]))
		files[path] = nil
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if got := snapshotLanguage(files); got != "go" {
			b.Fatalf("project language = %q, want go", got)
		}
	}
}

func TestSnapshotLanguageMatchesTopology(t *testing.T) {
	for _, fixture := range []struct {
		name  string
		paths []string
		want  string
	}{
		{"mixed", []string{"file.py", "second.py", "cmd/run.go", "web/index.js", "readme.txt", "data.unknown", "Dockerfile"}, "python"},
		{"tie", []string{"file.py", "cmd/run.go", "readme.txt", "data.unknown"}, "go"},
		{"ignored", []string{"readme.txt", "data.unknown"}, ""},
		{"special", []string{"pkg/go.mod", "readme.txt", "data.unknown"}, "go_mod"},
		{"empty", nil, ""},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			files := make(map[string]os.FileInfo)
			var topology []core.Fact
			for i, path := range fixture.paths {
				files[path] = nil
				lang := "/" + detectLanguage(filepath.Ext(path), path)
				var stored any = lang
				if i%2 == 0 {
					stored = core.MangleAtom(lang)
				}
				topology = append(topology, core.Fact{
					Predicate: "file_topology",
					Args:      []any{path, "hash", stored},
				})
			}
			if full, delta := detectProjectLanguage(topology), snapshotLanguage(files); full != fixture.want || delta != fixture.want {
				t.Fatalf("full = %q, delta = %q, want %q", full, delta, fixture.want)
			}
		})
	}
}
