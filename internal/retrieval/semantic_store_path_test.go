package retrieval

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFileVectorStoreIsolatesLiteralDatabasePath(t *testing.T) {
	base := filepath.Join(t.TempDir(), "vectors.db")
	suffix := "?copy"
	if runtime.GOOS == "windows" {
		suffix = "#%&copy"
	}
	target := base + suffix
	literal, err := OpenFileVectorStore(t.Context(), target)
	require.NoError(t, err)
	require.NoError(t, literal.Save(t.Context(), "space", map[string][]float32{"only-literal": {1, 2}}))
	require.NoError(t, literal.Close())
	literal, err = OpenFileVectorStore(t.Context(), target)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, literal.Close()) })
	neighbor, err := OpenFileVectorStore(t.Context(), base)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, neighbor.Close()) })
	got, err := literal.Load(t.Context(), "space", []string{"only-literal"})
	require.NoError(t, err)
	require.Equal(t, []float32{1, 2}, got["only-literal"])
	got, err = neighbor.Load(t.Context(), "space", []string{"only-literal"})
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestFileVectorStorePreservesSQLiteMemorySources(t *testing.T) {
	for _, source := range []string{":memory:", "file:vector-store-test?mode=memory&cache=shared"} {
		t.Run(source, func(t *testing.T) {
			vector, err := OpenFileVectorStore(t.Context(), source)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, vector.Close()) })
			require.NoError(t, vector.Save(t.Context(), "space", map[string][]float32{"digest": {1, 2}}))
			got, err := vector.Load(t.Context(), "space", []string{"digest"})
			require.NoError(t, err)
			require.Equal(t, []float32{1, 2}, got["digest"])
		})
	}
}
