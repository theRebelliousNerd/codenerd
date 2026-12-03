package context

import (
	stdctx "context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"codenerd/internal/config"
	"codenerd/internal/sqlitepath"
	"codenerd/internal/sqlpragmas"

	"github.com/stretchr/testify/require"
)

// An archive opened before handles existed has the table and not the column.
// Opening it fills a short ordinal per scope, in step order, and a second
// open does not renumber the rows the model may already have been shown.
func TestWorkingStore_LegacyArchiveGainsShortHandles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const scope = "scope-a"
	digest := workingDigest(scope)
	// Keep the owner path above the native Windows MAX_PATH even when
	// the test runner has a much shorter temporary directory than CI.
	ownerPath := filepath.Join(root, ".nerd", "context", digest+ownerSuffix)
	if padding := 270 - len(ownerPath); padding > 0 {
		root = filepath.Join(root, strings.Repeat("x", padding))
	}
	dir := filepath.Join(root, ".nerd", "context")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, digest+".db")
	dsn, err := sqlitepath.URI(path, "_busy_timeout=5000")
	require.NoError(t, err)
	db, err := sqlpragmas.OpenWithPragmas("sqlite3", dsn, sqlpragmas.ProfileHot)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.Exec(`CREATE TABLE working_records (
		id TEXT PRIMARY KEY, scope TEXT NOT NULL, entity TEXT NOT NULL,
		revision TEXT NOT NULL, kind TEXT NOT NULL, step INTEGER NOT NULL,
		body TEXT NOT NULL, failed INTEGER NOT NULL, digest TEXT NOT NULL DEFAULT '',
		span_start INTEGER NOT NULL DEFAULT 0, span_end INTEGER NOT NULL DEFAULT 0)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO working_records (id, scope, entity, revision, kind, step, body, failed) VALUES
		('aaa', 'scope-a', 'a.go', 'rev', 'read', 1, 'body-a', 0),
		('bbb', 'scope-a', 'a.go', 'rev', 'read', 2, 'body-b', 0),
		('ccc', 'scope-b', 'b.go', 'rev', 'read', 5, 'body-c', 0)`)
	require.NoError(t, err)

	require.NoError(t, db.Close())

	// Each opener has its own SQL pool and targets the same legacy archive.
	start := make(chan struct{})
	var openers sync.WaitGroup
	const count = 8
	results := make(chan error, count)
	for range count {
		openers.Go(func() {
			<-start
			store, err := OpenWorkingStoreWithContext(t.Context(), root, scope)
			if err == nil {
				err = store.Close()
			}
			results <- err
		})
	}
	close(start)
	openers.Wait()
	close(results)
	for err := range results {
		require.NoError(t, err)
	}

	store, err := OpenWorkingStoreWithContext(t.Context(), root, scope)
	require.NoError(t, err)
	defer store.Close()
	require.Equal(t, map[string]string{"aaa": "1", "bbb": "2", "ccc": "1"}, workingHandles(t, store.db))
}

func TestWorkingStore_BackfillsPartialHandlesThroughoutTheArchive(t *testing.T) {
	t.Parallel()
	const scope = "scope-b"
	for _, example := range []struct {
		name, publishedScope, partialScope, wantHandle string
	}{
		{"preceding scope", scope, "scope-a", "1"},
		{"requested scope", scope, scope, "10"},
		{"following scope", scope, "scope-c", "1"},
		{"foreign rows only", "scope-c", "scope-c", "10"},
	} {
		t.Run(example.name, func(t *testing.T) {
			root := t.TempDir()
			store, err := OpenWorkingStoreWithContext(t.Context(), root, scope)
			require.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })
			_, err = store.db.Exec(`INSERT INTO working_records (id, scope, entity, revision, kind, step, body, failed, handle) VALUES
				('published', ?, 'a.go', 'rev', 'read', 1, 'body', 0, '9'),
				('partial', ?, 'b.go', 'rev', 'read', 2, 'body', 0, '')`, example.publishedScope, example.partialScope)
			require.NoError(t, err)
			require.NoError(t, store.Close())

			reopened, err := OpenWorkingStoreWithContext(t.Context(), root, scope)
			require.NoError(t, err)
			defer reopened.Close()
			require.Equal(t, map[string]string{"published": "9", "partial": example.wantHandle}, workingHandles(t, reopened.db))
		})
	}
}

func TestWorkingStore_JournalSetupWithAnExistingReader(t *testing.T) {
	root := t.TempDir()
	const scope = "journal-setup"
	store, err := OpenWorkingStoreWithContext(t.Context(), root, scope)
	require.NoError(t, err)
	requireWorkingJournalMode(t, store.db, "wal")
	require.NoError(t, store.Close())

	path := filepath.Join(root, ".nerd", "context", workingDigest(scope)+".db")
	dsn, err := sqlitepath.URI(path, "_busy_timeout=5000")
	require.NoError(t, err)
	reader, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	defer reader.Close()
	var mode string
	require.NoError(t, reader.QueryRow("PRAGMA journal_mode = DELETE").Scan(&mode))
	require.Equal(t, "delete", mode)
	read, err := reader.Begin()
	require.NoError(t, err)
	defer read.Rollback()
	var rows int
	require.NoError(t, read.QueryRow("SELECT count(*) FROM working_records").Scan(&rows))

	// This reader blocks the optional journal change on the exact archive.
	// The established schema remains usable under the current journal mode.
	store, err = OpenWorkingStoreWithContext(t.Context(), root, scope)
	require.NoError(t, err)
	requireWorkingJournalMode(t, store.db, "delete")
	require.NoError(t, store.Close())

	ctx, cancel := stdctx.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	cancelDuringOpen := time.AfterFunc(20*time.Millisecond, cancel)
	defer cancelDuringOpen.Stop()
	started := time.Now()
	store, err = OpenWorkingStoreWithContext(ctx, root, scope)
	require.ErrorIs(t, err, stdctx.Canceled)
	require.Nil(t, store)
	require.Less(t, time.Since(started), time.Second, "startup exceeded the caller's lock-wait bound")

	require.NoError(t, read.Rollback())
	reopenCtx, stopReopen := stdctx.WithTimeout(t.Context(), 2*time.Second)
	defer stopReopen()
	store, err = OpenWorkingStoreWithContext(reopenCtx, root, scope)
	require.NoError(t, err)
	defer store.Close()
	requireWorkingJournalMode(t, store.db, "wal")
	var busyMS int
	require.NoError(t, store.db.QueryRow("PRAGMA busy_timeout").Scan(&busyMS))
	require.Equal(t, 10000, busyMS, "ready archives keep the connection profile's normal timeout")
}

func requireWorkingJournalMode(t *testing.T, db *sql.DB, want string) {
	t.Helper()
	var mode string
	require.NoError(t, db.QueryRow("PRAGMA journal_mode").Scan(&mode))
	require.Equal(t, want, mode)
}

func TestWorkingStore_UsesTheLiteralWorkspacePath(t *testing.T) {
	t.Parallel()
	workspaces := []string{"archive #name", "archive with %20"}
	if runtime.GOOS != "windows" {
		workspaces = append(workspaces, "archive?name")
	}
	for _, name := range workspaces {
		t.Run(name, func(t *testing.T) {
			workspace := filepath.Join(t.TempDir(), name)
			require.NoError(t, os.Mkdir(workspace, 0o700))
			const scope = "literal-path"
			store, err := OpenWorkingStoreWithContext(t.Context(), workspace, scope)
			require.NoError(t, err)
			defer store.Close()

			var seq int
			var schema, path string
			require.NoError(t, store.db.QueryRow("PRAGMA database_list").Scan(&seq, &schema, &path))
			actual, err := os.Stat(path)
			require.NoError(t, err)
			expected, err := os.Stat(filepath.Join(workspace, ".nerd", "context", workingDigest(scope)+".db"))
			require.NoError(t, err)
			require.True(t, os.SameFile(expected, actual))
		})
	}
}

func workingHandles(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query(`SELECT id, handle FROM working_records ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var id, handle string
		require.NoError(t, rows.Scan(&id, &handle))
		got[id] = handle
	}
	require.NoError(t, rows.Err())
	return got
}

// The ordinal is per stored observation. Saving the same id again keeps the
// handle the model was shown, and the storage id is not a handle.
func TestWorkingStore_ASecondSaveKeepsTheOrdinal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.go"), []byte("package a"), 0o600))
	w, err := NewWorkingSetWithContext(t.Context(), root, "handles", config.DefaultWorkingConfig())
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })

	first := WorkingRecord{ID: "stor-aaa", Entity: "a.go", Revision: w.Revision("a.go"), Kind: "read", Step: 1, Body: "payload-one"}
	require.NoError(t, w.Save(t.Context(), first))
	require.NoError(t, w.Save(t.Context(), first))
	require.NoError(t, w.Save(t.Context(), WorkingRecord{ID: "stor-bbb", Entity: "a.go", Revision: w.Revision("a.go"), Kind: "read", Step: 2, Body: "payload-two"}))

	handle, err := w.Handle(t.Context(), "stor-aaa")
	require.NoError(t, err)
	require.Equal(t, "1", handle)
	handle, err = w.Handle(t.Context(), "stor-bbb")
	require.NoError(t, err)
	require.Equal(t, "2", handle, "the second save of stor-aaa must not consume an ordinal")

	_, err = w.Recall(t.Context(), "stor-aaa", 0, 0)
	require.Error(t, err)
	require.Contains(t, err.Error(), `no archived observation has id "stor-aaa"`)
	require.NotContains(t, err.Error(), "sql: no rows")

	page, err := w.Recall(t.Context(), "1", 0, 0)
	require.NoError(t, err)
	require.Contains(t, page, "payload-one")
	require.Contains(t, page, `"id":"1"`)
	require.NotContains(t, page, "stor-aaa")

	out, err := w.Search(t.Context(), "payload-one", 0, 10)
	require.NoError(t, err)
	require.Contains(t, out, `"id":"1"`)
	require.NotContains(t, out, "stor-aaa")
}
