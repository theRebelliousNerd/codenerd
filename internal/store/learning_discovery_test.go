package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLearningDiscoveryDoesNotCreateUnseenShards(t *testing.T) {
	// The path is deliberately URI-sensitive to exercise reopening an
	// existing database as well as opening with SQLite's no-create mode.
	name := "learning # records"
	if os.PathSeparator != '\\' {
		name += "?archived"
	}
	base := filepath.Join(t.TempDir(), name)
	ls, err := NewLearningStore(base)
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	ctx := t.Context()
	assertEmptyDirectory := func() {
		t.Helper()
		files, err := os.ReadDir(base)
		if err != nil || len(files) != 0 {
			t.Fatalf("learning files = %v, error = %v", files, err)
		}
	}
	if token, err := ls.SourceGeneration(ctx); err != nil || token != "" {
		t.Fatalf("empty learning generation = %q, %v", token, err)
	}
	if hits, err := ls.RecallLearningsLexicalContext(ctx, "fixture", 5); err != nil || len(hits) != 0 {
		t.Fatalf("empty lexical recall = %+v, %v", hits, err)
	}
	q := QueryEmbedding{Vector: []float32{1, 0}, ModelID: "engine"}
	if hits, err := ls.RecallLearningsByEmbeddingContext(ctx, q, 5); err != nil || len(hits) != 0 {
		t.Fatalf("empty semantic recall = %+v, %v", hits, err)
	}
	if _, err := ls.RecallLearningContentContext(ctx, LearningRecallHit{LearningID: 1, ShardType: "coder"}); err == nil {
		t.Fatal("read of missing shard unexpectedly succeeded")
	}
	assertEmptyDirectory()
	if err := ls.Save("custom", "learned_fixture", []any{"fixture example"}, "campaign"); err != nil {
		t.Fatal(err)
	}
	if err := ls.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewLearningStore(base)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if hits, err := reopened.RecallLearningsLexicalContext(ctx, "fixture", 5); err != nil || len(hits) != 1 || hits[0].ShardType != "custom" {
		t.Fatalf("reopened recall = %+v, %v", hits, err)
	}
}

func TestLearningDiscoveryDistinguishesMissingAndFailedDirectoryReads(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "learning")
	ls, err := NewLearningStore(base)
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	if err := ls.Save("opened", "learned_fixture", []any{"fixture"}, "campaign"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(base, filepath.Join(root, "moved")); err != nil {
		t.Skipf("filesystem does not rename a directory containing an open database: %v", err)
	}
	if got, err := ls.listShardTypes(); err != nil || len(got) != 1 || got[0] != "opened" {
		t.Fatalf("missing directory hid already-open shard = %v, %v", got, err)
	}
	if err := os.WriteFile(base, []byte("fixture is not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.RecallLearningsLexicalContext(t.Context(), "fixture", 5); err == nil || !strings.Contains(err.Error(), "list learning shard databases") {
		t.Fatalf("failed directory read looked like no lexical evidence: %v", err)
	}
	if _, err := ls.SourceGeneration(t.Context()); err == nil || !strings.Contains(err.Error(), "list learning shard databases") {
		t.Fatalf("failed directory read supplied a generation token: %v", err)
	}
}
