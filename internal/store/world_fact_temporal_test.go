package store

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
	"github.com/stretchr/testify/require"

	"codenerd/internal/types"
)

func TestWorldArgsCodecPreservesNativeTemporalWireValues(t *testing.T) {
	// The established v1 scalar bytes must not move when tags are appended.
	oldArgs := []any{nil, types.MangleAtom("/a"), "1s", int64(-1), 1.5, true, types.MangleString("1s")}
	oldWire := []byte{1, 0, 1, 2, '/', 'a', 2, 2, '1', 's', 3, 1, 4, 0x3f, 0xf8, 0, 0, 0, 0, 0, 0, 5, 1, 6, 2, '1', 's'}
	require.Equal(t, oldWire, EncodeFactArgsBinary(oldArgs))
	readOld, err := DecodeFactArgsBinary(oldWire)
	require.NoError(t, err)
	require.Equal(t, oldArgs, readOld)

	preEpoch := time.Unix(0, -1).UTC()
	minimum := time.Unix(0, math.MinInt64).UTC()
	maximum := time.Unix(0, math.MaxInt64).UTC()
	zoneSpelling := preEpoch.In(time.FixedZone("west", -7*60*60))
	cases := []struct {
		name string
		args []any
		want []any
		wire []byte
	}{
		{
			"scalar separation and signed wire",
			[]any{zoneSpelling, time.Duration(-1), int64(-1), "-1ns"},
			[]any{preEpoch, time.Duration(-1), int64(-1), "-1ns"},
			[]byte{1, 7, 1, 8, 1, 3, 1, 2, 4, '-', '1', 'n', 's'},
		},
		{
			"signed extrema",
			[]any{minimum, maximum, time.Duration(math.MinInt64), time.Duration(math.MaxInt64), time.Duration(0), time.Unix(0, 0).UTC()},
			[]any{minimum, maximum, time.Duration(math.MinInt64), time.Duration(math.MaxInt64), time.Duration(0), time.Unix(0, 0).UTC()},
			nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wire := EncodeFactArgsBinary(tc.args)
			if tc.wire != nil {
				require.Equal(t, tc.wire, wire)
			}
			got, err := DecodeFactArgsBinary(wire)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
	require.Equal(t, EncodeFactArgsBinary([]any{preEpoch}), EncodeFactArgsBinary([]any{zoneSpelling}))

	for _, outside := range []time.Time{minimum.Add(-time.Nanosecond), maximum.Add(time.Nanosecond), {}, time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)} {
		wire := EncodeFactArgsBinary([]any{outside})
		require.Equal(t, EncodeFactArgsBinary([]any{fmt.Sprintf("%v", outside)}), wire)
		decoded, err := DecodeFactArgsBinary(wire)
		require.NoError(t, err)
		require.IsType(t, "", decoded[0])
	}

	for _, malformed := range [][]byte{
		{1, 7},
		{1, 8, 0x80},
		{1, 7, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 2},
		{1, 9, 0},
	} {
		facts, err := DecodeFactArgsBinary(malformed)
		require.Error(t, err, "bytes %v", malformed)
		require.Nil(t, facts)
	}
}

func TestWorldCacheReopenPreservesNativeTemporalScalars(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "world.db")
	db, err := NewLocalStore(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	const file = "facts/temporal.mg"
	predicate := "cached_temporal_value"
	instant := time.Unix(0, -1).UTC()
	span := time.Duration(-1)
	want := []struct {
		value any
		term  ast.Constant
	}{
		{instant, ast.Time(-1)},
		{span, ast.Duration(-1)},
		{int64(-1), ast.Number(-1)},
		{span.String(), ast.String(span.String())},
		{fmt.Sprintf("%v", instant), ast.String(fmt.Sprintf("%v", instant))},
	}
	var facts []WorldFactInput
	for _, item := range want {
		facts = append(facts, WorldFactInput{Predicate: predicate, Args: []any{item.value}})
	}
	// Same instant, other zone. SQLite should retain one native row for it.
	facts = append(facts, WorldFactInput{
		Predicate: predicate, Args: []any{instant.In(time.FixedZone("east", 3*60*60))},
	})
	for _, depth := range []string{"fast", "deep"} {
		require.NoError(t, db.ReplaceWorldFactsForFile(file, depth, "fp", facts))
	}
	require.NoError(t, db.Close())
	reopened, err := NewLocalStore(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })

	check := func(rows []WorldFactInput) {
		t.Helper()
		require.Len(t, rows, len(want))
		for _, row := range rows {
			require.Equal(t, predicate, row.Predicate)
			atom, err := (types.Fact{Predicate: row.Predicate, Args: row.Args}).ToAtom()
			require.NoError(t, err)
			require.True(t, slices.ContainsFunc(want, func(item struct {
				value any
				term  ast.Constant
			}) bool {
				return item.value == row.Args[0] && item.term.Equals(atom.Args[0])
			}), "unexpected cached value (%T) %v", row.Args[0], row.Args[0])
		}
	}
	for _, depth := range []string{"fast", "deep"} {
		perFile, fingerprint, err := reopened.LoadWorldFactsForFile(file, depth)
		require.NoError(t, err)
		require.Equal(t, "fp", fingerprint)
		check(perFile)
		all, err := reopened.LoadAllWorldFacts(depth)
		require.NoError(t, err)
		check(all)
	}
	deep, err := reopened.LoadDeepWorldFiles([]string{file})
	require.NoError(t, err)
	require.False(t, deep[file].Corrupt)
	require.Equal(t, "fp", deep[file].Fingerprint)
	check(deep[file].Facts)
}
