package chat

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"codenerd/internal/campaign"
)

func TestCampaignListShowsFullStoredIDsAndProgress(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".nerd", "campaigns")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	records := []struct {
		id, progress     string
		completed, total int
	}{
		{"/first-abcdefgh", "task total unavailable", 2, 0},
		{"/second-abcdefgh", "50%", 2, 4},
		{"/éabcdefg", "no tasks recorded", 0, 0},
		{"/x", "task total unavailable", 2, -1},
	}
	m := NewTestModel(WithWorkspace(root))
	for i, record := range records {
		c := campaign.Campaign{
			ID: record.id, Title: "Stored", Status: campaign.StatusPaused,
			CompletedTasks: record.completed, TotalTasks: record.total,
		}
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("record-%d.json", i)), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	list, _ := m.handleCommand("/campaign list")
	result := list.(Model)
	output := result.history[len(result.history)-1].Content
	if !utf8.ValidString(output) {
		t.Error("stored campaign list contains invalid UTF-8")
	}
	for _, record := range records {
		want := fmt.Sprintf("| %s | Stored | %s | %s | %d/%d |",
			record.id, campaign.StatusPaused, record.progress, record.completed, record.total)
		if !strings.Contains(output, want) {
			t.Errorf("expected row %q in:\n%s", want, output)
		}
	}
}

func TestCampaignChatProgressUsesRecordedTaskCounts(t *testing.T) {
	tests := []struct {
		name             string
		completed, total int
		label, rounded   string
		fill, empty      int
	}{
		{"empty", 0, 0, "no tasks recorded", "no tasks recorded", 0, 0},
		{"missing total", 2, 0, "task total unavailable", "task total unavailable", 0, 0},
		{"valid total", 2, 4, "50.0%", "50%", 10, 10},
		{"over total", 5, 4, "125.0%", "125%", 20, 0},
		{"negative completed", -1, 4, "-25.0%", "-25%", 0, 20},
		{"huge completed", math.MaxInt, 1, fmt.Sprintf("%.1f%%", float64(math.MaxInt)*100), fmt.Sprintf("%.0f%%", float64(math.MaxInt)*100), 20, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewTestModel(WithWorkspace(t.TempDir()), WithSize(180, 40))
			m.activeCampaign = &campaign.Campaign{
				ID: "/c", Title: "Active", Status: campaign.StatusActive,
				CompletedTasks: tt.completed, TotalTasks: tt.total,
			}
			m.showCampaignPanel = true
			counts := fmt.Sprintf("%d/%d", tt.completed, tt.total)

			for _, command := range []string{"/campaign status", "/campaign list"} {
				updated, _ := m.handleCommand(command)
				result := updated.(Model)
				output := result.history[len(result.history)-1].Content
				if !strings.Contains(output, tt.label) || !strings.Contains(output, counts) {
					t.Errorf("%s missing %q or %q:\n%s", command, tt.label, counts, output)
				}
			}

			view := ansi.Strip(m.View())
			bar := ""
			if tt.total > 0 {
				bar = "[" + strings.Repeat("#", tt.fill) + strings.Repeat(".", tt.empty) + "] "
			}
			if !strings.Contains(view, "| "+bar+tt.rounded) || !strings.Contains(view, "| Tasks: "+counts) ||
				!strings.Contains(view, "Campaign: "+tt.rounded) {
				t.Errorf("chat panel or footer missing progress %q and counts %q:\n%s", bar+tt.rounded, counts, view)
			}
		})
	}
}

// The campaign page receives live updates even when the previous snapshot had
// the same apparent percentage. Check that the raw counts invalidate its cache.
func TestCampaignPageReflectsLiveTaskTotals(t *testing.T) {
	m := NewTestModel(WithWorkspace(t.TempDir()), WithSize(120, 40))
	m.campaignPage = InitChat(Config{}).campaignPage
	m.campaignPage.SetSize(120, 40)
	m.activeCampaign = &campaign.Campaign{ID: "/active", Title: "Active", Status: campaign.StatusActive}
	m.viewMode = CampaignPage
	for _, tc := range []struct {
		completed, total int
		label            string
	}{
		{0, 0, "no tasks recorded"},
		{2, 0, "task total unavailable"},
		{2, 1, "200%"},
		{4, 2, "200%"},
	} {
		updated, _ := m.Update(campaignProgressMsg{progress: &campaign.Progress{
			CampaignID: m.activeCampaign.ID, CompletedTasks: tc.completed, TotalTasks: tc.total,
		}})
		m = updated.(Model)
		counts := fmt.Sprintf("Tasks: %d/%d completed", tc.completed, tc.total)
		if view := ansi.Strip(m.View()); !strings.Contains(view, tc.label) || !strings.Contains(view, counts) {
			t.Errorf("campaign page missing %q or %q:\n%s", tc.label, counts, view)
		}
	}
}
