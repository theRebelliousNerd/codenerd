package campaign

import (
	"codenerd/internal/core"
	"codenerd/internal/observation"
	"codenerd/internal/session"
	"codenerd/internal/tactile"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDurablePauseSurvivesSnapshotSaveAndStopsRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// The caller is the process's working directory, the package directory
	// go test runs in, and not the configured workspace. It is not changed:
	// a chdir into a fresh temp directory is an input go test hashes by its
	// path, so it kept this whole package's results out of the test cache.
	caller, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(caller, ".nerd", "cache", "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("%s already holds .nerd/cache/manifest.json; the test cannot tell whether a pathless campaign scans it", caller)
	}
	if err := os.WriteFile(filepath.Join(root, "marker.go"), []byte("package fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	taskExecutor := &MockTaskExecutor{ExecuteObservedFunc: func(context.Context, session.TaskRequest) (observation.Return, error) {
		t.Error("task dispatched despite durable pause")
		return observation.Return{}, context.Canceled
	}}
	o, err := NewOrchestrator(OrchestratorConfig{Workspace: root, Kernel: k, LLMClient: &MockLLMClient{}, PlanningLLMClient: &MockLLMClient{}, TaskExecutor: taskExecutor, Executor: tactile.NewDirectExecutor(), VirtualStore: &core.VirtualStore{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = o.Close() })
	o.campaign = &Campaign{ID: "/campaign_pause", Type: CampaignTypeCustom, Title: "Pause owner", Goal: "wait", Status: StatusActive, TotalTasks: 1, TotalPhases: 1, Phases: []Phase{{ID: "/phase_wait", Status: PhasePending, Tasks: []Task{{ID: "/task_wait", Type: TaskTypeResearch, Status: TaskPending}}}}}
	if err := RequestPause(root, o.campaign.ID); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	err = o.saveCampaign()
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err = o.Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("owner did not observe pause: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, ".nerd", "campaigns", "campaign_pause.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved Campaign
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Status != StatusPaused || o.isRunning {
		t.Fatalf("owner not joined and paused: %s", saved.Status)
	}
	if got := saved.Phases[0].Tasks[0].Status; got != TaskPending {
		t.Fatalf("task status at pause = %s, want pending", got)
	}
	if _, err := os.Stat(filepath.Join(caller, ".nerd", "cache", "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("pathless campaign scanned the caller instead of its configured workspace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".nerd", "cache", "manifest.json")); err != nil {
		t.Fatalf("configured workspace was not scanned by risk intelligence: %v", err)
	}
	if err := ClearPauseRequest(root, o.campaign.ID); err != nil {
		t.Fatal(err)
	}
	path, _ := pauseRequestPath(root, o.campaign.ID)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("resume did not clear signal")
	}
}
func TestPauseRejectsEscapingIdentity(t *testing.T) {
	for _, id := range []string{"", "/../escape", "C:/outside", "//bad", ".."} {
		if RequestPause(t.TempDir(), id) == nil {
			t.Fatalf("accepted %q", id)
		}
	}
}

func TestDurablePauseDuringAcceptancePreventsCompletion(t *testing.T) {
	t.Parallel()
	exec := &pauseAfterAcceptance{}
	o := acceptanceOrchestrator(t, &Acceptance{Command: []string{"go", "version"}}, exec)
	exec.after = func() error { return RequestPause(o.workspace, o.campaign.ID) }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := o.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run returned %v, want context.Canceled", err)
	}
	if exec.calls != 1 {
		t.Fatalf("acceptance ran %d times, want once", exec.calls)
	}
	if o.campaign.Status != StatusPaused {
		t.Fatalf("campaign status = %s, want paused", o.campaign.Status)
	}
	if err := ClearPauseRequest(o.workspace, o.campaign.ID); err != nil {
		t.Fatal(err)
	}
	exec.after = nil
	if err := o.Run(ctx); err != nil {
		t.Fatalf("explicit resume: %v", err)
	}
	if o.campaign.Status != StatusCompleted || len(o.campaign.Acceptance.Rounds) != 1 || !o.campaign.Acceptance.Rounds[0].Passed {
		t.Fatalf("resumed status = %s, rounds = %+v; want completed with one passing witness", o.campaign.Status, o.campaign.Acceptance.Rounds)
	}
}

// Simulate an acceptance command completing immediately after the operator
// writes the durable signal.
type pauseAfterAcceptance struct {
	scriptedAcceptance
	calls int
	after func() error
}

func (p *pauseAfterAcceptance) Execute(context.Context, tactile.Command) (*tactile.ExecutionResult, error) {
	p.calls++
	if p.after != nil {
		if err := p.after(); err != nil {
			return nil, err
		}
	}
	return &tactile.ExecutionResult{Success: true}, nil
}
