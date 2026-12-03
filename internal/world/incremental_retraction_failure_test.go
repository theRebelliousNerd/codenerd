package world

import (
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"

	"github.com/stretchr/testify/require"
)

func TestIncrementalScan_FastRetractionReadFailurePreservesGeneration(t *testing.T) {
	for _, operation := range []string{"edit", "rename"} {
		t.Run(operation, func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
			const prior = "seed.txt"
			path := physicalFixturePath(t, writeWorkspaceFile(t, root, prior, "original source\n"))

			db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			kernel, err := core.NewRealKernelWithWorkspace(root)
			require.NoError(t, err)
			scanner := NewScanner()
			options := IncrementalOptions{SkipWhenUnchanged: true}
			initial, err := scanner.ScanWorkspaceIncremental(ctx, root, db, options)
			require.NoError(t, err)
			require.True(t, initial.Full)
			require.NoError(t, ApplyIncrementalResult(kernel, initial))

			hashes := func(owner string) []string {
				t.Helper()
				facts, err := kernel.Query("file_topology")
				require.NoError(t, err)
				var out []string
				for _, fact := range facts {
					if fact.Args[0] == owner {
						out = append(out, fact.Args[1].(string))
					}
				}
				return out
			}
			originalHashes := hashes(prior)
			require.Len(t, originalHashes, 1)
			databaseBefore := incrementalWorldGeneration(t, db)
			manifestPath := NewFileCache(root).path
			manifestBefore, err := os.ReadFile(manifestPath)
			require.NoError(t, err)

			current := prior
			if operation == "edit" {
				writeWorkspaceFile(t, root, prior, "replacement source of different length\n")
			} else {
				current = "renamed.txt"
				require.NoError(t, os.Rename(path, filepath.Join(filepath.Dir(path), current)))
			}
			currentPath := filepath.Join(filepath.Dir(path), current)

			// Import refresh only reads predicate and args. Make just the owner
			// lookup fail, then restore it before a worker can write a new generation.
			sqlite := db.GetDB()
			_, err = sqlite.Exec("ALTER TABLE world_facts RENAME COLUMN fingerprint TO unavailable_fingerprint")
			require.NoError(t, err)
			_, _, err = db.LoadWorldFactsForFile(prior, "fast")
			require.ErrorContains(t, err, "no such column: fingerprint")
			restore := func() error {
				_, err := sqlite.Exec("ALTER TABLE world_facts RENAME COLUMN unavailable_fingerprint TO fingerprint")
				return err
			}
			var restoredByWorker bool
			var restoreErr error
			options.runDeltaFile = func(path string, process func()) {
				if path == currentPath {
					restoredByWorker = true
					restoreErr = restore()
				}
				process()
			}
			result, scanErr := scanner.ScanWorkspaceIncremental(ctx, root, db, options)
			if !restoredByWorker {
				restoreErr = restore()
			}
			require.NoError(t, restoreErr)
			if result != nil {
				require.NoError(t, ApplyIncrementalResult(kernel, result))
				stored, _, err := db.LoadWorldFactsForFile(current, "fast")
				require.NoError(t, err)
				t.Fatalf("scan published despite failed retraction lookup: scan error=%v, SQLite %s=%v, kernel %s=%v, kernel %s=%v",
					scanErr, current, stored, prior, hashes(prior), current, hashes(current))
			}
			require.ErrorContains(t, scanErr, "no such column: fingerprint")
			require.ErrorContains(t, scanErr, prior)
			require.False(t, restoredByWorker, "scanner started a worker after the owner lookup failed")
			require.Equal(t, databaseBefore, incrementalWorldGeneration(t, db))
			manifestAfter, err := os.ReadFile(manifestPath)
			require.NoError(t, err)
			require.Equal(t, manifestBefore, manifestAfter)
			require.Equal(t, originalHashes, hashes(prior))

			options.runDeltaFile = nil
			retry, err := scanner.ScanWorkspaceIncremental(ctx, root, db, options)
			require.NoError(t, err)
			require.False(t, retry.Full || retry.Unchanged)
			require.NoError(t, ApplyIncrementalResult(kernel, retry))

			stored, _, err := db.LoadWorldFactsForFile(current, "fast")
			require.NoError(t, err)
			var storedHashes []string
			for _, fact := range stored {
				if fact.Predicate == "file_topology" {
					storedHashes = append(storedHashes, fact.Args[1].(string))
				}
			}
			require.Len(t, storedHashes, 1)
			require.Equal(t, storedHashes, hashes(current))
			if operation == "edit" {
				require.NotEqual(t, originalHashes, storedHashes)
			} else {
				require.Empty(t, hashes(prior))
				oldRows, _, err := db.LoadWorldFactsForFile(prior, "fast")
				require.NoError(t, err)
				require.Empty(t, oldRows)
			}
		})
	}
}
