package corpusoutput

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPublishCreatesAFirstDestinationAndCleansItsStage(t *testing.T) {
	dir := t.TempDir()
	destination := filepath.Join(dir, "corpus.db")
	var stageDir string
	err := Publish(t.Context(), destination, func(stage string) error {
		stageDir = filepath.Dir(stage)
		return os.WriteFile(stage, []byte("candidate"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(destination); err != nil || string(data) != "candidate" {
		t.Fatalf("first destination = %q, %v", data, err)
	}
	if _, err := os.Stat(stageDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging directory survived: %v", err)
	}
}

func TestPublishCannotOverwriteADestinationCreatedDuringPreparation(t *testing.T) {
	dir := t.TempDir()
	destination := filepath.Join(dir, "corpus.db")
	var stageDir string
	err := Publish(t.Context(), destination, func(stage string) error {
		stageDir = filepath.Dir(stage)
		if err := os.WriteFile(stage, []byte("candidate"), 0o600); err != nil {
			return err
		}
		return os.WriteFile(destination, []byte("concurrent creation"), 0o600)
	})
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("publish error = %v, want existing destination", err)
	}
	if got, err := os.ReadFile(destination); err != nil || string(got) != "concurrent creation" {
		t.Fatalf("destination = %q, %v", got, err)
	}
	if _, err := os.Stat(stageDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private stage remained after a failed create: %v", err)
	}
}
