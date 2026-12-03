package world

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"
	"github.com/stretchr/testify/require"
)

func TestDeepScanFingerprintAndFactsUseOneSource(t *testing.T) {
	for _, tc := range []struct{ filename, before, after, first, second string }{
		{"snap.go", "package snap\nfunc before(x int) int { return x }\n", "package snap\nfunc after_(x int) int { return x }\n", "snap.before", "snap.after_"},
		{"snap.py", "def before(x):\n    return x\n", "def after_(x):\n    return x\n", "snap.before", "snap.after_"},
		{"snap.js", "function before(x) { return x; }\n", "function after_(x) { return x; }\n", "snap.before", "snap.after_"},
		{"snap.ts", "function before(x: number) { return x; }\n", "function after_(x: number) { return x; }\n", "snap.before", "snap.after_"},
		{"snap.rs", "fn before(x: i64) -> i64 { x }\n", "fn after_(x: i64) -> i64 { x }\n", "snap.before", "snap.after_"},
	} {
		t.Run(tc.filename, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			path := filepath.Join(root, tc.filename)
			require.NoError(t, os.WriteFile(path, []byte(tc.before), 0600))
			db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "deep.db"))
			require.NoError(t, err)
			t.Cleanup(func() { db.Close() })
			kernel, err := core.NewRealKernelWithWorkspace(root)
			require.NoError(t, err)

			// Replace the path after the scan has observed its source, before
			// structural or flow projection. Mapping through the path here
			// would mix the new facts with the old fingerprint.
			expectedMap := NewCartographer()
			t.Cleanup(expectedMap.Close)
			expected, err := expectedMap.MapFileAs(path, tc.filename)
			require.NoError(t, err)
			require.NotEmpty(t, expected)

			read := func(filename string, initial os.FileInfo, stamp contentStamp) ([]byte, contentStamp, error) {
				src, observed, err := readDeepSource(filename, initial, stamp)
				if err != nil {
					return nil, observed, err
				}
				next := filename + ".replacement"
				if err := os.WriteFile(next, []byte(tc.after), 0600); err != nil {
					return nil, observed, err
				}
				if err := os.Chtimes(next, initial.ModTime(), initial.ModTime()); err != nil {
					return nil, observed, err
				}
				if err := os.Rename(next, filename); err != nil {
					return nil, observed, err
				}
				return src, observed, nil
			}
			first, err := ensureDeepFactsInRoot(ctx, root, []string{path}, db, 1, read)
			require.NoError(t, err)
			require.Equal(t, 1, first.FilesParsed)
			require.ElementsMatch(t, expected, first.NewFacts, "symbols and flow must share the observed source")
			_, fingerprint, err := db.LoadWorldFactsForFile(tc.filename, "deep")
			require.NoError(t, err)
			prefix := deepProjectionStamp(codemodel.LanguageOf(tc.filename))
			key, ok := strings.CutPrefix(fingerprint, prefix)
			require.True(t, ok, fingerprint)
			stamp, ok := parseContentFingerprint(key)
			require.True(t, ok, fingerprint)
			require.Equal(t, hashObservedBytes([]byte(tc.before)), stamp.hash)
			require.NoError(t, ApplyDeepResult(kernel, db, first))

			second, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
			require.NoError(t, err)
			require.Equal(t, 1, second.FilesParsed)
			require.True(t, deepFactsContainSymbol(second.NewFacts, tc.second))
			require.False(t, deepFactsContainSymbol(second.NewFacts, tc.first))
			require.NoError(t, ApplyDeepResult(kernel, db, second))

			reuse, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
			require.NoError(t, err)
			require.Zero(t, reuse.FilesParsed)
			require.ElementsMatch(t, reuse.RetractFacts, reuse.NewFacts)
			// Fast refresh and deep production recognize the same current
			// fingerprint even for JavaScript, which has no fast version.
			updates := []store.FileUpdates{{Meta: store.WorldFileMeta{
				Path: tc.filename, Hash: hashObservedBytes([]byte(tc.after)),
			}}}
			retired, _, _, _, err := staleNonGoDepths(db, root, []string{tc.filename}, nil, updates)
			require.NoError(t, err)
			require.Empty(t, retired)
		})
	}
}

func deepFactsContainSymbol(facts []core.Fact, symbol string) bool {
	return slices.ContainsFunc(facts, func(f core.Fact) bool {
		return f.Predicate == "code_defines" && len(f.Args) > 1 && types.ExtractString(f.Args[1]) == symbol
	})
}

func TestDeepReadClearsTrustAcrossSameSizeAndMtimeReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source.py")
	tmp := filepath.Join(root, "next")
	mtime := time.Unix(1700000000, 0)
	require.NoError(t, os.WriteFile(path, []byte("initial"), 0600))
	require.NoError(t, os.Chtimes(path, mtime, mtime))
	initial, err := os.Stat(path)
	require.NoError(t, err)
	stamp := stampFromInfo(path, initial, nil)
	opened, err := os.Open(path)
	require.NoError(t, err)
	handleInfo, err := opened.Stat()
	require.NoError(t, err)
	handleSource, err := io.ReadAll(opened)
	require.NoError(t, err)
	require.NoError(t, opened.Close())
	require.NoError(t, os.WriteFile(tmp, []byte("changed"), 0600))
	require.NoError(t, os.Chtimes(tmp, mtime, mtime))
	require.NoError(t, os.Rename(tmp, path))

	require.Equal(t, []byte("initial"), handleSource)
	require.False(t, deepSourceStamp(path, initial, handleInfo, len(handleSource), stamp).genOK,
		"replacement after the handle read invalidates path metadata trust")
	got, observed, err := readDeepSource(path, initial, stamp)
	require.NoError(t, err)
	require.Equal(t, []byte("changed"), got)
	require.False(t, observed.genOK)
}

func TestDeepScanFailureRetainsLastKnownFacts(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	const filename = "source.go"
	path := filepath.Join(root, filename)
	require.NoError(t, os.WriteFile(path, []byte("package source\nfunc before() {}\n"), 0600))
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "deep.db"))
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	scan := func(reader deepSourceReader) *DeepResult {
		t.Helper()
		got, err := ensureDeepFactsInRoot(ctx, root, []string{path}, db, 1, reader)
		require.NoError(t, err)
		return got
	}
	initial := scan(readDeepSource)
	require.Equal(t, 1, initial.FilesParsed)
	require.NotEmpty(t, initial.NewFacts)
	prior, key, err := db.LoadWorldFactsForFile(filename, "deep")
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("package source\nfunc incomplete("), 0600))
	readFailure := func(_ string, _ os.FileInfo, stamp contentStamp) ([]byte, contentStamp, error) {
		return nil, stamp, errors.New("file unavailable after stat")
	}
	for _, reader := range []deepSourceReader{readFailure, readDeepSource} {
		result := scan(reader)
		require.Zero(t, result.FilesParsed)
		require.NotEmpty(t, result.RetractFacts)
		require.ElementsMatch(t, result.RetractFacts, result.NewFacts, "a failed observation cannot delete good prior facts")
		current, currentKey, err := db.LoadWorldFactsForFile(filename, "deep")
		require.NoError(t, err)
		require.Equal(t, key, currentKey)
		require.Equal(t, prior, current)
	}
}

func TestDeepReadUsesSizeAsHint(t *testing.T) {
	for _, size := range []int64{0, 5, 12} {
		got, err := readDeepBytes(strings.NewReader("bytes"), size)
		require.NoError(t, err)
		require.Equal(t, []byte("bytes"), got)
	}
}

func TestDeepScanRebuildsPriorUnverifiedSnapshotFingerprint(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const filename = "source.js"
	path := filepath.Join(root, filename)
	source := []byte("function measured() { return 1; }")
	require.NoError(t, os.WriteFile(path, source, 0600))
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "deep.db"))
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	info, err := os.Stat(path)
	require.NoError(t, err)
	legacy := formatContentFingerprint(stampFromInfo(path, info, nil), hashObservedBytes(source))
	require.NoError(t, db.ReplaceWorldFactsForFile(filename, "deep", legacy, []store.WorldFactInput{{
		Predicate: "code_defines", Args: []any{filename, "source.unobserved", core.MangleAtom("/function"), int64(1), int64(1)},
	}}))
	result, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.Equal(t, 1, result.FilesParsed)
	require.True(t, deepFactsContainSymbol(result.RetractFacts, "source.unobserved"))
	require.True(t, deepFactsContainSymbol(result.NewFacts, "source.measured"))
}
