package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

func TestLoadDeepWorldFilesAcrossBatches(t *testing.T) {
	db, err := NewLocalStore(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	// Pin the portable parameter limit on the SQLite connection actually
	// used by the reader. The requested owner count exceeds that limit.
	const limit = 999
	db.GetDB().SetMaxOpenConns(1)
	conn, err := db.GetDB().Conn(t.Context())
	require.NoError(t, err)
	require.NoError(t, conn.Raw(func(driver any) error {
		driver.(*sqlite3.SQLiteConn).SetLimit(sqlite3.SQLITE_LIMIT_VARIABLE_NUMBER, limit)
		return nil
	}))
	require.NoError(t, conn.Close())

	const first, last = "src/first %?.js", "src/last.js"
	const corrupted, mixed, onlyFast = "src/corrupted.js", "src/mixed.js", "src/fast.js"
	paths := []string{first, corrupted, mixed, onlyFast}
	for i := 0; i < limit; i++ {
		paths = append(paths, fmt.Sprintf("unused/%04d.js", i))
	}
	paths = append(paths, last, first)
	for _, path := range []string{first, last, corrupted, mixed} {
		require.NoError(t, db.ReplaceWorldFactsForFile(path, "deep", "rev", []WorldFactInput{
			{Predicate: "code_defines", Args: []any{path, "example"}},
		}))
	}
	require.NoError(t, db.ReplaceWorldFactsForFile(onlyFast, "fast", "fast-rev", []WorldFactInput{
		{Predicate: "symbol_graph", Args: []any{onlyFast, "ignored"}},
	}))
	_, err = db.GetDB().Exec(`INSERT INTO world_facts(path,depth,fingerprint,predicate,args)
		VALUES (?,'deep','rev','corrupt',X'FF'), (?,'deep','other-rev','code_calls',?)`,
		corrupted, mixed, EncodeFactArgsBinary([]any{"example", "other"}))
	require.NoError(t, err)

	got, err := db.LoadDeepWorldFiles(paths)
	require.NoError(t, err)
	require.Equal(t, map[string]DeepWorldFile{
		first:     {Fingerprint: "rev", Facts: []WorldFactInput{{Predicate: "code_defines", Args: []any{first, "example"}}}},
		last:      {Fingerprint: "rev", Facts: []WorldFactInput{{Predicate: "code_defines", Args: []any{last, "example"}}}},
		corrupted: {Corrupt: true},
		mixed:     {Corrupt: true},
	}, got)
}

func TestLoadDeepWorldFilesReturnsNoMapOnReadError(t *testing.T) {
	db, err := NewLocalStore(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.GetDB().Exec("DROP TABLE world_facts")
	require.NoError(t, err)
	got, err := db.LoadDeepWorldFiles([]string{"either.js", "or.js"})
	require.ErrorContains(t, err, "no such table")
	require.Nil(t, got)
}

func TestLoadDeepWorldFilesKeepsOneSnapshotAcrossChunks(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "world.db")
	db, err := NewLocalStore(filename)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.GetDB().SetMaxOpenConns(1)
	db.GetDB().SetMaxIdleConns(1)
	const first, last = "src/first.js", "src/last.js"
	for _, path := range []string{first, last} {
		require.NoError(t, db.ReplaceWorldFactsForFile(path, "deep", "original", []WorldFactInput{
			{Predicate: "code_defines", Args: []any{path, "original"}},
		}))
	}

	// A second SQLite handle commits between chunks, during the first
	// chunk's row evaluation. WAL lets it commit with the reader active.
	var journalMode string
	require.NoError(t, db.GetDB().QueryRow("PRAGMA journal_mode=WAL").Scan(&journalMode))
	require.Equal(t, "wal", journalMode)
	writer, err := sql.Open("sqlite3", filename)
	require.NoError(t, err)
	t.Cleanup(func() { _ = writer.Close() })

	conn, err := db.GetDB().Conn(t.Context())
	require.NoError(t, err)
	committed := false
	require.NoError(t, conn.Raw(func(driver any) error {
		return driver.(*sqlite3.SQLiteConn).RegisterFunc("deep_test_checkpoint", func(owner string, encoded []byte) ([]byte, error) {
			if owner == first && !committed {
				_, err := writer.ExecContext(t.Context(),
					"UPDATE backing_world_facts SET fingerprint = 'later' WHERE path = ?", last)
				if err != nil {
					return nil, err
				}
				committed = true
			}
			return encoded, nil
		}, false)
	}))
	_, err = conn.ExecContext(t.Context(), `
		ALTER TABLE world_facts RENAME TO backing_world_facts;
		CREATE VIEW world_facts AS
		SELECT path, depth, fingerprint, predicate, deep_test_checkpoint(path, args) AS args
		FROM backing_world_facts;
	`)
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	paths := []string{first}
	for i := 0; i < deepWorldReadBatchSize; i++ {
		paths = append(paths, fmt.Sprintf("unused/%03d.js", i))
	}
	paths = append(paths, last)
	result, err := db.LoadDeepWorldFiles(paths)
	require.NoError(t, err)
	require.True(t, committed)
	require.Equal(t, "original", result[first].Fingerprint)
	require.Equal(t, "original", result[last].Fingerprint)
	var latest string
	require.NoError(t, writer.QueryRowContext(t.Context(),
		"SELECT fingerprint FROM backing_world_facts WHERE path = ?", last).Scan(&latest))
	require.Equal(t, "later", latest)
}
