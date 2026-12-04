package retrieval

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSemanticQueryRepairsIncompatibleCachedDimension(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const vue = "<template><p>Search result</p></template>\n"
	const ts = "export const search = () => 1\n"
	writeFile(t, root, "Result.vue", []byte(vue))
	writeFile(t, root, "search.ts", []byte(ts))
	db := filepath.Join(t.TempDir(), "vectors.db")
	open := func(engine *vectorFixtureEmbedder) *EmbeddingSemanticSearcher {
		t.Helper()
		store, err := OpenFileVectorStore(ctx, db)
		require.NoError(t, err)
		s := NewEmbeddingSemanticSearcher(engine, root, store)
		t.Cleanup(func() { require.NoError(t, s.Close()) })
		return s
	}
	engine := &vectorFixtureEmbedder{
		query: []float32{1, 0},
		files: map[string][]float32{vue: {1}, ts: {0, 1}},
	}
	s := open(engine)
	warm, err := s.Warm(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, warm.Embedded)
	require.NoError(t, s.Close())

	// The first query still sees a defective backend result. Keep the
	// compatible TypeScript result and retry only the affected Vue head.
	engine.batchCalls = 0
	engine.files[vue] = []float32{1, 1, 1}
	s = open(engine)
	failed, err := s.SimilarFiles(ctx, "search result component", 2)
	require.NoError(t, err)
	require.Equal(t, 1, failed.Covered)
	require.Equal(t, 2, failed.Eligible)
	require.Contains(t, failed.Incomplete, "did not match the query's dimension")
	require.Equal(t, 1, engine.batchCalls)
	var mismatchedWrites int
	require.NoError(t, s.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM file_vectors WHERE dims = 3").Scan(&mismatchedWrites))
	require.Zero(t, mismatchedWrites)

	engine.files[vue] = []float32{1, 0}
	delete(engine.files, ts) // the valid cached vector must still answer
	repaired, err := s.SimilarFiles(ctx, "search result component", 2)
	require.NoError(t, err)
	require.Equal(t, 2, repaired.Covered)
	require.Empty(t, repaired.Incomplete)
	require.Equal(t, "Result.vue", filepath.Base(repaired.Matches[0].FilePath))
	require.Equal(t, 2, engine.batchCalls)
	require.NoError(t, s.Close())

	s = open(engine)
	reopened, err := s.SimilarFiles(ctx, "search result component", 2)
	require.NoError(t, err)
	require.Equal(t, repaired.Matches, reopened.Matches)
	require.Equal(t, 2, engine.batchCalls)
}
