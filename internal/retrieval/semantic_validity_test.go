package retrieval

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/embedding"
)

type vectorFixtureEmbedder struct {
	query      []float32
	files      map[string][]float32
	batchCalls int
}

func (e *vectorFixtureEmbedder) Name() string { return "vector-fixture" }
func (e *vectorFixtureEmbedder) Embed(context.Context, string) ([]float32, error) {
	return e.query, nil
}
func (e *vectorFixtureEmbedder) EmbedBatch(_ context.Context, texts []string) ([][]float32, error) {
	e.batchCalls++
	result := make([][]float32, len(texts))
	for i, text := range texts {
		result[i] = e.files[text]
	}
	return result, nil
}

func TestSemanticVectors_RejectInvalidQueryBeforeCorpusWork(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.go", []byte("package a\n"))
	for _, tc := range []struct {
		name  string
		query []float32
		want  string
	}{
		{"empty", nil, "empty vector"},
		{"zero", []float32{0, 0}, "unusable vector"},
		{"nan", []float32{float32(math.NaN()), 1}, "unusable vector"},
		{"infinity", []float32{float32(math.Inf(-1)), 1}, "unusable vector"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := &vectorFixtureEmbedder{query: tc.query}
			s := NewEmbeddingSemanticSearcher(engine, dir, nil)
			result, err := s.SimilarFiles(context.Background(), "query", 1)
			if err == nil || !strings.Contains(err.Error(), tc.want) || engine.batchCalls != 0 || result.Eligible != 0 {
				t.Fatalf("query %v: result %+v, error %v, %d batch calls", tc.query, result, err, engine.batchCalls)
			}
		})
	}
}

func TestSemanticVectors_KeepUsableBatchMembers(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.go", []byte("package a\n"))
	writeFile(t, dir, "b.go", []byte("package b\n"))
	writeFile(t, dir, "c.go", []byte("package c\n"))
	writeFile(t, dir, "d.go", []byte("package d\n"))
	engine := &vectorFixtureEmbedder{
		query: []float32{1, 0},
		files: map[string][]float32{
			"package a\n": {0, 0},
			"package b\n": {-1, 0},
			"package c\n": {1, float32(math.Inf(1))},
			"package d\n": {1},
		},
	}
	ctx := context.Background()
	s := NewEmbeddingSemanticSearcher(engine, dir, nil)
	report, err := s.Warm(ctx)
	if err == nil || !strings.Contains(err.Error(), "2 file vectors were unusable") || report.Covered != 2 || report.Eligible != 4 {
		t.Fatalf("warm = %+v, %v", report, err)
	}
	result, err := s.SimilarFiles(ctx, "query", 1)
	if err != nil || len(result.Matches) != 1 || result.Matches[0].Score != -1 || result.Covered != 1 ||
		!strings.Contains(result.Incomplete, "2 file vectors were unusable") ||
		!strings.Contains(result.Incomplete, "1 vectors did not match the query's dimension") {
		t.Fatalf("search = %+v, %v", result, err)
	}
	// Invalid live results are retried on the next pass.
	engine.files["package a\n"] = []float32{1, 0}
	engine.files["package c\n"] = []float32{-1, 1}
	if report, err := s.Warm(ctx); err != nil || report.Covered != 4 || report.Embedded != 2 {
		t.Fatalf("repaired warm = %+v, %v", report, err)
	}
}

func semanticRankFixture(size int) map[string][]float32 {
	vectors := make(map[string][]float32, size)
	for i := range size {
		vectors[fmt.Sprintf("file%06d", i)] = []float32{-1, float32(i % 17)}
	}
	return vectors
}

func TestSemanticRanking_BoundedPrefixMatchesFullSort(t *testing.T) {
	query := []float32{1, 0}
	vectors := semanticRankFixture(128)
	all, covered, _ := rankSemanticFiles(query, vectors, len(vectors), 0, nil)
	for _, limit := range []int{1, 10, 32, 33, 128, 129} {
		got, gotCovered, _ := rankSemanticFiles(query, vectors, limit, 0, nil)
		if gotCovered != covered || !slices.Equal(got, all[:min(limit, len(all))]) {
			t.Fatalf("limit %d: coverage %d/%d, results %v", limit, gotCovered, covered, got)
		}
	}
}

func BenchmarkSemanticRanking(b *testing.B) {
	query := []float32{1, 0}
	vectors := semanticRankFixture(10000)
	b.Run("FullSort", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			matches := make([]SemanticMatch, 0, len(vectors))
			for path, vec := range vectors {
				score, err := embedding.CosineSimilarity(query, vec)
				if err != nil {
					b.Fatal(err)
				}
				matches = append(matches, SemanticMatch{FilePath: path, Score: score})
			}
			slices.SortFunc(matches, compareSemanticMatches)
		}
	})
	b.Run("Limit10", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rankSemanticFiles(query, vectors, 10, 0, nil)
		}
	})
}
