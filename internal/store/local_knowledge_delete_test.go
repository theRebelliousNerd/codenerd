package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestDeleteKnowledgeAtoms(t *testing.T) {
	tests := []struct {
		name        string
		del         func(s *LocalStore) (int64, error)
		wantDeleted int64
		wantLeft    []string
	}{
		{
			name: "exact concepts",
			del: func(s *LocalStore) (int64, error) {
				return s.DeleteKnowledgeAtomsByConcept("strategic/vision", "strategic/pattern")
			},
			wantDeleted: 3,
			wantLeft:    []string{"strategic/source/README.md", "strategic/visionary", "doc/a.md/x"},
		},
		{
			name:        "literal prefix",
			del:         func(s *LocalStore) (int64, error) { return s.DeleteKnowledgeAtomsByPrefix("strategic/source/") },
			wantDeleted: 1,
			wantLeft:    []string{"strategic/vision", "strategic/vision", "strategic/pattern", "strategic/visionary", "doc/a.md/x"},
		},
		{
			name:        "underscore in a prefix is not a wildcard",
			del:         func(s *LocalStore) (int64, error) { return s.DeleteKnowledgeAtomsByPrefix("doc_") },
			wantDeleted: 0,
			wantLeft:    []string{"strategic/vision", "strategic/vision", "strategic/pattern", "strategic/source/README.md", "strategic/visionary", "doc/a.md/x"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := NewLocalStore(filepath.Join(t.TempDir(), "knowledge.db"))
			if err != nil {
				t.Fatalf("NewLocalStore: %v", err)
			}
			t.Cleanup(func() { _ = s.Close() })
			s.SetEmbeddingEngine(&MockEmbeddingEngine{})
			ctx := context.Background()
			for _, atom := range []struct{ concept, content string }{
				{"strategic/vision", "old vision"},
				{"strategic/vision", "old vision"},
				{"strategic/pattern", "a pattern"},
				{"strategic/source/README.md", "readme body"},
				{"strategic/visionary", "unrelated concept sharing a prefix"},
				{"doc/a.md/x", "doc atom"},
			} {
				if err := s.StoreKnowledgeAtomWithEmbedding(ctx, atom.concept, atom.content, 1, "test"); err != nil {
					t.Fatalf("store %s: %v", atom.concept, err)
				}
			}

			deleted, err := tt.del(s)
			if err != nil {
				t.Fatalf("delete: %v", err)
			}
			if deleted != tt.wantDeleted {
				t.Fatalf("deleted = %d, want %d", deleted, tt.wantDeleted)
			}
			atoms, err := s.GetAllKnowledgeAtoms()
			if err != nil {
				t.Fatalf("GetAllKnowledgeAtoms: %v", err)
			}
			left := map[string]int{}
			for _, atom := range atoms {
				left[atom.Concept]++
			}
			want := map[string]int{}
			for _, concept := range tt.wantLeft {
				want[concept]++
			}
			if len(left) != len(want) {
				t.Fatalf("left = %v, want %v", left, want)
			}
			for concept, n := range want {
				if left[concept] != n {
					t.Fatalf("left = %v, want %v", left, want)
				}
			}

			var vectors int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM vectors WHERE json_extract(metadata, '$.content_type') = 'knowledge_atom'`).Scan(&vectors); err != nil {
				t.Fatalf("count vectors: %v", err)
			}
			if vectors != len(tt.wantLeft) {
				t.Fatalf("knowledge-atom vectors = %d, want %d (one per remaining atom)", vectors, len(tt.wantLeft))
			}
		})
	}
}

func TestDeleteKnowledgeAtomsByPrefix_RefusesEmptyPrefix(t *testing.T) {
	s, err := NewLocalStore(filepath.Join(t.TempDir(), "knowledge.db"))
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.DeleteKnowledgeAtomsByPrefix(""); err == nil {
		t.Fatal("an empty prefix would empty the table; want an error")
	}
}

func TestDeleteKnowledgeAtomsByIDPreservesSameLabelAndLegacyVector(t *testing.T) {
	s := newTestStore(t)
	const concept, text = "web/shared", "same document"
	for range 2 {
		if err := s.StoreKnowledgeAtom(concept, text, 0.8, "web"); err != nil {
			t.Fatal(err)
		}
	}
	var target, sibling int64
	if err := s.db.QueryRow("SELECT MIN(id), MAX(id) FROM knowledge_atoms WHERE concept=?", concept).Scan(&target, &sibling); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO vectors(content,metadata) VALUES (?,json_object('concept',?,'content_type','knowledge_atom'))`, text, concept); err != nil {
		t.Fatal(err)
	}
	generation, err := s.KnowledgeGeneration()
	if err != nil {
		t.Fatal(err)
	}
	// Exact-ID embeddings may land after measurement. They still belong
	// to the row removed by the prune, and are not a distinct generation.
	for _, id := range []int64{target, sibling} {
		if _, err := s.db.Exec(`INSERT INTO vectors(content,metadata) VALUES (?,json_object('concept',?,'content_type','knowledge_atom','knowledge_atom_id',?))`, text, concept, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.StoreKnowledgeAtom(concept, "after measurement", 0.8, "web"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.DeleteKnowledgeAtomsByIDThrough(generation, target, sibling+1); err != nil || n != 1 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	rows, err := s.GetKnowledgeAtomsByPrefix(concept)
	if err != nil || len(rows) != 2 {
		t.Fatalf("held rows = %+v, %v", rows, err)
	}
	var removed, kept int
	if err := s.db.QueryRow(`SELECT COUNT(CASE WHEN json_extract(metadata,'$.knowledge_atom_id')=? THEN 1 END),
		COUNT(CASE WHEN json_extract(metadata,'$.knowledge_atom_id')=? OR json_extract(metadata,'$.knowledge_atom_id') IS NULL THEN 1 END)
		FROM vectors`, target, sibling).Scan(&removed, &kept); err != nil || removed != 0 || kept != 2 {
		t.Fatalf("owned vector count=%d, preserved vector count=%d, %v", removed, kept, err)
	}
}
