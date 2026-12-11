package campaign

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/session"
)

func TestMissionBriefDoesNotAdvertisePinnedTestAsWritable(t *testing.T) {
	workspace := t.TempDir()
	dir := filepath.Join(workspace, "pkg")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"code.go", "existing_test.go"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("package pkg\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pinned := filepath.Join(dir, "existing_test.go")
	receipt := &MissionReceipt{
		MissionID:          "brief-scope",
		Scope:              []string{"pkg"},
		VerificationInputs: map[string]string{pinned: "baseline"},
	}
	var brief string
	o := &Orchestrator{
		workspace: workspace,
		kernel:    newAssertTestKernel(t),
		campaign:  &Campaign{Mission: receipt},
		taskExecutor: &MockTaskExecutor{ExecuteFunc: func(_ context.Context, req session.TaskRequest) (string, error) {
			brief = req.Task
			return "changed", os.WriteFile(filepath.Join(dir, "code.go"), []byte("package pkg\nconst Updated = true\n"), 0o644)
		}},
	}
	task := &Task{
		ID: "recurse-fix", Type: TaskTypeFileModify, Description: "Harden the package.",
		Artifacts: []TaskArtifact{{Path: "pkg"}}, WriteSet: []string{"pkg"},
	}
	if _, err := o.executeFileTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(brief, "pkg/code.go") {
		t.Fatalf("lost workspace target: %s", brief)
	}
	for _, want := range []string{"pkg/existing_test.go [pinned verification input; read-only]", "new sibling test file", "subject to write admission"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("missing %q in mission brief: %s", want, brief)
		}
	}
	if strings.Contains(brief, "FILES THIS TASK MAY MODIFY") {
		t.Fatalf("inventory was presented as write authority: %s", brief)
	}
	receipt.VerificationInputs = nil
	unknown := o.writeSetBriefing(task)
	if !strings.Contains(unknown, "manifest unavailable") || strings.Contains(unknown, "new sibling") {
		t.Fatalf("missing manifest resulted in misleading briefing: %s", unknown)
	}
}
