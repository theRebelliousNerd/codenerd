package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codenerd/internal/campaign"

	"github.com/spf13/cobra"
)

func TestCampaignCommands_ProgressWithAndWithoutRecordedTaskTotal(t *testing.T) {
	root := t.TempDir()
	previousWorkspace := workspace
	workspace = root
	t.Cleanup(func() { workspace = previousWorkspace })
	dir := filepath.Join(root, ".nerd", "campaigns")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name             string
		completed, total int
		progress, counts string
		bar              string
	}{
		{"empty plan", 0, 0, "no tasks recorded", "0/0", ""},
		{"missing total", 2, 0, "task total unavailable", "2/0", ""},
		{"negative total", 2, -1, "task total unavailable", "2/-1", ""},
		{"recorded total", 2, 4, "50%", "2/4", strings.Repeat("█", 20) + strings.Repeat("░", 20)},
		{"negative completed", -1, 4, "-25%", "-1/4", strings.Repeat("░", 40)},
		{"oversized completed", math.MaxInt, 1, fmt.Sprintf("%.0f%%", float64(math.MaxInt)*100), fmt.Sprintf("%d/1", math.MaxInt), strings.Repeat("█", 40)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := campaign.Campaign{
				ID: "/campaign_progress", Title: "Progress", Status: campaign.StatusPlanning,
				CreatedAt: time.Now(), UpdatedAt: time.Now(),
				CompletedTasks: tt.completed, TotalTasks: tt.total,
			}
			data, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "campaign_progress.json"), data, 0o644); err != nil {
				t.Fatal(err)
			}
			for _, cmd := range []*cobra.Command{campaignStatusCmd, campaignListCmd} {
				var err error
				output := captureOutput(t, func() { err = cmd.RunE(cmd, nil) })
				if err != nil || !strings.Contains(output, tt.progress) ||
					!strings.Contains(output, "Tasks: "+tt.counts) ||
					strings.Contains(output, "NaN%") || strings.Contains(output, "Inf%") {
					t.Errorf("%s output = %q (err %v), want %q and %q", cmd.Name(), output, err, tt.progress, tt.counts)
				}
				want := "Progress: " + tt.progress
				if cmd == campaignStatusCmd && tt.bar != "" {
					want = "Progress: [" + tt.bar + "] " + tt.progress
				}
				if !strings.Contains(output, want) {
					t.Errorf("%s output = %q, want %q", cmd.Name(), output, want)
				}
			}
		})
	}
}
