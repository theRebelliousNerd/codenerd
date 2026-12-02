package main

import (
	"strings"
	"testing"

	"codenerd/internal/knowledge"
	"codenerd/internal/system"
)

func TestPrintKnowledgeRefreshShowsFailureWithoutClaimingFreshness(t *testing.T) {
	var output strings.Builder
	printKnowledgeRefresh(&output, system.KnowledgeRefreshReport{Outcomes: []knowledge.Outcome{{
		Source: "web", Subject: "ordinary topic", Status: knowledge.StatusFailed, Detail: "provider failed",
	}}})
	got := output.String()
	if !strings.Contains(got, "refreshed 0 subject(s)") || !strings.Contains(got, "provider failed") || strings.Contains(got, "knowledge is current") {
		t.Fatalf("bad refresh output: %q", got)
	}
}
