package campaign

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Nine call sites spelled campaign persistence as `_ = o.saveCampaign()`.
// saveCampaign logs its own cause, but the caller dropped the outcome, so
// nothing recorded WHICH checkpoint was lost and no operator-facing surface
// heard about it: the campaign kept running with completed phases and replans
// that existed only in memory, and a crash rolled it back to whichever snapshot
// happened to succeed.

func TestPersistCampaign_EmitsAnEventWhenTheSnapshotCannotBeWritten(t *testing.T) {
	dir := t.TempDir()

	// A regular file where the campaigns directory must go: MkdirAll fails, so
	// saveCampaign fails, on a path the orchestrator otherwise treats as fine.
	blocked := filepath.Join(dir, "campaigns")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}

	events := make(chan OrchestratorEvent, 4)
	o := &Orchestrator{
		workspace: dir,
		nerdDir:   dir,
		eventChan: events,
		campaign:  &Campaign{ID: "/campaign_persist_test"},
	}

	o.persistCampaign("phase completion")

	select {
	case ev := <-events:
		if ev.Type != EventSnapshotWriteFailed {
			t.Fatalf("expected %q, got %q", EventSnapshotWriteFailed, ev.Type)
		}
		if !strings.Contains(ev.Message, "phase completion") {
			t.Errorf("event should name the lost checkpoint, got: %q", ev.Message)
		}
	default:
		t.Fatal("a failed campaign snapshot produced no event; the operator is told nothing")
	}
}

func TestPersistCampaign_StaysSilentOnSuccess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	events := make(chan OrchestratorEvent, 4)
	o := &Orchestrator{
		workspace: dir,
		nerdDir:   dir,
		eventChan: events,
		campaign:  &Campaign{ID: "/campaign_persist_ok"},
	}

	o.persistCampaign("autosave")

	select {
	case ev := <-events:
		t.Fatalf("a successful snapshot emitted %q", ev.Type)
	default:
	}
	if _, err := os.Stat(filepath.Join(dir, "campaigns", "/campaign_persist_ok.json")); err == nil {
		return // written under the id as-is
	}
}

// EventSnapshotWriteFailed must be in the closed set, or every UI drops it
// through a default branch and the fix above is decorative.
func TestSnapshotWriteFailedIsAKnownEventType(t *testing.T) {
	if !slices.Contains(orchestratorEventTypes, EventSnapshotWriteFailed) {
		t.Fatal("EventSnapshotWriteFailed is not in orchestratorEventTypes")
	}
}

func TestRun_CompletionRequiresCommittedSnapshot(t *testing.T) {
	for _, stage := range []string{JournalEventSnapshotRequested, JournalEventSnapshotCommitted} {
		t.Run(stage, func(t *testing.T) { testCompletionSnapshotFailure(t, stage) })
	}
}

func testCompletionSnapshotFailure(t *testing.T, stage string) {
	t.Helper()
	exec := &scriptedAcceptance{exits: []int{0}}
	o := acceptanceOrchestrator(t, &Acceptance{Command: []string{"go", "version"}}, exec)
	dir := filepath.Join(o.nerdDir, "campaigns")
	if err := o.saveCampaign(); err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("completion journal unavailable")
	write := osWriteJournal
	t.Cleanup(func() { osWriteJournal = write })
	failed := 0
	var terminalChecksum string
	osWriteJournal = func(f *os.File, data []byte) (int, error) {
		var entry campaignJournalEvent
		if err := json.Unmarshal(data, &entry); err == nil {
			if entry.EventType == JournalEventSnapshotRequested {
				var request struct{ Status CampaignStatus }
				if err := json.Unmarshal(entry.Payload, &request); err == nil && request.Status == StatusCompleted {
					terminalChecksum = entry.SnapshotChecksum
				}
			}
			if terminalChecksum != "" && entry.SnapshotChecksum == terminalChecksum && entry.EventType == stage {
				failed++
				return 0, wantErr
			}
		}
		return write(f, data)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := o.Run(ctx); !errors.Is(err, wantErr) {
		t.Fatalf("Run returned %v, want completion write error", err)
	}
	if failed != 1 || !o.storageHeld || o.isRunning || o.campaign.Status == StatusCompleted {
		t.Fatalf("writes rejected = %d, storage hold = %t, running = %t, live status = %s", failed, o.storageHeld, o.isRunning, o.campaign.Status)
	}
	requireEvents := func(wantFailed, wantCompleted int) {
		t.Helper()
		failed, completed := 0, 0
		for len(o.eventChan) > 0 {
			ev := <-o.eventChan
			switch ev.Type {
			case EventSnapshotWriteFailed:
				if !strings.Contains(ev.Message, "campaign completion") {
					t.Errorf("snapshot failure event: %s", ev.Message)
				}
				failed++
			case EventCampaignCompleted:
				completed++
			}
		}
		if failed != wantFailed || completed != wantCompleted {
			t.Fatalf("failure/completion events = %d/%d, want %d/%d", failed, completed, wantFailed, wantCompleted)
		}
	}
	requireEvents(1, 0)
	beforeRetry := inspectCampaignRecovery(dir, o.campaign.ID)
	if beforeRetry.LastCommittedChecksum == terminalChecksum {
		t.Fatalf("failed write has an acknowledged terminal checksum: %+v", beforeRetry)
	}
	if stage == JournalEventSnapshotCommitted && (beforeRetry.Class != RecoveryPreparedSnapshot || beforeRetry.SnapshotChecksum != terminalChecksum) {
		t.Fatalf("failed commit should leave the renamed snapshot prepared: %+v", beforeRetry)
	}

	osWriteJournal = write
	if err := o.Run(ctx); err != nil {
		t.Fatalf("retry completion: %v", err)
	}
	if o.storageHeld || o.campaign.Status != StatusCompleted || o.campaign.CompletedTasks != 1 || len(exec.ran) != 1 {
		t.Fatalf("retried campaign status = %s, tasks = %d, acceptance calls = %d, hold = %t", o.campaign.Status, o.campaign.CompletedTasks, len(exec.ran), o.storageHeld)
	}
	requireEvents(0, 1)
	report := inspectCampaignRecovery(dir, o.campaign.ID)
	data, err := json.MarshalIndent(o.campaign, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if report.Class != RecoveryCommittedMatch || report.LastCommittedChecksum != checksumBytes(data) {
		t.Fatalf("retried snapshot lacks matching journal commit: %+v", report)
	}
}
