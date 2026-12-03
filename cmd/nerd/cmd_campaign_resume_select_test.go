package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codenerd/internal/campaign"
	"codenerd/internal/core"
	"codenerd/internal/tactile"
)

func resumeSelectFixture(id string, status campaign.CampaignStatus, age time.Duration, blockReason string) *campaign.Campaign {
	return &campaign.Campaign{
		ID:          id,
		Title:       id,
		Status:      status,
		BlockReason: blockReason,
		UpdatedAt:   time.Now().Add(age),
	}
}

func assertSelectID(t *testing.T, cands []*campaign.Campaign, retry bool, filter, want string) {
	t.Helper()
	got := selectResumeCampaign(cands, retry, filter)
	if want == "" && got != nil {
		t.Fatalf("want nil, got %s", got.ID)
	}
	if want != "" && got == nil {
		t.Fatalf("want %s, got nil", want)
	}
	if want != "" && got.ID != want {
		t.Errorf("got %s, want %s", got.ID, want)
	}
}

func TestSelectResumePreference(t *testing.T) {
	cands := []*campaign.Campaign{
		resumeSelectFixture("failed", campaign.StatusFailed, -3*time.Hour, "/all_tasks_blocked"),
		resumeSelectFixture("active", campaign.StatusActive, -2*time.Hour, ""),
		resumeSelectFixture("paused", campaign.StatusPaused, -1*time.Hour, ""),
	}
	assertSelectID(t, cands, false, "", "paused")
}

func TestSelectResumeActiveBeatsBlocked(t *testing.T) {
	cands := []*campaign.Campaign{
		resumeSelectFixture("blocked", campaign.StatusFailed, -1*time.Hour, "/all_tasks_blocked"),
		resumeSelectFixture("active", campaign.StatusActive, -2*time.Hour, ""),
	}
	assertSelectID(t, cands, false, "", "active")
}

func TestSelectResumeNewestWins(t *testing.T) {
	oldPaused := []*campaign.Campaign{
		resumeSelectFixture("p-old", campaign.StatusPaused, -5*time.Hour, ""),
		resumeSelectFixture("p-new", campaign.StatusPaused, -1*time.Hour, ""),
	}
	assertSelectID(t, oldPaused, false, "", "p-new")
	oldBlocked := []*campaign.Campaign{
		resumeSelectFixture("b-old", campaign.StatusFailed, -5*time.Hour, "/all_tasks_blocked"),
		resumeSelectFixture("b-new", campaign.StatusFailed, -1*time.Hour, "/other"),
	}
	assertSelectID(t, oldBlocked, false, "", "b-new")
}

func TestSelectResumeRetryFailed(t *testing.T) {
	plain := []*campaign.Campaign{
		resumeSelectFixture("plain", campaign.StatusFailed, -1*time.Hour, ""),
	}
	assertSelectID(t, plain, false, "", "")
	assertSelectID(t, plain, true, "", "plain")
}

func TestSelectResumeIDFilterBeatsPreference(t *testing.T) {
	cands := []*campaign.Campaign{
		resumeSelectFixture("campaign_aaa", campaign.StatusPaused, -1*time.Hour, ""),
		resumeSelectFixture("campaign_bbb", campaign.StatusFailed, -3*time.Hour, "/all_tasks_blocked"),
	}
	assertSelectID(t, cands, false, "bbb", "campaign_bbb")
	assertSelectID(t, cands, false, "BBB", "campaign_bbb")
	assertSelectID(t, cands, false, "zzz", "")
}

func TestSelectResumeEmpty(t *testing.T) {
	assertSelectID(t, nil, false, "", "")
	assertSelectID(t, nil, true, "", "")
	done := []*campaign.Campaign{
		resumeSelectFixture("done", campaign.StatusCompleted, -1*time.Hour, ""),
	}
	assertSelectID(t, done, true, "", "")
}

func TestRunCampaignResumeCallsPrepareResume(t *testing.T) {
	if !resumeCallSet(t)["PrepareResume"] {
		t.Errorf("runCampaignResume must call PrepareResume")
	}
}

// The CLI is not a second snapshot writer: it admits through the one door and
// never sets or writes a campaign itself. Its early status write once left a
// snapshot the journal never recorded whenever Cortex boot then failed.
func TestRunCampaignResumeAdmitsThroughTheSingleDoor(t *testing.T) {
	got := resumeCallSet(t)
	if !got["ResumeCampaign"] {
		t.Error("runCampaignResume must admit through ResumeCampaign")
	}
	for _, banned := range []string{"SetCampaign", "WriteFile", "Rename", "writeCampaignJSON"} {
		if got[banned] {
			t.Errorf("runCampaignResume must not call %s: only the owning orchestrator publishes", banned)
		}
	}
}

// A death inside the snapshot-replacement fallback leaves a journal and the
// moved-aside/temp snapshot but no <id>.json. Discovery must still name the
// campaign so admission can classify and restore it.
func TestLoadResumeCandidates_FindsCampaignWhoseSnapshotIsMidReplacement(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, c *campaign.Campaign) {
		t.Helper()
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("campaign_whole.json", resumeSelectFixture("/campaign_whole", campaign.StatusPaused, -time.Hour, ""))
	write("campaign_torn.json.prev-1", resumeSelectFixture("/campaign_torn", campaign.StatusActive, 0, ""))
	if err := os.WriteFile(filepath.Join(dir, "campaign_torn.journal.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A leftover with no journal proves nothing and is not offered.
	write("campaign_stray.json.tmp-1", resumeSelectFixture("/campaign_stray", campaign.StatusActive, 0, ""))

	got, err := loadResumeCandidates(dir)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, c := range got {
		ids[c.ID] = true
	}
	if len(got) != 2 || !ids["/campaign_whole"] || !ids["/campaign_torn"] {
		t.Fatalf("candidates = %v, want whole and torn only", ids)
	}
}

// This exercises the CLI against the real writer's journal up to the point
// where the snapshot rename landed and the owner lost its acknowledgement.
func TestCampaignCommands_CompletionRequiresPublicationEvidence(t *testing.T) {
	root := t.TempDir()
	previousWorkspace := workspace
	workspace = root
	t.Cleanup(func() { workspace = previousWorkspace })
	c := resumeSelectFixture("/campaign_done", campaign.StatusCompleted, 0, "")
	c.Type, c.CreatedAt = campaign.CampaignTypeCustom, c.UpdatedAt
	c.Phases = []campaign.Phase{{
		ID: "/phase_done", CampaignID: c.ID, Name: "phase", Status: campaign.PhaseCompleted,
		Tasks: []campaign.Task{{ID: "/task_done", PhaseID: "/phase_done", Type: campaign.TaskTypeResearch, Status: campaign.TaskCompleted}},
	}}
	c.CompletedTasks, c.TotalTasks = 1, 1
	c.CompletedPhases, c.TotalPhases = 1, 1
	newOrchestrator := func() *campaign.Orchestrator {
		t.Helper()
		kernel, err := core.NewRealKernelWithWorkspace(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		client := &tierClient{}
		orch, err := campaign.NewOrchestrator(campaign.OrchestratorConfig{
			Workspace: root, Kernel: kernel, LLMClient: client, PlanningLLMClient: client,
			VirtualStore: &core.VirtualStore{}, Executor: tactile.NewDirectExecutor(),
			TaskExecutor: &stubCampaignTaskExecutor{},
		})
		if err != nil {
			t.Fatal(err)
		}
		return orch
	}
	orch := newOrchestrator()
	if err := orch.SetCampaign(c); err != nil {
		t.Fatal(err)
	}
	if err := orch.Close(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".nerd", "campaigns")
	journal := filepath.Join(dir, "campaign_done.journal.jsonl")
	snapshot := filepath.Join(dir, "campaign_done.json")
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	assertCommands := func(wantStatus, wantList string) {
		t.Helper()
		var err error
		status := captureOutput(t, func() { err = runCampaignStatus(nil, nil) })
		if err != nil || !strings.Contains(status, wantStatus) {
			t.Fatalf("status = %q, err = %v, want %q", status, err, wantStatus)
		}
		list := captureOutput(t, func() { err = runCampaignList(nil, nil) })
		if err != nil || !strings.Contains(list, wantList) {
			t.Fatalf("list = %q, err = %v, want %q", list, err, wantList)
		}
	}
	choose := func(filter, want string) {
		t.Helper()
		candidates, err := loadResumeCandidates(dir)
		if err != nil {
			t.Fatal(err)
		}
		got := selectCampaignForResume(root, candidates, false, filter)
		if got == nil && want != "" || got != nil && got.ID != want {
			t.Fatalf("resume selection for %q = %v, want %q", filter, got, want)
		}
	}
	originalSnapshot := read(snapshot)
	committedJournal := read(journal)
	lines := bytes.Split(bytes.TrimSuffix(committedJournal, []byte("\n")), []byte("\n"))
	if len(lines) < 2 || !bytes.Contains(lines[len(lines)-1], []byte(campaign.JournalEventSnapshotCommitted)) {
		t.Fatalf("fixture journal does not end in a commit: %s", committedJournal)
	}
	assertCommands("Status: "+string(campaign.StatusCompleted), "✅ "+c.Title)
	choose("done", "")

	// Acknowledgement belongs to the generation that was read.
	otherBytes := append(bytes.Clone(originalSnapshot), '\n')
	if confirmed, _ := campaign.InspectCampaignCompletion(root, filepath.Base(snapshot), c.ID, otherBytes); confirmed {
		t.Fatal("completion evidence was attributed to different displayed bytes")
	}

	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	assertCommands("Status: "+string(campaign.StatusCompleted), "✅ "+c.Title)
	choose("done", "")

	preparedJournal := append(bytes.Join(lines[:len(lines)-1], []byte("\n")), '\n')
	write(journal, preparedJournal)
	assertCommands("Status: completion not confirmed", "⚠️ "+c.Title)
	choose("", c.ID)
	choose("DONE", c.ID)
	choose("other", "")
	if !bytes.Equal(read(journal), preparedJournal) || !bytes.Equal(read(snapshot), originalSnapshot) {
		t.Fatal("status, list or discovery rewrote recovery evidence")
	}

	// A newer prepared completion must not jump an ordinary paused campaign.
	paused := resumeSelectFixture("/campaign_paused", campaign.StatusPaused, -time.Hour, "")
	raw, err := json.Marshal(paused)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "campaign_paused.json"), raw)
	choose("", paused.ID)
	choose("done", c.ID)

	// With the explicit ID selected, the existing admission door takes
	// ownership, uses the normal policy, and commits a fresh generation.
	resumer := newOrchestrator()
	defer func() { _ = resumer.Close() }()
	report, err := resumer.ResumeCampaign(c.ID, campaign.AdmissionPolicy{})
	if err != nil || report == nil || report.Provenance != campaign.ProvenanceReconciledPublication {
		t.Fatalf("recovery = %+v, err = %v", report, err)
	}
	if resumer.GetCampaign().Status != campaign.StatusCompleted {
		t.Fatalf("admission changed terminal status: %s", resumer.GetCampaign().Status)
	}
	assertCommands("Status: "+string(campaign.StatusCompleted), "✅ "+c.Title)
	choose("done", "")
}
