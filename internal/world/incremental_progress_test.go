package world

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIncrementalProgressCountsOnlyFilesInThePlan(t *testing.T) {
	root := t.TempDir()
	write := func(name string) error {
		return os.WriteFile(filepath.Join(root, name), []byte("workspace data"), 0o600)
	}
	if err := write("first.txt"); err != nil {
		t.Fatal(err)
	}
	var planned []ScanProgress
	scanner := NewScanner()
	result, err := scanner.ScanWorkspaceIncremental(t.Context(), root, nil, IncrementalOptions{
		OnProgress: func(progress ScanProgress) {
			if progress.Phase == "Indexing planned files" {
				planned = append(planned, progress)
			}
		},
		fullScan: fullScanOptions{
			walk: func(path string, visit filepath.WalkFunc) error {
				if err := write("added.txt"); err != nil {
					return err
				}
				return filepath.Walk(path, visit)
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.FileCount != 2 || len(planned) != 2 || planned[0].Total != 1 || planned[0].Completed != 0 ||
		planned[1].Total != 1 || planned[1].Completed != 1 ||
		planned[1].TotalBytes != int64(len("workspace data")) || planned[1].CompletedBytes != planned[1].TotalBytes {
		t.Fatalf("scanned %d files, progress %+v, want one planned completion", result.FileCount, planned)
	}
}
