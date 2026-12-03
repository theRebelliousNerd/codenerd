package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codenerd/internal/types"
)

func TestSnapshotMangleWriterPreservesDestinationOnOutOfRangeTime(t *testing.T) {
	target := filepath.Join(t.TempDir(), "observed.mg")
	const previous = "observed(1).\n"
	if err := os.WriteFile(target, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	facts := []types.Fact{
		{Predicate: "observed", Args: []any{time.Unix(0, 1)}},
		{Predicate: "observed", Args: []any{time.Time{}}},
	}
	err := writeFactsAsMangle(target, "fixture", facts)
	if err == nil || !strings.Contains(err.Error(), "observed") {
		t.Errorf("wanted an error for the invalid observed fact, got %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != previous {
		t.Fatalf("existing output changed: %q, %v", got, err)
	}
}
