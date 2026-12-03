package context

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"codenerd/internal/sqlitepath"
	"codenerd/internal/sqlpragmas"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

func holdWorkingArchiveSQLiteLock(t *testing.T) (root, scope, path string, hold *sql.Conn) {
	t.Helper()
	root = t.TempDir()
	scope = "archive contention fixture"
	seed, err := OpenWorkingStoreWithContext(t.Context(), root, scope)
	require.NoError(t, err)
	require.NoError(t, seed.Close())

	path = filepath.Join(root, ".nerd", "context", workingDigest(scope)+".db")
	dsn, err := sqlitepath.URI(path, "_busy_timeout=0")
	require.NoError(t, err)
	owner, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, owner.Close()) })
	hold, err = owner.Conn(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, hold.Close()) })
	var mode string
	require.NoError(t, hold.QueryRowContext(t.Context(), "PRAGMA journal_mode = DELETE").Scan(&mode))
	require.Equal(t, "delete", mode)
	_, err = hold.ExecContext(t.Context(), "CREATE TABLE owner_marker (value TEXT NOT NULL); INSERT INTO owner_marker VALUES ('committed'); BEGIN EXCLUSIVE; INSERT INTO owner_marker VALUES ('owner-only')")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = hold.ExecContext(context.Background(), "ROLLBACK") })
	return root, scope, path, hold
}

func TestWorkingArchiveConnectKeepsCallerDeadlineUnderSQLiteContention(t *testing.T) {
	root, scope, _, hold := holdWorkingArchiveSQLiteLock(t)
	// Hold the independent rollback-journal writer lock through the client's
	// deadline. Depending on scheduling, database/sql may cancel before the
	// driver reports its lock error.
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
	require.ErrorIs(t, got.err, context.DeadlineExceeded)
	var busy sqlite3.Error
	if errors.As(got.err, &busy) {
		require.Equal(t, sqlite3.ErrBusy, busy.Code)
	}
	require.Less(t, time.Since(start), time.Second, "startup exceeded the caller's bounded wait")

	var ownedCount int
	require.NoError(t, hold.QueryRowContext(t.Context(), "SELECT count(*) FROM owner_marker").Scan(&ownedCount))
	require.Equal(t, 2, ownedCount, "the owner's pending transaction should still be visible to itself")
	_, err := hold.ExecContext(t.Context(), "ROLLBACK")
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

func TestWorkingArchiveConnectKeepsObservedBusyWhenRetryIsCanceled(t *testing.T) {
	_, _, path, _ := holdWorkingArchiveSQLiteLock(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	attempts := 0
	db, conn, err := connectWorkingArchiveWithRetry(ctx, func(int) (*sql.DB, error) {
		attempts++
		if attempts == 2 {
			// A second attempt requires the first driver's SQLITE_BUSY.
			// Cancel before database/sql can invoke the second driver.
			cancel()
		}
		return openWorkingArchivePool(path, 0)
	})
	require.Nil(t, db)
	require.Nil(t, conn)
	require.Equal(t, 2, attempts)
	require.ErrorIs(t, err, context.Canceled)
	var busy sqlite3.Error
	require.ErrorAs(t, err, &busy)
	require.Equal(t, sqlite3.ErrBusy, busy.Code)
}

func TestWorkingArchiveConnectDoesNotInventBusyBeforeDriverOpen(t *testing.T) {
	_, _, path, _ := holdWorkingArchiveSQLiteLock(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	db, conn, err := connectWorkingArchiveWithRetry(ctx, func(waitMS int) (*sql.DB, error) {
		cancel()
		return openWorkingArchivePool(path, waitMS)
	})
	require.Nil(t, db)
	require.Nil(t, conn)
	require.ErrorIs(t, err, context.Canceled)
	var busy sqlite3.Error
	require.False(t, errors.As(err, &busy))
}

type cancelAfterWorkingArchiveConnect struct {
	driver.Connector
	cancel context.CancelFunc
}

func (c cancelAfterWorkingArchiveConnect) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err == nil {
		c.cancel()
	}
	return conn, err
}

func TestWorkingArchiveConnectClosesRecoveredConnectionWhenCanceled(t *testing.T) {
	_, _, path, hold := holdWorkingArchiveSQLiteLock(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	attempts := 0
	var recovered *sql.DB
	db, conn, err := connectWorkingArchiveWithRetry(ctx, func(int) (*sql.DB, error) {
		attempts++
		if attempts == 1 {
			return openWorkingArchivePool(path, 0)
		}
		_, err := hold.ExecContext(t.Context(), "ROLLBACK")
		require.NoError(t, err)
		dsn, err := sqlitepath.URI(path, "_busy_timeout=0")
		require.NoError(t, err)
		native, err := sqlpragmas.NewConnector(&sqlite3.SQLiteDriver{}, dsn, sqlpragmas.ProfileHot)
		require.NoError(t, err)
		recovered = sql.OpenDB(cancelAfterWorkingArchiveConnect{Connector: native, cancel: cancel})
		t.Cleanup(func() { require.NoError(t, recovered.Close()) })
		return recovered, nil
	})
	if conn != nil {
		t.Cleanup(func() { require.NoError(t, conn.Close()) })
	}
	require.Nil(t, db)
	require.Nil(t, conn)
	require.Equal(t, 2, attempts)
	require.ErrorIs(t, err, context.Canceled)
	var busy sqlite3.Error
	require.ErrorAs(t, err, &busy)
	require.Equal(t, sqlite3.ErrBusy, busy.Code)
	require.Zero(t, recovered.Stats().OpenConnections)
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
