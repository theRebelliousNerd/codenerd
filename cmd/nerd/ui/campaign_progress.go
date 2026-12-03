package ui

import (
	"fmt"

	"codenerd/internal/campaign"
)

// CampaignTaskCounts selects the count pair from the latest matching snapshot
// when one is available. Stored campaigns use their recorded counts.
func CampaignTaskCounts(c *campaign.Campaign, progress *campaign.Progress) (completed, total int) {
	if progress != nil && progress.CampaignID != "" && progress.CampaignID == c.ID {
		return progress.CompletedTasks, progress.TotalTasks
	}
	return c.CompletedTasks, c.TotalTasks
}

// CampaignTaskProgress describes recorded task counts and returns their raw
// fraction when the total is known. Clamp the fraction only when drawing a bar.
func CampaignTaskProgress(completed, total, decimals int) (label string, fraction float64, known bool) {
	if total > 0 {
		fraction = float64(completed) / float64(total)
		return fmt.Sprintf("%.*f%%", decimals, fraction*100), fraction, true
	}
	if total == 0 && completed == 0 {
		return "no tasks recorded", 0, false
	}
	return "task total unavailable", 0, false
}
