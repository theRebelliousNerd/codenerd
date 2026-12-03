package system

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"codenerd/internal/knowledge"
	"codenerd/internal/types"
)

func TestKnowledgeRefreshDoesNotAdvertiseWrongGo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX launcher")
	}
	ws := t.TempDir()
	writeAgentsJSON(t, ws, []map[string]any{{
		"name": "WidgetExpert", "type": "persistent", "status": "ready",
		"domains": []string{"go"}, "topics": []string{"fmt"},
	}})
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nprintf 'Go: Unknown option: %s\\n' \"$1\" >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	kernel, err := NewDomainCortex(ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := kernel.Assert(types.Fact{Predicate: "knowledge_source_available", Args: []any{"godoc"}}); err != nil {
		t.Fatal(err)
	}
	refresher := knowledgeRefresher{
		workspace: ws, kernel: kernel,
		acquirer: knowledge.NewAcquirer(knowledge.Config{Workspace: ws, Kernel: kernel}),
	}
	report, err := refresher.run(t.Context())
	if err != nil || report.Added != 0 {
		t.Fatalf("refresh returned %+v, %v", report, err)
	}
	rows, err := kernel.Query("knowledge_source_available")
	if err != nil || factWith(rows, "godoc") {
		t.Fatalf("knowledge sources = %v, %v; wrong Go must be unavailable", rows, err)
	}
}
