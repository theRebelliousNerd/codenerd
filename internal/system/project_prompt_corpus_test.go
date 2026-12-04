package system

import (
	"database/sql/driver"
	"path/filepath"
	"testing"

	"codenerd/internal/sqlpragmas"

	"github.com/stretchr/testify/require"
)

func TestProjectPromptCorpusTunesReplacementConnection(t *testing.T) {
	for _, tc := range []struct {
		profile       sqlpragmas.PragmaProfile
		walCheckpoint int
	}{
		{profile: sqlpragmas.ProfileHot, walCheckpoint: 10000},
		{profile: sqlpragmas.ProfileBulkBuild, walCheckpoint: 20000},
	} {
		t.Run(tc.profile.String(), func(t *testing.T) {
			ctx := t.Context()
			db, err := openProjectPromptCorpus(filepath.Join(t.TempDir(), "corpus.db"), tc.profile)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			require.Equal(t, 1, db.Stats().MaxOpenConnections)

			first, err := db.Conn(ctx)
			require.NoError(t, err)
			defer first.Close()
			var firstCacheSize int
			require.NoError(t, first.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&firstCacheSize))
			_, err = first.ExecContext(ctx, "CREATE TEMP TABLE physical_connection_marker (id INTEGER)")
			require.NoError(t, err)
			require.ErrorIs(t, first.Raw(func(any) error { return driver.ErrBadConn }), driver.ErrBadConn)

			replacement, err := db.Conn(ctx)
			require.NoError(t, err)
			defer replacement.Close()
			var markerCount int
			require.NoError(t, replacement.QueryRowContext(ctx,
				"SELECT count(*) FROM sqlite_temp_master WHERE name = 'physical_connection_marker'").Scan(&markerCount))
			require.Zero(t, markerCount, "the temporary table must disappear when the physical connection is retired")
			var replacementCacheSize int
			require.NoError(t, replacement.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&replacementCacheSize))
			require.Equal(t, firstCacheSize, replacementCacheSize, "the replacement must retain the corpus profile")
			var walCheckpoint int
			require.NoError(t, replacement.QueryRowContext(ctx, "PRAGMA wal_autocheckpoint").Scan(&walCheckpoint))
			require.Equal(t, tc.walCheckpoint, walCheckpoint, "the replacement must apply the requested profile")
		})
	}
}
