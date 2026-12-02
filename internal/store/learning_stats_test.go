package store

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// GetStats ran two QueryRow.Scan calls, a Query and a rows.Scan with every
// error dropped. A shard whose learnings table was missing or unreadable
// reported total_learnings 0, avg_confidence 0 and an empty by_predicate map —
// exactly what a healthy shard that has learned nothing reports. "Nothing
// learned yet" and "the learning store is broken" are opposite conclusions.

func TestLearningStore_ReadEmptyShardDoesNotMaterializeDatabase(t *testing.T) {
	dir := t.TempDir()
	ls, err := NewLearningStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ls.Close() })

	checkEmpty := func(ls *LearningStore) {
		t.Helper()
		if learnings, err := ls.Load("CoDeR"); err != nil || learnings != nil {
			t.Fatalf("empty Load = %v, %v", learnings, err)
		}
		if learnings, err := ls.LoadByPredicate("coder", "approach_learned"); err != nil || learnings != nil {
			t.Fatalf("empty LoadByPredicate = %v, %v", learnings, err)
		}
		want := map[string]any{
			"total_learnings": int64(0),
			"avg_confidence":  float64(0),
			"by_predicate":    map[string]int64{},
		}
		if stats, err := ls.GetStats("coder"); err != nil || !reflect.DeepEqual(stats, want) {
			t.Fatalf("empty GetStats = %#v, %v; want %#v", stats, err, want)
		}
	}
	checkEmpty(ls)
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("reads changed the empty shard directory: %v, %v", entries, err)
	}

	// Create the same shard through the writer, then reopen a persisted empty DB.
	if err := ls.Save("coder", "approach_learned", []any{"pattern"}, "test"); err != nil {
		t.Fatal(err)
	}
	if learnings, err := ls.LoadByPredicate("coder", "approach_learned"); err != nil || len(learnings) != 1 {
		t.Fatalf("saved LoadByPredicate = %v, %v", learnings, err)
	}
	db, err := ls.getDB("coder")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM learnings"); err != nil {
		t.Fatal(err)
	}
	if err := ls.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewLearningStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	checkEmpty(reopened)
}

func TestLearningStore_ReadsReportUnavailableShard(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shards")
	ls, err := NewLearningStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ls.Close() })
	if err := os.WriteFile(filepath.Join(dir, "corrupt_learnings.db"), []byte("not a database"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "directory_learnings.db"), 0700); err != nil {
		t.Fatal(err)
	}
	checkError := func(shard string) {
		t.Helper()
		if result, err := ls.Load(shard); err == nil || result != nil {
			t.Errorf("Load(%q) = %v, %v", shard, result, err)
		}
		if result, err := ls.LoadByPredicate(shard, "approach_learned"); err == nil || result != nil {
			t.Errorf("LoadByPredicate(%q) = %v, %v", shard, result, err)
		}
		if result, err := ls.GetStats(shard); err == nil || result != nil {
			t.Errorf("GetStats(%q) = %v, %v", shard, result, err)
		}
	}
	checkError("corrupt")
	checkError("directory")
	checkError("../invalid")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	checkError("missing-directory")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := ls.Close(); err != nil {
		t.Fatal(err)
	}
	checkError("never-created")
}

func TestLearningStore_GetStats_ReportsRealCounts(t *testing.T) {
	ls, err := NewLearningStore(t.TempDir())
	if err != nil {
		t.Fatalf("new learning store: %v", err)
	}
	defer ls.Close()

	if err := ls.Save("coder", "approach_learned", []any{"hypothetical", "content"}, "dream_state"); err != nil {
		t.Fatalf("save: %v", err)
	}

	if err := ls.Save("coder", "approach_learned", []any{"other"}, "dream_state"); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := ls.Save("coder", "correction_pattern", []any{"verify"}, "dream_state"); err != nil {
		t.Fatalf("save: %v", err)
	}
	db, err := ls.getDB("coder")
	if err != nil {
		t.Fatal(err)
	}
	// SQL AVG skips NULL confidence. The record still belongs in both counts.
	if _, err := db.Exec(`UPDATE learnings SET confidence = 0.5 WHERE fact_predicate = 'approach_learned';
		UPDATE learnings SET confidence = NULL WHERE fact_predicate = 'correction_pattern'`); err != nil {
		t.Fatal(err)
	}

	want := map[string]any{
		"total_learnings": int64(3),
		"avg_confidence":  0.5,
		"by_predicate":    map[string]int64{"approach_learned": 2, "correction_pattern": 1},
	}
	if stats, err := ls.GetStats("coder"); err != nil || !reflect.DeepEqual(stats, want) {
		t.Fatalf("GetStats = %#v, %v; want %#v", stats, err, want)
	}
}

func TestLearningStore_GetStats_BrokenTableIsReported(t *testing.T) {
	ls, err := NewLearningStore(t.TempDir())
	if err != nil {
		t.Fatalf("new learning store: %v", err)
	}
	defer ls.Close()

	db, err := ls.getDB("coder")
	if err != nil {
		t.Fatalf("getDB: %v", err)
	}
	if _, err := db.Exec("DROP TABLE learnings"); err != nil {
		t.Fatalf("drop table: %v", err)
	}

	stats, err := ls.GetStats("coder")
	if err == nil {
		t.Fatalf("a shard with no learnings table reported clean stats: %v", stats)
	}
	if !strings.Contains(err.Error(), "coder") {
		t.Errorf("error should name the shard, got: %v", err)
	}

	// A malformed row must not be confused with the empty join result.
	if _, err := db.Exec(`CREATE TABLE learnings (fact_predicate TEXT, confidence REAL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO learnings VALUES (NULL, 1.0)`); err != nil {
		t.Fatal(err)
	}
	if stats, err := ls.GetStats("coder"); stats != nil || err == nil || !strings.Contains(err.Error(), "coder") {
		t.Fatalf("malformed predicate reported clean stats: %v, %v", stats, err)
	}

}
