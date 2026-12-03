package context

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"codenerd/internal/sqlitepath"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

func TestWorkingArchiveConnectKeepsCallerDeadlineUnderSQLiteContention(t *testing.T) {
	root := t.TempDir()
	const scope = "archive contention fixture"
	seed, err := OpenWorkingStoreWithContext(t.Context(), root, scope)
	require.NoError(t, err)
	require.NoError(t, seed.Close())

	path := filepath.Join(root, ".nerd", "context", workingDigest(scope)+".db")
	dsn, err := sqlitepath.URI(path, "_busy_timeout=0")
	require.NoError(t, err)
	owner, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, owner.Close()) })
	hold, err := owner.Conn(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, hold.Close()) })
	var mode string
	require.NoError(t, hold.QueryRowContext(t.Context(), "PRAGMA journal_mode = DELETE").Scan(&mode))
	require.Equal(t, "delete", mode)
	_, err = hold.ExecContext(t.Context(), "CREATE TABLE owner_marker (value TEXT NOT NULL); INSERT INTO owner_marker VALUES ('committed'); BEGIN EXCLUSIVE; INSERT INTO owner_marker VALUES ('owner-only')")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = hold.ExecContext(context.Background(), "ROLLBACK") })

	// The independent owner has acquired a real rollback-journal writer lock.
	// Hold it through the other worker's deadline to force the driver open to
	// observe SQLITE_BUSY before any working archive SQL can succeed.
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Millisecond)
	defer cancel()
	type openResult struct {
		store *WorkingStore
		err   error
	}
	result := make(chan openResult, 1)
	go func() {
		store, err := OpenWorkingStoreWithContext(ctx, root, scope)
		result <- openResult{store, err}
	}()
	got := <-result
	if got.store != nil {
		_ = got.store.Close()
	}
	require.Nil(t, got.store)
	var busy sqlite3.Error
	require.ErrorAs(t, got.err, &busy)
	require.Equal(t, sqlite3.ErrBusy, busy.Code)
	require.ErrorIs(t, got.err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), time.Second, "startup exceeded the caller's bounded wait")

	var ownedCount int
	require.NoError(t, hold.QueryRowContext(t.Context(), "SELECT count(*) FROM owner_marker").Scan(&ownedCount))
	require.Equal(t, 2, ownedCount, "the owner's pending transaction should still be visible to itself")
	_, err = hold.ExecContext(t.Context(), "ROLLBACK")
	require.NoError(t, err)

	reopened, err := OpenWorkingStoreWithContext(t.Context(), root, scope)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	requireWorkingJournalMode(t, reopened.db, "wal")
	var committedCount int
	require.NoError(t, reopened.db.QueryRow("SELECT count(*) FROM owner_marker").Scan(&committedCount))
	require.Equal(t, 1, committedCount)
	var rows int
	require.NoError(t, reopened.db.QueryRow("SELECT count(*) FROM working_records").Scan(&rows))
	require.Zero(t, rows)
}

func TestWorkingArchiveConnectPreservesNonBusySetupError(t *testing.T) {
	root := t.TempDir()
	const scope = "invalid directory"
	dir := filepath.Join(root, ".nerd", "context", workingDigest(scope)+".db")
	require.NoError(t, os.MkdirAll(dir, 0700))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	store, err := OpenWorkingStoreWithContext(ctx, root, scope)
	require.Nil(t, store)
	var connError sqlite3.Error
	require.ErrorAs(t, err, &connError)
	require.Equal(t, sqlite3.ErrCantOpen, connError.Code)
	require.NotErrorIs(t, err, context.DeadlineExceeded)
}
