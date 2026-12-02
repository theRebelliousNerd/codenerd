package store

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

// A healthy query from engine B was ranked against an unmigrated index of
// engine A when both had the same dimension: the cosine between two spaces
// ranked A's rows first and the merge displaced comparable facts. Semantic
// recall now ranks only rows of the query's space, filtering before each
// shard's top-k, so foreign rows cannot starve a comparable lower-ranked one;
// a query that names no engine is refused.
func TestLearningSemanticRecallRanksOnlyTheQuerysSpace(t *testing.T) {
	ls, err := NewLearningStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	const foreign = 7
	for i := 0; i < foreign; i++ {
		if err := ls.Save("coder", "learned_pattern", []any{fmt.Sprintf("old-space fact %d", i)}, "c"); err != nil {
			t.Fatal(err)
		}
	}
	if err := ls.Save("coder", "learned_pattern", []any{"new-space fact"}, "c"); err != nil {
		t.Fatal(err)
	}
	db, err := ls.getDB("coder")
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureLearningVecTable(db, 2); err != nil {
		t.Skipf("sqlite-vec unavailable: %v", err)
	}
	rows, err := db.Query(`SELECT id, fact_args FROM learnings ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		id   int64
		args string
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.args); err != nil {
			t.Fatal(err)
		}
		all = append(all, r)
	}
	rows.Close()
	var compatibleID int64
	for _, r := range all {
		model, vec := "engine-a", []float32{1, 0} // the old space, aligned with the query
		if strings.Contains(r.args, "new-space") {
			model, vec, compatibleID = "engine-b", []float32{0, 1}, r.id
		}
		if _, err := db.Exec(`UPDATE learnings SET embedding_model_id = ?, embedding_dim = 2, embedding_task = 'RETRIEVAL_DOCUMENT' WHERE id = ?`, model, r.id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO learnings_vec (learning_id, embedding, embedding_model_id, embedding_task, handle_hash)
			SELECT id, ?, embedding_model_id, embedding_task, COALESCE(handle_hash, '') FROM learnings WHERE id = ?`, encodeFloat32Slice(vec), r.id); err != nil {
			t.Fatal(err)
		}
	}

	query := QueryEmbedding{Vector: []float32{1, 0}, ModelID: "engine-b"}
	hits, err := ls.RecallLearningsByEmbeddingContext(t.Context(), query, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].LearningID != compatibleID || hits[0].EmbeddingModelID != "engine-b" {
		t.Fatalf("engine-b query ranked %+v; want only the engine-b row %d (the %d same-dimension engine-a rows are another space)", hits, compatibleID, foreign)
	}

	if _, err := ls.RecallLearningsByEmbeddingContext(t.Context(), QueryEmbedding{Vector: []float32{1, 0}}, 5); err == nil {
		t.Fatal("a query embedding naming no engine was ranked")
	}

	// The old space stays reachable lexically.
	lex, err := ls.RecallLearningsLexicalContext(t.Context(), "old-space fact", 5)
	if err != nil || len(lex) == 0 {
		t.Fatalf("old-space facts lost their lexical path: %v %v", lex, err)
	}
}

func TestLearningSemanticRecallFiltersUndefinedScoresBeforeTopK(t *testing.T) {
	ls, err := NewLearningStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	for _, shard := range []string{"tester", "coder"} {
		for _, predicate := range []string{"undefined_cosine", "first_match", "second_match"} {
			if err := ls.Save(shard, predicate, []any{"fixture"}, "fixture"); err != nil {
				t.Fatal(err)
			}
		}
		db, err := ls.getDB(shard)
		if err != nil {
			t.Fatal(err)
		}
		if err := ensureLearningVecTable(db, 2); err != nil {
			t.Skipf("sqlite-vec unavailable: %v", err)
		}
		if _, err := db.Exec(`UPDATE learnings SET embedding_model_id = 'engine', embedding_dim = 2, embedding_task = ?`, learningDocumentTask()); err != nil {
			t.Fatal(err)
		}
		for _, pred := range []string{"second_match", "first_match", "undefined_cosine"} {
			vec := []float32{1, 0}
			if pred == "undefined_cosine" {
				vec = []float32{0, 0}
			}
			if _, err := db.Exec(`INSERT INTO learnings_vec (learning_id, embedding, embedding_model_id, embedding_task, handle_hash)
				SELECT id, ?, embedding_model_id, embedding_task, COALESCE(handle_hash, '') FROM learnings WHERE fact_predicate = ?`, encodeFloat32Slice(vec), pred); err != nil {
				t.Fatal(err)
			}
		}
	}
	query := QueryEmbedding{Vector: []float32{1, 0}, ModelID: "engine"}
	hits, err := ls.RecallLearningsByEmbeddingContext(t.Context(), query, 1)
	if err != nil || len(hits) != 1 || hits[0].ShardType != "coder" || hits[0].Predicate != "first_match" {
		t.Fatalf("undefined score or tied later row displaced first match: %+v, %v", hits, err)
	}
	hits, err = ls.RecallLearningsByEmbeddingContext(t.Context(), query, 3)
	if err != nil || len(hits) != 3 {
		t.Fatalf("hits = %+v, err = %v", hits, err)
	}
	want := []string{"coder/first_match", "coder/second_match", "tester/first_match"}
	for i, hit := range hits {
		if got := hit.ShardType + "/" + hit.Predicate; got != want[i] || hit.Score != 1 {
			t.Fatalf("rank %d = %s at %v, want %s at 1", i, got, hit.Score, want[i])
		}
	}

	for _, invalid := range [][]float32{{0, 0}, {float32(math.NaN()), 0}, {1, float32(math.Inf(1))}} {
		hits, err := ls.RecallLearningsByEmbeddingContext(t.Context(), QueryEmbedding{Vector: invalid, ModelID: "engine"}, 1)
		if err == nil || len(hits) != 0 {
			t.Fatalf("invalid query %v produced hits: %+v, %v", invalid, hits, err)
		}
		for _, shard := range []string{"coder", "tester"} {
			db, err := ls.getDB(shard)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("DELETE FROM learnings_vec"); err != nil {
				t.Fatal(err)
			}
			vec := []float32{-1, 0} // opposite in the earlier shard
			if shard == "tester" {
				vec = []float32{-0.1, 1} // closer to orthogonal in the later shard
			}
			if _, err := db.Exec(`INSERT INTO learnings_vec (learning_id, embedding, embedding_model_id, embedding_task, handle_hash)
			SELECT id, ?, embedding_model_id, embedding_task, COALESCE(handle_hash, '') FROM learnings WHERE fact_predicate = 'first_match'`, encodeFloat32Slice(vec)); err != nil {
				t.Fatal(err)
			}
		}
		hits, err = ls.RecallLearningsByEmbeddingContext(t.Context(), query, 1)
		if err != nil || len(hits) != 1 || hits[0].ShardType != "tester" || hits[0].Score != 0 {
			t.Fatalf("signed cosine did not order candidates before evidence clamping: %+v, %v", hits, err)
		}
	}

}
