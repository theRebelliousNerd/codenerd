package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"codenerd/internal/prompt"
	"github.com/stretchr/testify/require"
)

func TestBuildPromptCorpus_UsesLiteralDestination(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not permit ? in filenames")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "workspace?literal", "corpus.db")
	atom := prompt.NewPromptAtom("fixture/core", prompt.CategoryIdentity, "Readable fixture.")
	buildErr := buildPromptCorpus(t.Context(), path, nil, []*prompt.PromptAtom{atom}, true)
	_, err := os.Stat(filepath.Join(dir, "workspace"))
	if !os.IsNotExist(err) {
		t.Errorf("build touched a sibling SQLite filename: %v", err)
	}
	require.NoError(t, buildErr)
	require.FileExists(t, path)
}
