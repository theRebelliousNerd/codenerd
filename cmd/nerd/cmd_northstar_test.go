package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/northstar"
)

func TestNorthstarSync_ReportsRepairedAndPendingExports(t *testing.T) {
	before := workspace
	workspace = t.TempDir()
	t.Cleanup(func() { workspace = before })
	dir := northstarNerdDir()
	vision := &northstar.Vision{Mission: "Keep the generated projection current"}
	if _, err := northstar.WriteVisionJSON(dir, vision); err != nil {
		t.Fatal(err)
	}
	sync := func() (string, error) {
		return captureStdout(t, func() error { return northstarSyncCmd.RunE(northstarSyncCmd, nil) })
	}
	if out, err := sync(); err != nil || !strings.Contains(out, "Imported") {
		t.Fatalf("initial sync: %q, %v", out, err)
	}
	path := filepath.Join(dir, northstar.VisionMangleFileName)
	if err := os.WriteFile(path, []byte("# outdated export\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if out, err := sync(); err != nil || !strings.Contains(out, "Repaired") || strings.Contains(out, "Already in sync") {
		t.Fatalf("repair result: %q, %v", out, err)
	}
	if out, err := sync(); err != nil || !strings.Contains(out, "Already in sync") {
		t.Fatalf("clean no-op: %q, %v", out, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := sync(); err == nil || !strings.Contains(err.Error(), "projection pending") || strings.Contains(out, "Already in sync") {
		t.Fatalf("blocked repair: %q, %v", out, err)
	}
}
