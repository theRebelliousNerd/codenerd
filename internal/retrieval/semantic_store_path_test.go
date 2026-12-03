package retrieval

import (
	"os"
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

func TestFileVectorStoreSharesPhysicalWALThroughAlias(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, "physical vector store.db")
	writer, err := OpenFileVectorStore(t.Context(), physical)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, writer.Close()) })
	require.NoError(t, writer.Save(t.Context(), "space", map[string][]float32{"from-wal": {1, 2}}))
	wal, err := os.Stat(physical + "-wal")
	require.NoError(t, err)
	require.Positive(t, wal.Size())

	alias := filepath.Join(root, "vector alias.db")
	if err := os.Symlink(physical, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}
	reader, err := OpenFileVectorStore(t.Context(), alias)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reader.Close()) })
	got, err := reader.Load(t.Context(), "space", []string{"from-wal"})
	require.NoError(t, err)
	require.Equal(t, []float32{1, 2}, got["from-wal"])
	require.NoError(t, reader.Save(t.Context(), "space", map[string][]float32{"from-alias": {3, 4}}))
	got, err = writer.Load(t.Context(), "space", []string{"from-alias"})
	require.NoError(t, err)
	require.Equal(t, []float32{3, 4}, got["from-alias"])
}
