package store

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadFacts_TrackingFailureDoesNotPartiallyCommit(t *testing.T) {
	s := newTestStore(t)
	const predicate = "sample"
	facts := make([]ColdFact, 1003)
	for i := range facts {
		facts[i] = ColdFact{Predicate: predicate, Args: []any{int64(i)}}
	}
	require.NoError(t, s.StoreFacts(facts[:999], "probe", 10))
	require.NoError(t, s.StoreFacts(facts[999:], "probe", 1))
	require.NoError(t, s.StoreFact("other", []any{"untouched"}, "probe", 1))
	_, err := s.db.Exec(`UPDATE cold_storage SET last_accessed = '2000-01-01 00:00:00';
		CREATE TRIGGER reject_late_access BEFORE UPDATE OF access_count ON cold_storage
		WHEN old.predicate = 'sample' AND old.priority = 1 BEGIN
			SELECT RAISE(ABORT, 'access accounting unavailable');
		END`)
	require.NoError(t, err)

	got, err := s.LoadFacts(predicate)
	require.NoError(t, err, "tracking failure must not suppress decoded facts")
	require.Len(t, got, len(facts))
	require.Equal(t, 10, got[998].Priority)
	require.Equal(t, 1, got[999].Priority)
	for _, f := range got {
		require.Zero(t, f.AccessCount, "returned facts carry pre-read counts")
		require.Equal(t, 2000, f.LastAccessed.Year(), "returned facts carry pre-read timestamps")
	}
	all, err := s.LoadAllFacts("")
	require.NoError(t, err)
	for _, f := range all {
		require.Zero(t, f.AccessCount, "no chunk may commit before the whole update")
		require.Equal(t, 2000, f.LastAccessed.Year(), "no chunk may refresh timestamps on failure")
	}

	_, err = s.db.Exec("DROP TRIGGER reject_late_access")
	require.NoError(t, err)
	got, err = s.LoadFacts(predicate)
	require.NoError(t, err)
	require.Len(t, got, len(facts))
	all, err = s.LoadAllFacts("")
	require.NoError(t, err)
	for _, f := range all {
		if f.Predicate == predicate {
			require.Equal(t, 1, f.AccessCount)
			require.Greater(t, f.LastAccessed.Year(), 2000)
		} else {
			require.Zero(t, f.AccessCount)
			require.Equal(t, 2000, f.LastAccessed.Year())
		}
	}
}

func TestLoadFacts_CorruptRowDoesNotRefreshReadableRows(t *testing.T) {
	s := newTestStore(t)
	require.NoError(t, s.StoreFact("sample", []any{"readable"}, "probe", 10))
	_, err := s.db.Exec("INSERT INTO cold_storage (predicate, args, priority) VALUES ('sample', '{', 1)")
	require.NoError(t, err)
	facts, err := s.LoadFacts("sample")
	require.ErrorContains(t, err, "decode cold fact sample row")
	require.Nil(t, facts)
	var total int
	require.NoError(t, s.db.QueryRow("SELECT SUM(access_count) FROM cold_storage").Scan(&total))
	require.Zero(t, total)
}
