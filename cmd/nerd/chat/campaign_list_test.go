package chat

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/campaign"
)

func TestCampaignListShowsCompletionEvidence(t *testing.T) {
	m, _ := settledRun(t)
	receipt := awaitSettled(t, m.runCampaignOrchestrator())
	if receipt.status != campaign.StatusCompleted || receipt.err != nil {
		t.Fatalf("run receipt = %+v", receipt)
	}
	updated, _ := m.Update(receipt)
	m = updated.(Model)
	dir := filepath.Join(m.workspace, ".nerd", "campaigns")
	journalPath := filepath.Join(dir, "campaign_settled.journal.jsonl")
	journal, err := os.ReadFile(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	finalLine := bytes.LastIndexByte(bytes.TrimSuffix(journal, []byte{'\n'}), '\n')
	if finalLine < 0 {
		t.Fatal("journal is missing the final checkpoint events")
	}
	var final struct {
		EventType string `json:"event_type"`
	}
	if err := json.Unmarshal(journal[finalLine+1:], &final); err != nil || final.EventType != campaign.JournalEventSnapshotCommitted {
		t.Fatalf("final journal record = %s (%v)", journal[finalLine+1:], err)
	}

	check := func(status string) {
		t.Helper()
		shown, cmd := m.handleCommand("/campaign list")
		if cmd != nil {
			t.Fatal("listing unexpectedly scheduled a command")
		}
		if got := lastChatMessage(shown.(Model)); !strings.Contains(got, "| settled receipt | "+status+" | 100% |") {
			t.Fatalf("campaign list does not show %q:\n%s", status, got)
		}
	}

	check(string(campaign.StatusCompleted))
	// Keep the actual terminal snapshot and its request. Remove only the
	// acknowledgment to simulate the state after a failed final append.
	prepared := journal[:finalLine+1]
	if err := os.WriteFile(journalPath, prepared, 0600); err != nil {
		t.Fatal(err)
	}
	check("Completion unconfirmed (" + string(campaign.RecoveryPreparedSnapshot) + ")")
	if after, err := os.ReadFile(journalPath); err != nil || !bytes.Equal(after, prepared) {
		t.Fatalf("listing changed the prepared journal: %v", err)
	}
}

func TestCampaignListKeepsLegacyCompletion(t *testing.T) {
	m := NewTestModel()
	m.workspace = t.TempDir()
	dir := filepath.Join(m.workspace, ".nerd", "campaigns")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	snapshot := []byte(`{"id":"old","title":"Legacy receipt","status":"/completed"}`)
	if err := os.WriteFile(filepath.Join(dir, "old.json"), snapshot, 0600); err != nil {
		t.Fatal(err)
	}
	shown, cmd := m.handleCommand("/campaign list")
	if cmd != nil {
		t.Fatal("listing unexpectedly scheduled a command")
	}
	if got := lastChatMessage(shown.(Model)); !strings.Contains(got, "| old | Legacy receipt | "+string(campaign.StatusCompleted)+" |") {
		t.Fatalf("legacy campaign list:\n%s", got)
	}
}
