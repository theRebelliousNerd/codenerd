package session

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/observation"
	"codenerd/internal/types"
)

func TestObservedReturnUsesMeasuredFileChanges(t *testing.T) {
	k := realKernel(t)
	e, cfg, dir := effectFixture(t, k, &scriptedGate{}, nil)
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "same.txt"), []byte("same"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := &ExecutionResult{}
	ctx := context.Background()
	for _, call := range []types.ToolCall{
		writeCall("keep", "same.txt", "same"),
		writeCall("change", "saved.txt", "new"),
		writeCall("repeat", "saved.txt", "new"),
		writeCall("directory", "folder", "file contents"),
	} {
		e.executeToolBatch(ctx, []types.ToolCall{call}, cfg, result)
	}
	e.recordEffectClosure(result.turnAtom(), result)
	if !slices.Contains(result.WrittenPaths, "folder") || !slices.Contains(result.WrittenPaths, "same.txt") {
		t.Fatalf("operational write set lost targets: %v", result.WrittenPaths)
	}
	ret := observedReturn("writer", "update a file", result)
	if !slices.Equal(ret.Changed, []string{"saved.txt"}) {
		t.Errorf("changed artifacts = %v, want the one path with an observed content change", ret.Changed)
	}
	var uncertain *observation.EffectReceipt
	for i := range ret.Effects {
		for _, effect := range ret.Effects[i].Effects {
			if effect.Path == "folder" && effect.State == "unknown" {
				uncertain = &ret.Effects[i]
			}
		}
	}
	if uncertain == nil || uncertain.Closure == nil || uncertain.Closure.Recovery != "/reconcile" {
		t.Fatalf("actual unreadable identities must retain the kernel's reconciliation: %+v", ret.Effects)
	}
	for _, text := range []string{observation.ProjectReturn(ret, observation.ReturnLimits{}).Text(""), ret.PartialState()} {
		if !strings.Contains(text, "folder") || !strings.Contains(text, "unknown") || strings.Contains(text, "changed folder") {
			t.Errorf("parent failed to distinguish the unknown file effect:\n%s", text)
		}
	}
}

func TestObservedReturnPreservesWrittenPathsWithoutReceiptEvidence(t *testing.T) {
	result := &ExecutionResult{
		WrittenPaths: []string{"earlier.txt", "unmeasured.txt", "unrelated.txt"},
		ToolReceipts: []ToolEffectReceipt{
			{Effects: []ResourceEffect{{Path: "earlier.txt", State: EffectChanged}}},
			{Effects: []ResourceEffect{{Path: "earlier.txt", State: EffectUnknown}, {Path: "unmeasured.txt", State: EffectUnchanged}}},
		},
	}
	ret := observedReturn("writer", "refresh files", result)
	if !slices.Equal(ret.Changed, []string{"earlier.txt", "unrelated.txt"}) {
		t.Fatalf("changed = %v, want earlier positive evidence and the independent write path", ret.Changed)
	}
}
