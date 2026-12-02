package campaign

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"codenerd/internal/observation"
	"codenerd/internal/session"
)

func TestWithTaskExecutionSnapshot_RollsBackOnError(t *testing.T) {
	orch := newSnapshotTestOrchestrator()

	beforeCampaign, err := cloneCampaignForTest(orch.campaign)
	if err != nil {
		t.Fatalf("cloneCampaignForTest() error = %v", err)
	}
	beforeResults := cloneStringMapForTest(orch.taskResults)
	beforeOrder := append([]string(nil), orch.taskResultOrder...)

	expectedErr := errors.New("forced mutation failure")
	_, err = orch.withTaskMutationSnapshot(&Task{ID: "/task_txn", Type: TaskTypeAssaultDiscover}, func() (any, error) {
		orch.campaign.Phases[0].Tasks = append(orch.campaign.Phases[0].Tasks, Task{
			ID:          "/task_added",
			PhaseID:     "/phase_0",
			Description: "Mutated task",
			Status:      TaskPending,
			Type:        TaskTypeFileModify,
			Priority:    PriorityNormal,
			Order:       1,
		})
		orch.campaign.TotalTasks++
		orch.campaign.UpdatedAt = orch.campaign.UpdatedAt.Add(5 * time.Minute)
		orch.taskResults["/task_added"] = "mutated result"
		orch.taskResultOrder = append(orch.taskResultOrder, "/task_added")
		return nil, expectedErr
	})

	if !errors.Is(err, expectedErr) {
		t.Fatalf("expected %v, got %v", expectedErr, err)
	}
	if !reflect.DeepEqual(orch.campaign, beforeCampaign) {
		t.Fatalf("campaign state not rolled back\nwant: %#v\ngot: %#v", beforeCampaign, orch.campaign)
	}
	if !reflect.DeepEqual(orch.taskResults, beforeResults) {
		t.Fatalf("taskResults not rolled back\nwant: %#v\ngot: %#v", beforeResults, orch.taskResults)
	}
	if !reflect.DeepEqual(orch.taskResultOrder, beforeOrder) {
		t.Fatalf("taskResultOrder not rolled back\nwant: %#v\ngot: %#v", beforeOrder, orch.taskResultOrder)
	}
}

func TestWithTaskExecutionSnapshot_PersistsOnSuccess(t *testing.T) {
	orch := newSnapshotTestOrchestrator()

	res, err := orch.withTaskMutationSnapshot(&Task{ID: "/task_txn", Type: TaskTypeAssaultDiscover}, func() (any, error) {
		orch.campaign.Phases[0].Tasks = append(orch.campaign.Phases[0].Tasks, Task{
			ID:          "/task_added",
			PhaseID:     "/phase_0",
			Description: "Mutated task",
			Status:      TaskPending,
			Type:        TaskTypeFileModify,
			Priority:    PriorityNormal,
			Order:       1,
		})
		orch.campaign.TotalTasks++
		orch.taskResults["/task_added"] = "mutated result"
		orch.taskResultOrder = append(orch.taskResultOrder, "/task_added")
		return "ok", nil
	})

	if err != nil {
		t.Fatalf("withTaskMutationSnapshot() error = %v", err)
	}
	if res != "ok" {
		t.Fatalf("expected result 'ok', got %v", res)
	}
	if len(orch.campaign.Phases[0].Tasks) != 2 {
		t.Fatalf("expected 2 tasks after successful mutation, got %d", len(orch.campaign.Phases[0].Tasks))
	}
	if _, ok := orch.taskResults["/task_added"]; !ok {
		t.Fatalf("expected /task_added in taskResults after successful mutation")
	}
}

func TestWithTaskExecutionSnapshot_ScopedToMutatingTypes(t *testing.T) {
	orch := newSnapshotTestOrchestrator()

	_, err := orch.withTaskMutationSnapshot(&Task{ID: "/task_non_mutating", Type: TaskTypeResearch}, func() (any, error) {
		orch.campaign.Phases[0].Tasks = append(orch.campaign.Phases[0].Tasks, Task{
			ID:          "/task_added",
			PhaseID:     "/phase_0",
			Description: "Should stay mutated (no snapshot for this type)",
			Status:      TaskPending,
			Type:        TaskTypeFileModify,
			Priority:    PriorityNormal,
			Order:       1,
		})
		return nil, errors.New("regular execution failure")
	})
	if err == nil {
		t.Fatalf("expected error for non-mutating task execution")
	}

	// Snapshot wrapper is intentionally scoped, so non-mutating task types do not rollback.
	if len(orch.campaign.Phases[0].Tasks) != 2 {
		t.Fatalf("expected mutation to persist for non-mutating task type, got %d tasks", len(orch.campaign.Phases[0].Tasks))
	}
}

func TestWithTaskExecutionSnapshot_RollsBackOnPanic(t *testing.T) {
	orch := newSnapshotTestOrchestrator()

	beforeCampaign, err := cloneCampaignForTest(orch.campaign)
	if err != nil {
		t.Fatalf("cloneCampaignForTest() error = %v", err)
	}

	_, err = orch.withTaskMutationSnapshot(&Task{ID: "/task_txn", Type: TaskTypeAssaultTriage}, func() (any, error) {
		orch.campaign.TotalTasks++
		panic("simulated panic")
	})

	if err == nil {
		t.Fatalf("expected panic to be converted into an error")
	}
	if !strings.Contains(err.Error(), "panic during") {
		t.Fatalf("expected panic classification in error, got %v", err)
	}
	if !reflect.DeepEqual(orch.campaign, beforeCampaign) {
		t.Fatalf("campaign state not rolled back after panic")
	}
}

func TestWithTaskExecutionSnapshot_RiskGateBlocksMutatingTaskWithForceBlockMode(t *testing.T) {
	orch := newSnapshotTestOrchestrator()
	orch.config.EnableRiskAutoWiring = true
	orch.config.RiskGateMode = RiskGateModeForceBlock
	orch.riskDecision = &CampaignRiskDecision{
		Score:         90,
		Threshold:     70,
		Gated:         true,
		OverrideLevel: "score_threshold",
		SnapshotID:    "snapshot-1",
	}

	ran := false
	_, err := orch.withTaskMutationSnapshot(&Task{ID: "/task_seed", Type: TaskTypeFileModify}, func() (any, error) {
		ran = true
		return "ok", nil
	})
	if err == nil {
		t.Fatalf("expected risk gate block error")
	}
	if !strings.Contains(err.Error(), "risk gate blocked mutating task") {
		t.Fatalf("unexpected error: %v", err)
	}
	if ran {
		t.Fatalf("risk-gated callback should not execute")
	}
}

func TestExecuteTaskWithRollback_MicroCheckpointFailureRollsBackState(t *testing.T) {
	orch := newSnapshotTestOrchestrator()
	orch.workspace = t.TempDir()
	orch.taskExecutor = &MockTaskExecutor{
		ExecuteFunc: func(ctx context.Context, req session.TaskRequest) (string, error) {
			return "ok", nil
		},
	}

	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.Shard = "coder"
	task.WriteSet = []string{"internal/missing_file.go"}

	_, err := orch.executeTaskWithRollback(context.Background(), task)
	if err == nil {
		t.Fatalf("expected micro-checkpoint failure")
	}
	if !strings.Contains(err.Error(), "micro-checkpoint") {
		t.Fatalf("expected micro-checkpoint error, got %v", err)
	}
	if got := orch.campaign.Phases[0].Tasks[0].Status; got != TaskPending {
		t.Fatalf("expected task status rollback to pending, got %s", got)
	}
}

func TestRecoverJournalSequence_TruncatesInvalidTail(t *testing.T) {
	orch := &Orchestrator{
		nerdDir: t.TempDir(),
	}
	campaignID := "campaign_recover"
	path := orch.journalPath(campaignID)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}

	line1 := mustJournalLine(t, campaignJournalEvent{
		Seq:              1,
		TimestampUnix:    1,
		EventType:        "snapshot_write_requested",
		CampaignID:       campaignID,
		SnapshotChecksum: "a1",
	})
	line2 := mustJournalLine(t, campaignJournalEvent{
		Seq:              2,
		TimestampUnix:    2,
		EventType:        "snapshot_write_committed",
		CampaignID:       campaignID,
		SnapshotChecksum: "a1",
	})
	// Non-monotonic sequence should be treated as invalid tail and truncated.
	line5 := mustJournalLine(t, campaignJournalEvent{
		Seq:              5,
		TimestampUnix:    5,
		EventType:        "snapshot_write_requested",
		CampaignID:       campaignID,
		SnapshotChecksum: "b2",
	})

	payload := strings.Join([]string{line1, line2, line5}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(payload), 0644); err != nil {
		t.Fatalf("write journal seed failed: %v", err)
	}

	if _, _, err := orch.recoverJournalLocked(campaignID); err != nil {
		t.Fatalf("recoverJournalLocked: %v", err)
	}
	if got := orch.journalSeq.Load(); got != 2 {
		t.Fatalf("expected recovered sequence 2, got %d", got)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read repaired journal failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected truncated journal length 2, got %d", len(lines))
	}
}

func TestWriteCampaignSnapshotAtomic_ReplacesExistingAndCleansTemp(t *testing.T) {
	orch := &Orchestrator{}
	dir := t.TempDir()
	path := filepath.Join(dir, "campaign.json")

	if err := orch.writeCampaignSnapshotAtomic(path, []byte("v1")); err != nil {
		t.Fatalf("first atomic write failed: %v", err)
	}
	if err := orch.writeCampaignSnapshotAtomic(path, []byte("v2")); err != nil {
		t.Fatalf("second atomic write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot failed: %v", err)
	}
	if string(data) != "v2" {
		t.Fatalf("expected replaced snapshot contents 'v2', got %q", string(data))
	}

	tempMatches, err := filepath.Glob(filepath.Join(dir, "campaign.json.tmp-*"))
	if err != nil {
		t.Fatalf("glob temp files failed: %v", err)
	}
	if len(tempMatches) != 0 {
		t.Fatalf("expected no temp files after atomic write, found %v", tempMatches)
	}
}

func TestRiskDecision_ConfigurableAndDeterministic(t *testing.T) {
	orch := newSnapshotTestOrchestrator()
	orch.config.EnableRiskAutoWiring = true
	orch.config.RiskGateMode = RiskGateModeAuto
	orch.config.RiskGateThreshold = 65
	orch.config.GlobalRiskGate = true
	orch.riskGateState = riskGateResolved{Advisory: true, Edge: true, Northstar: false}
	orch.campaign.Phases[0].Tasks[0].WriteSet = []string{"internal/campaign/txn.go"}

	d1 := orch.computeCampaignRiskDecision()
	d2 := orch.computeCampaignRiskDecision()
	if d1 == nil || d2 == nil {
		t.Fatalf("expected risk decisions, got d1=%v d2=%v", d1, d2)
	}
	if d1.Score != d2.Score || d1.Gated != d2.Gated || d1.SnapshotID != d2.SnapshotID || d1.OverrideLevel != d2.OverrideLevel {
		t.Fatalf("expected deterministic decision, got d1=%+v d2=%+v", d1, d2)
	}

	orch.config.RiskGateMode = RiskGateModeForceAllow
	forcedAllow := orch.computeCampaignRiskDecision()
	if forcedAllow == nil || forcedAllow.Gated {
		t.Fatalf("expected force-allow to disable gating, got %+v", forcedAllow)
	}

	orch.config.RiskGateMode = RiskGateModeForceBlock
	forcedBlock := orch.computeCampaignRiskDecision()
	if forcedBlock == nil || !forcedBlock.Gated {
		t.Fatalf("expected force-block to enable gating, got %+v", forcedBlock)
	}

	orch.config.RiskGateMode = RiskGateModeAuto
	orch.config.EnableRiskAutoWiring = false
	orch.riskDecision = &CampaignRiskDecision{Gated: true}
	if got := orch.shouldGateTask("/task_seed"); got {
		t.Fatalf("expected task gate false when auto wiring disabled in auto mode")
	}

	orch.config.EnableRiskAutoWiring = true
	orch.config.TaskRiskOverrides = map[string]bool{"/task_seed": false}
	orch.riskDecision = &CampaignRiskDecision{Gated: true}
	if got := orch.shouldGateTask("/task_seed"); got {
		t.Fatalf("expected task override to disable gating")
	}
}

func newSnapshotTestOrchestrator() *Orchestrator {
	now := time.Now()
	return &Orchestrator{
		kernel: &MockKernel{},
		campaign: &Campaign{
			ID:        "/campaign_txn_test",
			Type:      CampaignTypeCustom,
			Title:     "transaction test",
			Goal:      "verify rollback",
			Status:    StatusActive,
			CreatedAt: now,
			UpdatedAt: now,
			Phases: []Phase{
				{
					ID:         "/phase_0",
					CampaignID: "/campaign_txn_test",
					Name:       "phase 0",
					Order:      0,
					Status:     PhaseInProgress,
					Tasks: []Task{
						{
							ID:          "/task_seed",
							PhaseID:     "/phase_0",
							Description: "seed",
							Status:      TaskPending,
							Type:        TaskTypeFileModify,
							Priority:    PriorityNormal,
							Order:       0,
						},
					},
				},
			},
			CompletedPhases: 0,
			TotalPhases:     1,
			CompletedTasks:  0,
			TotalTasks:      1,
		},
		taskResults:     map[string]string{"/task_seed": "seed-result"},
		taskResultOrder: []string{"/task_seed"},
		policy:          testPolicy(nil),
	}
}

func mustJournalLine(t *testing.T, ev campaignJournalEvent) string {
	t.Helper()
	ev.Checksum = checksumJournalEvent(ev)
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal journal event failed: %v", err)
	}
	return string(raw)
}

func cloneCampaignForTest(src *Campaign) (*Campaign, error) {
	if src == nil {
		return nil, nil
	}

	raw, err := json.Marshal(src)
	if err != nil {
		return nil, err
	}

	var cloned Campaign
	if err := json.Unmarshal(raw, &cloned); err != nil {
		return nil, err
	}
	return &cloned, nil
}

func cloneStringMapForTest(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	maps.Copy(out, src)
	return out
}

func TestExpandSnapshotPaths_GlobSortedDedupedExcludesTxt(t *testing.T) {
	dir := t.TempDir()
	aGo := filepath.Join(dir, "a.go")
	bGo := filepath.Join(dir, "b.go")
	cTxt := filepath.Join(dir, "c.txt")
	for _, p := range []string{aGo, bGo, cTxt} {
		if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	pattern := filepath.Join(dir, "*.go")
	// Pass same glob twice to prove deduplication.
	expanded, err := expandSnapshotPaths([]string{pattern, pattern})
	if err != nil {
		t.Fatalf("expandSnapshotPaths() error = %v", err)
	}
	want := []string{filepath.Clean(aGo), filepath.Clean(bGo)}
	if !reflect.DeepEqual(expanded, want) {
		t.Fatalf("expandSnapshotPaths() = %v, want %v", expanded, want)
	}
	for _, p := range expanded {
		if strings.HasSuffix(p, ".txt") {
			t.Fatalf("unexpected .txt in expanded: %v", expanded)
		}
	}
}

func TestExpandSnapshotPaths_UnmatchedGlobYieldsEmpty(t *testing.T) {
	dir := t.TempDir()
	pattern := filepath.Join(dir, "no_match_*.go")
	expanded, err := expandSnapshotPaths([]string{pattern})
	if err != nil {
		t.Fatalf("expandSnapshotPaths() error = %v", err)
	}
	if len(expanded) != 0 {
		t.Fatalf("expected empty, got %v", expanded)
	}
	if expanded != nil {
		t.Fatalf("expected nil slice for empty expansion, got %v", expanded)
	}
}

func TestExpandSnapshotPaths_ExactMissingPathPreserved(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "does_not_exist.go")
	expanded, err := expandSnapshotPaths([]string{missing})
	if err != nil {
		t.Fatalf("expandSnapshotPaths() error = %v", err)
	}
	want := []string{filepath.Clean(missing)}
	if !reflect.DeepEqual(expanded, want) {
		t.Fatalf("expandSnapshotPaths() = %v, want %v", expanded, want)
	}
	// Verify capture semantics can produce Exists:false for preserved missing path.
	orch := &Orchestrator{campaign: &Campaign{ID: "test", Phases: []Phase{{ID: "p0", Tasks: []Task{{ID: "t0", Type: TaskTypeFileModify}}}}}}
	orch.campaign.Phases[0].Tasks[0].WriteSet = []string{missing}
	snap, err := orch.captureTaskExecutionSnapshot(&orch.campaign.Phases[0].Tasks[0])
	if err != nil {
		t.Fatalf("captureTaskExecutionSnapshot() error = %v", err)
	}
	if len(snap.fileMutations) != 1 || snap.fileMutations[0].Exists {
		t.Fatalf("expected single Exists:false mutation, got %#v", snap.fileMutations)
	}
	if !strings.EqualFold(snap.fileMutations[0].Path, filepath.Clean(missing)) {
		t.Fatalf("unexpected path %q", snap.fileMutations[0].Path)
	}
}

func TestExpandSnapshotPaths_InvalidGlobYieldsError(t *testing.T) {
	// "[invalid" is an invalid glob per path/filepath.Match.
	_, err := expandSnapshotPaths([]string{"[invalid"})
	if err == nil {
		t.Fatalf("expected error for invalid glob, got nil")
	}
	if !strings.Contains(err.Error(), "invalid glob pattern") {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestWithTaskExecutionSnapshot_FileModifyCreatingOnlyGlobMatchRollsBack(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing.go")
	created := filepath.Join(dir, "orphan.go")
	if err := os.WriteFile(existing, []byte("package sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{filepath.Join(dir, "*.go")}

	_, err := orch.withTaskMutationSnapshot(task, func() (any, error) {
		return "created orphan", os.WriteFile(created, []byte("package sample\n"), 0o644)
	})
	if err == nil || !strings.Contains(err.Error(), "broad glob") {
		t.Fatalf("expected file_modify broad-glob contract error, got %v", err)
	}
	// Orphan has unknown provenance (could be human/concurrent agent) — rollback must NOT delete it.
	if _, statErr := os.Stat(created); statErr != nil {
		t.Fatalf("new broad-glob match should remain visible for operator recovery, stat err: %v", statErr)
	}
	if got, readErr := os.ReadFile(created); readErr != nil || string(got) != "package sample\n" {
		t.Fatalf("orphan content not preserved: content=%q err=%v", got, readErr)
	}
	if got, readErr := os.ReadFile(existing); readErr != nil || string(got) != "package sample\n" {
		t.Fatalf("pre-existing match changed: content=%q err=%v", got, readErr)
	}
}

func TestWithTaskExecutionSnapshot_FileModifyExistingMatchSucceeds(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing.go")
	if err := os.WriteFile(existing, []byte("package before\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{filepath.Join(dir, "*.go")}

	result, err := orch.withTaskMutationSnapshot(task, func() (any, error) {
		return "updated", os.WriteFile(existing, []byte("package after\n"), 0o644)
	})
	if err != nil {
		t.Fatalf("expected successful existing-file modification, got %v", err)
	}
	if result != "updated" {
		t.Fatalf("result = %v, want updated", result)
	}
	if got, readErr := os.ReadFile(existing); readErr != nil || string(got) != "package after\n" {
		t.Fatalf("successful content not retained: content=%q err=%v", got, readErr)
	}
}

func TestWithTaskExecutionSnapshot_DirectoryWriteSetModifiedFileSucceeds(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "pkg")
	if err := os.MkdirAll(filepath.Join(pkg, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(pkg, "a.go")
	nested := filepath.Join(pkg, "sub", "b.go")
	if err := os.WriteFile(target, []byte("package before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nested, []byte("package sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{pkg}

	result, err := orch.withTaskMutationSnapshot(task, func() (any, error) {
		return "updated", os.WriteFile(target, []byte("package after\n"), 0o644)
	})
	if err != nil {
		t.Fatalf("expected successful directory-scoped modification, got %v", err)
	}
	if result != "updated" {
		t.Fatalf("result = %v, want updated", result)
	}
	if got, readErr := os.ReadFile(target); readErr != nil || string(got) != "package after\n" {
		t.Fatalf("successful content not retained: content=%q err=%v", got, readErr)
	}
}

func TestWithTaskExecutionSnapshot_DirectoryWriteSetNothingModifiedFails(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "pkg")
	if err := os.MkdirAll(filepath.Join(pkg, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "a.go"), []byte("package before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "sub", "b.go"), []byte("package sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{pkg}

	_, err := orch.withTaskMutationSnapshot(task, func() (any, error) {
		return "no-op", nil
	})
	if err == nil || !strings.Contains(err.Error(), "modified no pre-existing file") {
		t.Fatalf("expected no-modification contract error, got %v", err)
	}
}

func TestWithTaskExecutionSnapshot_DirectoryWriteSetRollsBackNestedFile(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "pkg")
	if err := os.MkdirAll(filepath.Join(pkg, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "a.go"), []byte("package before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(pkg, "sub", "b.go")
	if err := os.WriteFile(nested, []byte("package sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{pkg}

	wantErr := errors.New("boom")
	_, err := orch.withTaskMutationSnapshot(task, func() (any, error) {
		if writeErr := os.WriteFile(nested, []byte("package mutated\n"), 0o644); writeErr != nil {
			return nil, writeErr
		}
		return nil, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
	if got, readErr := os.ReadFile(nested); readErr != nil || string(got) != "package sub\n" {
		t.Fatalf("nested file not restored: content=%q err=%v", got, readErr)
	}
}

func TestCaptureTaskExecutionSnapshot_DirectorySkipsNerdAndGit(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "pkg")
	if err := os.MkdirAll(filepath.Join(pkg, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "a.go"), []byte("package before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "sub", "b.go"), []byte("package sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pkg, ".nerd", "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, ".nerd", "cache", "manifest.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pkg, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{pkg}

	snapshot, err := orch.captureTaskExecutionSnapshot(task)
	if err != nil {
		t.Fatalf("captureTaskExecutionSnapshot() error = %v", err)
	}
	for _, fs := range snapshot.fileMutations {
		if strings.Contains(fs.Path, ".nerd") || strings.Contains(fs.Path, ".git") {
			t.Fatalf("snapshot must skip VCS/workspace-state dirs, got %q", fs.Path)
		}
	}
	want := map[string]bool{
		strings.ToLower(filepath.Clean(filepath.Join(pkg, "a.go"))):        false,
		strings.ToLower(filepath.Clean(filepath.Join(pkg, "sub", "b.go"))): false,
	}
	for _, fs := range snapshot.fileMutations {
		key := strings.ToLower(filepath.Clean(fs.Path))
		if _, ok := want[key]; ok {
			want[key] = true
		}
	}
	for path, seen := range want {
		if !seen {
			t.Fatalf("expected snapshot to record %s, got %v", path, snapshot.fileMutations)
		}
	}
}

func TestRollback_RemovesFilesTheAttemptCreated(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "pkg")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(pkg, "existing.go")
	original := []byte("package sample\n// original\n")
	if err := os.WriteFile(existing, original, 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{pkg}

	snapshot, err := orch.captureTaskExecutionSnapshot(task)
	if err != nil {
		t.Fatalf("captureTaskExecutionSnapshot() error = %v", err)
	}

	created := filepath.Join(pkg, "new.go")
	if err := os.WriteFile(created, []byte("package sample\n// created\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("package sample\n// modified\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := orch.rollbackTaskExecutionSnapshot(snapshot); err != nil {
		t.Fatalf("rollbackTaskExecutionSnapshot() error = %v", err)
	}
	if got, readErr := os.ReadFile(existing); readErr != nil || string(got) != string(original) {
		t.Fatalf("existing content not restored: content=%q err=%v", got, readErr)
	}
	if _, statErr := os.Stat(created); !os.IsNotExist(statErr) {
		t.Fatalf("created file should be removed by rollback, stat err: %v", statErr)
	}
}

// Ladder C4: a failed attempt's rollback restores the declared write set and
// undoes the attempt's own writes outside it -- the file it created and the
// caller it edited to import that file -- and leaves a file another writer put
// outside the set, which the attempt never wrote, as it is.
func TestRollback_UndoesTheAttemptsOwnWritesOutsideTheWriteSetAndNoOneElses(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "pkg")
	outsideDir := filepath.Join(dir, "other")
	for _, d := range []string{pkg, outsideDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	existing := filepath.Join(pkg, "existing.go")
	const original = "package sample\n// original\n"
	write(existing, original)
	caller := filepath.Join(outsideDir, "caller.go")
	const callerBefore = "package other\n"
	write(caller, callerBefore)

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{pkg}

	snapshot, err := orch.captureTaskExecutionSnapshot(task)
	if err != nil {
		t.Fatalf("captureTaskExecutionSnapshot() error = %v", err)
	}
	orch.beginAttempt(task)

	inside := filepath.Join(pkg, "new.go")
	write(inside, "package sample\n// created\n")
	write(existing, "package sample\n// modified\n")
	own := filepath.Join(outsideDir, "own.go")
	const ownContent = "package other\n// the attempt's\n"
	write(own, ownContent)
	const callerAfter = "package other\n\nimport _ \"example/pkg\"\n"
	write(caller, callerAfter)
	// The turn's observed return carries what it wrote outside the set.
	orch.recordAttemptWrites(task, []observation.FileWrite{
		{Path: own, Before: observation.FileState{Known: true}, After: observation.FileState{Known: true, Exists: true, Content: ownContent}},
		{Path: caller, Before: observation.FileState{Known: true, Exists: true, Content: callerBefore}, After: observation.FileState{Known: true, Exists: true, Content: callerAfter}},
	})
	sibling := filepath.Join(outsideDir, "sibling.go")
	const siblingContent = "package other\n// another writer's\n"
	write(sibling, siblingContent)

	cause := errors.New("the turn ended /unverified")
	if err := orch.undoFailedAttempt(task, snapshot, cause); !errors.Is(err, cause) || err.Error() != cause.Error() {
		t.Fatalf("undoFailedAttempt() = %v, want the cause alone: everything was put back", err)
	}
	if got, readErr := os.ReadFile(existing); readErr != nil || string(got) != original {
		t.Fatalf("existing content not restored: content=%q err=%v", got, readErr)
	}
	for _, gone := range []string{inside, own} {
		if _, statErr := os.Stat(gone); !os.IsNotExist(statErr) {
			t.Fatalf("%s was created by the attempt and survived its rollback, stat err: %v", gone, statErr)
		}
	}
	if got, readErr := os.ReadFile(caller); readErr != nil || string(got) != callerBefore {
		t.Fatalf("the attempt's edit outside its write set survived: content=%q err=%v", got, readErr)
	}
	if got, readErr := os.ReadFile(sibling); readErr != nil || string(got) != siblingContent {
		t.Fatalf("another writer's file outside the write set must survive: content=%q err=%v", got, readErr)
	}
	if writes := orch.attemptWrites(task); writes != nil {
		t.Fatalf("the attempt's record outlived its undo: %v", writes)
	}
}

func TestRollback_LeavesBroadGlobMatchesAlone(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing.go")
	original := []byte("package sample\n// original\n")
	if err := os.WriteFile(existing, original, 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{filepath.Join(dir, "*.go")}

	snapshot, err := orch.captureTaskExecutionSnapshot(task)
	if err != nil {
		t.Fatalf("captureTaskExecutionSnapshot() error = %v", err)
	}
	if len(snapshot.snapshotRoots) != 0 {
		t.Fatalf("broad-glob write set must contribute no snapshot root, got %v", snapshot.snapshotRoots)
	}

	created := filepath.Join(dir, "new.go")
	createdContent := []byte("package sample\n// created\n")
	if err := os.WriteFile(created, createdContent, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := orch.rollbackTaskExecutionSnapshot(snapshot); err != nil {
		t.Fatalf("rollbackTaskExecutionSnapshot() error = %v", err)
	}
	if got, readErr := os.ReadFile(created); readErr != nil || string(got) != string(createdContent) {
		t.Fatalf("new broad-glob match must survive rollback (provenance unknown): content=%q err=%v", got, readErr)
	}
	if got, readErr := os.ReadFile(existing); readErr != nil || string(got) != string(original) {
		t.Fatalf("pre-existing glob match not preserved: content=%q err=%v", got, readErr)
	}
}

func TestRollback_RemovesEmptyDirectoriesItCreated(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "pkg")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(pkg, "existing.go")
	original := []byte("package sample\n// original\n")
	if err := os.WriteFile(existing, original, 0o644); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(pkg, "keep")
	if err := os.MkdirAll(keep, 0o755); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{pkg}

	snapshot, err := orch.captureTaskExecutionSnapshot(task)
	if err != nil {
		t.Fatalf("captureTaskExecutionSnapshot() error = %v", err)
	}

	created := filepath.Join(pkg, "sub", "new.go")
	if err := os.MkdirAll(filepath.Dir(created), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(created, []byte("package sample\n// created\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := orch.rollbackTaskExecutionSnapshot(snapshot); err != nil {
		t.Fatalf("rollbackTaskExecutionSnapshot() error = %v", err)
	}
	if _, statErr := os.Stat(created); !os.IsNotExist(statErr) {
		t.Fatalf("created file should be removed by rollback, stat err: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Dir(created)); !os.IsNotExist(statErr) {
		t.Fatalf("empty directory created by the attempt should be removed by rollback, stat err: %v", statErr)
	}
	if info, statErr := os.Stat(keep); statErr != nil || !info.IsDir() {
		t.Fatalf("pre-existing empty directory must survive rollback: info=%v err=%v", info, statErr)
	}
	if got, readErr := os.ReadFile(existing); readErr != nil || string(got) != string(original) {
		t.Fatalf("existing content not preserved: content=%q err=%v", got, readErr)
	}
}

func TestExecuteTaskWithRollback_FileModifyCreateOnlyRefusedTwice(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "pkg")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(pkg, "existing.go")
	original := []byte("package sample\n// original\n")
	if err := os.WriteFile(existing, original, 0o644); err != nil {
		t.Fatal(err)
	}
	newFile := filepath.Join(pkg, "new.go")

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.Shard = "coder"
	task.WriteSet = []string{pkg}
	orch.taskExecutor = &MockTaskExecutor{
		ExecuteFunc: func(ctx context.Context, req session.TaskRequest) (string, error) {
			// Recurse-wave shape: the attempt only creates a new helper file,
			// never touching a pre-existing file in the write set.
			if err := os.WriteFile(newFile, []byte("package sample\n// orphan helper\n"), 0o644); err != nil {
				return "", err
			}
			return "ok", nil
		},
	}

	// A refused attempt must leave the workspace as it found it, or its
	// leftover satisfies the gate on the next try. Both identical attempts
	// must be refused with no trace.
	for attempt := 1; attempt <= 2; attempt++ {
		_, err := orch.executeTaskWithRollback(context.Background(), task)
		if err == nil || !strings.Contains(err.Error(), "modified no pre-existing file") {
			t.Fatalf("attempt %d: expected file_modify no-modification refusal, got %v", attempt, err)
		}
		if _, statErr := os.Stat(newFile); !os.IsNotExist(statErr) {
			t.Fatalf("attempt %d: orphan file must not survive refusal, stat err: %v", attempt, statErr)
		}
		if got, readErr := os.ReadFile(existing); readErr != nil || string(got) != string(original) {
			t.Fatalf("attempt %d: existing content not preserved: content=%q err=%v", attempt, got, readErr)
		}
	}
}

func TestWithTaskExecutionSnapshot_FileCreateExactNewPathRemainsAllowed(t *testing.T) {
	dir := t.TempDir()
	created := filepath.Join(dir, "created.go")
	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileCreate
	task.WriteSet = []string{created}

	_, err := orch.withTaskMutationSnapshot(task, func() (any, error) {
		return "created", os.WriteFile(created, []byte("package sample\n"), 0o644)
	})
	if err != nil {
		t.Fatalf("file_create unexpectedly rejected: %v", err)
	}
	if _, statErr := os.Stat(created); statErr != nil {
		t.Fatalf("created file missing after success: %v", statErr)
	}
}

func TestWithTaskExecutionSnapshot_GlobRollbackPreservesPreExistingMatches(t *testing.T) {
	dir := t.TempDir()
	existingA := filepath.Join(dir, "a.go")
	existingB := filepath.Join(dir, "b.go")
	created := filepath.Join(dir, "new.go")
	for _, path := range []string{existingA, existingB} {
		if err := os.WriteFile(path, []byte("original\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{filepath.Join(dir, "*.go")}
	wantErr := errors.New("force rollback")

	_, err := orch.withTaskMutationSnapshot(task, func() (any, error) {
		if writeErr := os.WriteFile(created, []byte("new\n"), 0o644); writeErr != nil {
			return nil, writeErr
		}
		// Mutate a pre-existing match so fileMutations rollback is exercised.
		if writeErr := os.WriteFile(existingA, []byte("mutated\n"), 0o644); writeErr != nil {
			return nil, writeErr
		}
		return nil, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
	// New broad-glob match has unknown provenance — must remain visible, not deleted.
	if _, statErr := os.Stat(created); statErr != nil {
		t.Fatalf("new broad-glob match should remain visible for operator recovery, stat err: %v", statErr)
	}
	if got, readErr := os.ReadFile(created); readErr != nil || string(got) != "new\n" {
		t.Fatalf("new broad-glob match content not preserved: content=%q err=%v", got, readErr)
	}
	// Pre-existing match must be restored by exact-path snapshot rollback.
	if got, readErr := os.ReadFile(existingA); readErr != nil || string(got) != "original\n" {
		t.Fatalf("pre-existing match %s not restored: content=%q err=%v", existingA, got, readErr)
	}
	if got, readErr := os.ReadFile(existingB); readErr != nil || string(got) != "original\n" {
		t.Fatalf("pre-existing match %s not preserved: content=%q err=%v", existingB, got, readErr)
	}
}
func TestWithTaskExecutionSnapshot_FileModifyExistingChangePlusNewGlobMatchFailsClosed(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing.go")
	newFile := filepath.Join(dir, "new.go")
	if err := os.WriteFile(existing, []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{filepath.Join(dir, "*.go")}

	_, err := orch.withTaskMutationSnapshot(task, func() (any, error) {
		if writeErr := os.WriteFile(existing, []byte("after\n"), 0o644); writeErr != nil {
			return nil, writeErr
		}
		return "orphan+change", os.WriteFile(newFile, []byte("new content\n"), 0o644)
	})
	if err == nil || !strings.Contains(err.Error(), "broad glob") {
		t.Fatalf("expected fail-closed broad-glob contract error, got %v", err)
	}
	// Existing file must be restored despite the fail-closed contract error.
	if got, readErr := os.ReadFile(existing); readErr != nil || string(got) != "before\n" {
		t.Fatalf("existing content not restored after fail-closed: content=%q err=%v", got, readErr)
	}
	// New glob match must remain visible (unknown provenance).
	if _, statErr := os.Stat(newFile); statErr != nil {
		t.Fatalf("new broad-glob match should remain visible for operator recovery, stat err: %v", statErr)
	}
	if got, readErr := os.ReadFile(newFile); readErr != nil || string(got) != "new content\n" {
		t.Fatalf("new content not preserved: content=%q err=%v", got, readErr)
	}
}

func TestWithTaskExecutionSnapshot_FileModifyDeletesExistingViaGlobRollsBack(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "target.go")
	original := []byte("package sample\n// original\n")
	if err := os.WriteFile(existing, original, 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{filepath.Join(dir, "*.go")}

	_, err := orch.withTaskMutationSnapshot(task, func() (any, error) {
		if rmErr := os.Remove(existing); rmErr != nil {
			return nil, rmErr
		}
		return "deleted", nil
	})
	if err == nil || !strings.Contains(err.Error(), "deleted pre-existing file") {
		t.Fatalf("expected file_modify delete contract error, got %v", err)
	}
	got, readErr := os.ReadFile(existing)
	if readErr != nil {
		t.Fatalf("expected rollback to restore deleted file, read err: %v", readErr)
	}
	if string(got) != string(original) {
		t.Fatalf("rollback did not restore exact original bytes: want %q, got %q", original, got)
	}
}

func TestWithTaskExecutionSnapshot_FileModify_ModifiedFirstDeletedSecondFailsAndRestores(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.go")
	bPath := filepath.Join(dir, "b.go")
	originalA := []byte("package sample\n// original a\n")
	originalB := []byte("package sample\n// original b\n")
	if err := os.WriteFile(aPath, originalA, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, originalB, 0o644); err != nil {
		t.Fatal(err)
	}

	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{filepath.Join(dir, "*.go")}

	_, err := orch.withTaskMutationSnapshot(task, func() (any, error) {
		if writeErr := os.WriteFile(aPath, []byte("package sample\n// modified a\n"), 0o644); writeErr != nil {
			return nil, writeErr
		}
		if rmErr := os.Remove(bPath); rmErr != nil {
			return nil, rmErr
		}
		return "modified+deleted", nil
	})
	if err == nil || !strings.Contains(err.Error(), "deleted pre-existing file") {
		t.Fatalf("expected file_modify delete contract error for mixed modify-delete, got %v", err)
	}
	if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(filepath.Base(bPath))) {
		t.Fatalf("expected error to reference deleted file %s, got %v", bPath, err)
	}
	gotA, readErr := os.ReadFile(aPath)
	if readErr != nil {
		t.Fatalf("expected rollback to restore first file, read err: %v", readErr)
	}
	if string(gotA) != string(originalA) {
		t.Fatalf("first file not restored: want %q, got %q", originalA, gotA)
	}
	gotB, readErr := os.ReadFile(bPath)
	if readErr != nil {
		t.Fatalf("expected rollback to restore deleted second file, read err: %v", readErr)
	}
	if string(gotB) != string(originalB) {
		t.Fatalf("second file not restored: want %q, got %q", originalB, gotB)
	}
}

// computeCampaignRiskDecision is the risk decision for the orchestrator's
// campaign as it stands, computed the way the preflight computes it.
func (o *Orchestrator) computeCampaignRiskDecision() *CampaignRiskDecision {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.campaign == nil {
		return nil
	}
	return buildCampaignRiskDecision(o.campaign, o.config, o.riskGateState, collectCampaignRiskPaths(o.campaign), nil)
}

// TODO: TEST_GAP: [Null/Undefined/Empty] Verify expandSnapshotPaths behavior when called with an array containing only empty strings (e.g., []string{""}).
// TODO: TEST_GAP: [Type Coercion] Verify expandSnapshotPaths handles path traversal attempts gracefully without resolving outside the workspace (e.g., "../../../etc/passwd").
// TODO: TEST_GAP: [User request Extremes] Verify performance of listNewBroadGlobMatches when evaluating deeply nested, explosive glob patterns (e.g., "*/*/*/*/") on a large mock directory structure.
// TODO: TEST_GAP: [State Conflicts] Verify validateFileModifyOutcome handles concurrent file deletion or permission changes (e.g., os.ReadFile failing with permission denied mid-flight) accurately and without panicking.

// Live 2026-11-03: an eight-file file_modify attempt compiled and passed its
// narrow gates, then failed on one whole-repo sweep test. The rollback undid
// all eight files and the replanned attempt dropped two of them. A failure
// that names only red tests keeps the attempt's writes for the next attempt;
// a red build still rolls back.
func TestWithTaskMutationSnapshot_KeepsCompilingWritesOnTestOnlyVerificationFailure(t *testing.T) {
	cases := []struct {
		name string
		err  error
		keep bool
	}{
		{"final suite only", withSignals(fmt.Errorf("execution failed: %w: final workspace failed mechanical checks: final suite fails: TestSweep", session.ErrVerificationFailed), "/failed", "/tests_not_green"), true},
		{"own tests red", withSignals(fmt.Errorf("%w: tests fail: TestValue", session.ErrVerificationFailed), "/tests_not_green"), true},
		{"build red", withSignals(fmt.Errorf("%w: final workspace failed mechanical checks: build fails: x.go:1: undefined: y", session.ErrVerificationFailed), "/build_not_green", "/tests_not_green"), false},
		{"build gate failed", withSignals(fmt.Errorf("%w: go build exited 1", session.ErrVerificationFailed), "/build_failed"), false},
		{"no verdict signal", fmt.Errorf("%w: edits broke the build and the repair loop did not converge", session.ErrVerificationFailed), false},
		{"unrelated failure", errors.New("provider exploded"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Production observations carry canonical absolute paths. Match
			// that identity when the runner's TempDir uses a short alias.
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			existing := filepath.Join(dir, "existing.go")
			const original = "package sample\n// original\n"
			const edited = "package sample\n// edited\n"
			if err := os.WriteFile(existing, []byte(original), 0o644); err != nil {
				t.Fatal(err)
			}
			orch := newSnapshotTestOrchestrator()
			orch.workspace = dir
			task := &orch.campaign.Phases[0].Tasks[0]
			task.Type = TaskTypeFileModify
			task.WriteSet = []string{existing}

			_, err = orch.withTaskMutationSnapshot(task, func() (any, error) {
				if err := os.WriteFile(existing, []byte(edited), 0o644); err != nil {
					t.Fatal(err)
				}
				orch.recordAttemptWrites(task, []observation.FileWrite{{
					Path:   existing,
					Before: observation.FileState{Known: true, Exists: true, Content: original},
					After:  observation.FileState{Known: true, Exists: true, Content: edited},
				}})
				return nil, tc.err
			})
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			got, _ := os.ReadFile(existing)
			if tc.keep && string(got) != edited {
				t.Fatalf("compiling writes were rolled back on a test-only failure: %q", got)
			}
			if !tc.keep && string(got) != original {
				t.Fatalf("writes survived a failure that must roll back: %q", got)
			}
		})
	}
}

// campaign-rollback-file-metadata #1: a rollback that recreates a file
// writes its captured permission bits, not 0644.
func TestRollback_RestoresCapturedFileMode(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Keep the read-only attribute meaningful on Windows and compare the
	// actual mode that the host can observe rather than forcing POSIX bits.
	if err := os.Chmod(script, 0o555); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(script, 0o755) })
	orch := newSnapshotTestOrchestrator()
	orch.workspace = dir
	task := &orch.campaign.Phases[0].Tasks[0]
	task.Type = TaskTypeFileModify
	task.WriteSet = []string{script}
	snapshot, err := orch.captureTaskExecutionSnapshot(task)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
	if err := orch.rollbackTaskExecutionSnapshot(snapshot); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	info, err := os.Stat(script)
	if err != nil {
		t.Fatalf("script not restored: %v", err)
	}
	if got, want := info.Mode().Perm(), before.Mode().Perm(); got != want {
		t.Fatalf("restored mode = %o, want captured %o", got, want)
	}
}
