package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestMangleLSPUsesSelectedWorkspace(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.WriteFile(filepath.Join(root, "file.mg"), []byte("p(/a)."), 0600); err != nil {
		t.Fatal(err)
	}
	for _, selected := range []string{"absent", filepath.Join(root, "file.mg")} {
		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		cmd.Flags().String("workspace", selected, "")
		err := runMangleLSP(cmd, nil)
		if err == nil || !strings.Contains(err.Error(), filepath.Base(selected)) {
			t.Fatalf("workspace %q error = %v", selected, err)
		}
	}
}
