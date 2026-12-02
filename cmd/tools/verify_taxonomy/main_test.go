package main

import (
	"bytes"
	"strings"
	"testing"

	"codenerd/internal/features"
	"codenerd/internal/perception"
)

func TestRealTaxonomySweep(t *testing.T) {
	var output bytes.Buffer
	if code := verify(&output, false, perception.DebugTaxonomy); code != 0 || !strings.Contains(output.String(), "5/5 scenarios passed") {
		t.Fatalf("taxonomy sweep exited %d: %s", code, output.String())
	}
}

func TestTaxonomyMismatchFailsTheCommand(t *testing.T) {
	var output bytes.Buffer
	classify := func(s string) (string, string, float64, string) {
		if s == "review this code" {
			return "/unknown", "", 0, ""
		}
		return perception.DebugTaxonomy(s)
	}
	if code := verify(&output, false, classify); code != 1 || !strings.Contains(output.String(), "4/5 scenarios passed") {
		t.Fatalf("failed sweep exited %d: %s", code, output.String())
	}
}

func TestTaxonomyFastReportsASkip(t *testing.T) {
	for _, value := range []string{"1", "true"} {
		t.Setenv("CODENERD_TAXONOMY_FAST", value)
		var out bytes.Buffer
		code := verify(&out, features.IsTaxonomyFastEnabled(), func(string) (string, string, float64, string) {
			t.Fatal("fast mode invoked classifier")
			return "", "", 0, ""
		})
		if code != 77 || !strings.Contains(out.String(), "SKIPPED") || strings.Contains(out.String(), "VERIFICATION COMPLETE") {
			t.Fatalf("skip status %d: %s", code, out.String())
		}
	}
}
