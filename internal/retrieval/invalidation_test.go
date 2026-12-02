package retrieval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/types"
)

// =============================================================================
// Cache maintenance (kernel-driven, query-level)
// =============================================================================

func writeEvent(t *testing.T, k *core.RealKernel, path, hash string, ts int64) {
	t.Helper()
	if err := k.LoadFacts([]core.Fact{{
		Predicate: "file_written",
		Args:      []any{types.MangleString(path), types.MangleString(hash), types.MangleString("/session_1"), ts},
	}}); err != nil {
		t.Fatalf("LoadFacts file_written: %v", err)
	}
}

func searchOne(t *testing.T, r *SparseRetriever, keyword string) ([]string, TierOutcome) {
	t.Helper()
	hits, outcome := r.SearchKeywords(context.Background(), &IssueKeywords{Primary: []string{keyword}})
	files := map[string]bool{}
	for _, h := range hits {
		files[filepath.Base(h.FilePath)] = true
	}
	var out []string
	for f := range files {
		out = append(out, f)
	}
	sort.Strings(out)
	return out, outcome
}

// R1, fixture 1: an empty cached result is a claim that no member holds the
// keyword. A write that adds it must surface the file before the TTL, and
// without a cold rescan of the workspace.
func TestCacheDelta_EmptyResultLearnsANewMatch(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "alpha.go", []byte("package alpha\n"))
	r := newBoundedRetriever(t, dir)
	k := newSeedKernel(t)

	if files, _ := searchOne(t, r, "quasar"); len(files) != 0 {
		t.Fatalf("no file holds quasar yet, got %v", files)
	}
	writeFile(t, dir, "beta.go", []byte("package beta // quasar lives here\n"))
	writeEvent(t, k, filepath.Join(dir, "beta.go"), "h1", 1755000000)
	if n := r.InvalidateFromKernel(k); n != 1 {
		t.Fatalf("applied %d change events, want 1", n)
	}

	walked := r.Metrics().FilesWalked
	files, outcome := searchOne(t, r, "quasar")
	if strings.Join(files, ",") != "beta.go" {
		t.Fatalf("the new match is missing: got %v", files)
	}
	if outcome.CacheHits != 1 || r.Metrics().FilesWalked != walked {
		t.Errorf("the result was not maintained in the cache (cache hits %d, walked %d -> %d)", outcome.CacheHits, walked, r.Metrics().FilesWalked)
	}
}

// R1, fixture 2: a hit in A, then a match added to B. Dropping only the
// results that name a changed file -- or only empty results -- keeps the
// A-only answer.
func TestCacheDelta_SecondMatchJoinsAnExistingHit(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.go", []byte("package a // needle\n"))
	writeFile(t, dir, "b.go", []byte("package b\n"))
	r := newBoundedRetriever(t, dir)
	k := newSeedKernel(t)

	if files, _ := searchOne(t, r, "needle"); strings.Join(files, ",") != "a.go" {
		t.Fatalf("setup: %v", files)
	}
	writeFile(t, dir, "b.go", []byte("package b // needle too\n"))
	// The kernel records the writer's workspace-relative spelling.
	writeEvent(t, k, "b.go", "h1", 1755000000)
	r.InvalidateFromKernel(k)
	files, outcome := searchOne(t, r, "needle")
	if strings.Join(files, ",") != "a.go,b.go" {
		t.Fatalf("both files must match after the write, got %v", files)
	}
	if outcome.CacheHits != 1 {
		t.Errorf("want the maintained cache entry, got %d cache hits", outcome.CacheHits)
	}
}

// R1, fixture 3: deleting the only matching file empties the result, and an
// edit that removes the keyword takes its file out.
func TestCacheDelta_DeleteAndEditRemoveHits(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.go", []byte("package a // needle\n"))
	writeFile(t, dir, "b.go", []byte("package b // needle\n"))
	r := newBoundedRetriever(t, dir)
	k := newSeedKernel(t)
	searchOne(t, r, "needle")

	if err := os.Remove(filepath.Join(dir, "a.go")); err != nil {
		t.Fatal(err)
	}
	if err := k.LoadFacts([]core.Fact{{Predicate: "file_deleted", Args: []any{types.MangleString(filepath.Join(dir, "a.go"))}}}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "b.go", []byte("package b\n"))
	writeEvent(t, k, filepath.Join(dir, "b.go"), "h2", 1755000001)
	if n := r.InvalidateFromKernel(k); n != 2 {
		t.Fatalf("applied %d change events, want the delete and the write", n)
	}
	if files, _ := searchOne(t, r, "needle"); len(files) != 0 {
		t.Fatalf("deleted and edited files still match: %v", files)
	}
	// A timestampless event is applied once while it stands in the kernel.
	if n := r.InvalidateFromKernel(k); n != 0 {
		t.Fatalf("replayed %d events, want 0", n)
	}
}

// R1, fixture 3 (membership): an ignore-file change is a new domain, so
// every cached result goes; so does a change to the member set's revision.
func TestCacheDelta_IgnoreChangeEmptiesTheCache(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.go", []byte("package a // needle\n"))
	r := newBoundedRetriever(t, dir)
	searchOne(t, r, "needle")
	if r.cache.Len() != 1 {
		t.Fatal("setup: nothing cached")
	}
	if dropped := r.ApplyFileChanges(filepath.Join(dir, ".gitignore")); dropped != 1 || r.cache.Len() != 0 {
		t.Fatalf("an ignore change kept %d results (dropped %d)", r.cache.Len(), dropped)
	}

	searchOne(t, r, "needle")
	domain, err := r.searchDomain()
	if err != nil {
		t.Fatal(err)
	}
	epoch := r.cache.Begin(domain)
	if r.cache.Begin("another domain") == epoch || r.cache.Len() != 0 {
		t.Fatal("a new domain kept the old domain's results")
	}
}

// R1, fixture 4: a scan that started before a change cannot publish after
// it. The change moves the epoch; the late result is refused.
func TestCacheDelta_InFlightScanCannotOverwriteAChange(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.go", []byte("package a // needle\n"))
	r := newBoundedRetriever(t, dir)
	searchOne(t, r, "needle")

	domain, err := r.searchDomain()
	if err != nil {
		t.Fatal(err)
	}
	stamped := r.cache.Begin(domain)
	stale := keywordResult{hits: []KeywordHit{{FilePath: filepath.Join(dir, "a.go"), Keyword: "needle"}}}
	writeFile(t, dir, "a.go", []byte("package a\n"))
	r.ApplyFileChanges(filepath.Join(dir, "a.go"))
	if r.cache.Set("needle", stale, stamped) {
		t.Fatal("a result read before the change was published after it")
	}
	if files, _ := searchOne(t, r, "needle"); len(files) != 0 {
		t.Fatalf("the pre-change result came back: %v", files)
	}
}

// An overflowed result cannot be maintained exactly: a change drops it.
func TestCacheDelta_OverflowedResultIsDroppedOnChange(t *testing.T) {
	r := newBoundedRetriever(t, t.TempDir())
	r.cache.Set("kw", keywordResult{hits: []KeywordHit{{FilePath: "x.go"}}, overflow: true}, r.cache.Begin(""))
	r.cache.Set("other", keywordResult{}, r.cache.Begin(""))
	r.ApplyFileChanges("y.go")
	if _, ok := r.cache.Get("kw"); ok {
		t.Error("an overflowed result survived a change")
	}
	if _, ok := r.cache.Get("other"); !ok {
		t.Error("a whole result was dropped instead of maintained")
	}
}

// The write cursor: a distinct same-second write is a new event, an exact
// replay is not, and a same-hash write to another path is distinct.
func TestInvalidateFromKernel_CursorSeesEachWriteOnce(t *testing.T) {
	dir := t.TempDir()
	r := newBoundedRetriever(t, dir)
	k := newSeedKernel(t)
	const ts int64 = 1755000000
	target := filepath.Join(dir, "alpha.go")

	writeEvent(t, k, target, "first-hash", ts)
	if n := r.InvalidateFromKernel(k); n != 1 {
		t.Fatalf("first write: %d events, want 1", n)
	}
	if n := r.InvalidateFromKernel(k); n != 0 {
		t.Fatalf("replay: %d events, want 0", n)
	}
	writeEvent(t, k, target, "second-hash", ts)
	if n := r.InvalidateFromKernel(k); n != 1 {
		t.Fatalf("same-second write: %d events, want 1", n)
	}
	writeEvent(t, k, filepath.Join(dir, "beta.go"), "second-hash", ts)
	if n := r.InvalidateFromKernel(k); n != 1 {
		t.Fatalf("same hash, other path: %d events, want 1", n)
	}
	if n := r.InvalidateFromKernel(k); n != 0 {
		t.Fatalf("full replay: %d events, want 0", n)
	}
	if n := r.InvalidateFromKernel(nil); n != 0 {
		t.Fatalf("nil source: %d events", n)
	}
}

// The cache's relative and absolute spellings of one file match each other.
func TestApplyFileChanges_MatchesRelativeAndAbsoluteForms(t *testing.T) {
	dir := t.TempDir()
	r := newBoundedRetriever(t, dir)
	abs := filepath.Join(dir, "internal", "alpha.go")

	r.cache.Set("kw", keywordResult{hits: []KeywordHit{{FilePath: abs, Keyword: "kw"}}}, r.cache.Begin(""))
	if changed := r.ApplyFileChanges("internal/alpha.go"); changed != 1 {
		t.Fatalf("relative form changed %d results, want 1", changed)
	}
	r.cache.Set("kw", keywordResult{hits: []KeywordHit{{FilePath: "internal/alpha.go", Keyword: "kw"}}}, r.cache.Begin(""))
	if changed := r.ApplyFileChanges(abs); changed != 1 {
		t.Fatalf("absolute form changed %d results, want 1", changed)
	}
	if got, _ := r.cache.Get("kw"); len(got.hits) != 0 {
		t.Fatalf("hits of a file that no longer exists survived: %v", got.hits)
	}
	// A path outside the workspace is outside the domain.
	r.cache.Set("kw", keywordResult{hits: []KeywordHit{{FilePath: abs, Keyword: "kw"}}}, r.cache.Begin(""))
	if changed := r.ApplyFileChanges(filepath.Join(filepath.Dir(dir), "elsewhere.go"), "../elsewhere.go"); changed != 0 {
		t.Fatalf("an outside path changed %d results", changed)
	}
}

// =============================================================================
// Keyword provenance (R3)
// =============================================================================

// failingBackend fails one keyword and answers the others.
type failingBackend struct{ fail string }

func (failingBackend) Name() string { return "fake" }
func (b failingBackend) Search(_ context.Context, root, keyword string, _ []string) (BackendResult, error) {
	if keyword == b.fail {
		return BackendResult{}, errors.New("backend exploded")
	}
	return BackendResult{Hits: []KeywordHit{{FilePath: filepath.Join(root, keyword+".go"), Keyword: keyword, Line: 1, Column: 1, Count: 1}}}, nil
}

// Fixture 5: one keyword's search fails while another succeeds. The outcome
// is partial, the valid hits are kept, and the failed keyword is named and
// not cached.
func TestSearchKeywords_OneFailedKeywordIsPartial(t *testing.T) {
	cfg := DefaultSparseRetrieverConfig(t.TempDir())
	cfg.Backend = failingBackend{fail: "broken"}
	r := NewSparseRetriever(cfg)
	hits, outcome := r.SearchKeywords(context.Background(), &IssueKeywords{Primary: []string{"good", "broken"}})
	if outcome.Status != StatusPartial || outcome.Reason != ReasonBackendError {
		t.Fatalf("outcome = %s, want partial (backend_error)", outcome)
	}
	if len(hits) != 1 || hits[0].Keyword != "good" {
		t.Fatalf("the valid hits were not kept: %+v", hits)
	}
	if strings.Join(outcome.Incomplete, ",") != "broken" {
		t.Fatalf("incomplete = %v, want [broken]", outcome.Incomplete)
	}
	if _, ok := r.cache.Get("broken"); ok {
		t.Fatal("a failed keyword's partial result was cached as whole")
	}
	if _, ok := r.cache.Get("good"); !ok {
		t.Fatal("the whole result was not cached")
	}

	_, all := r.SearchKeywords(context.Background(), &IssueKeywords{Primary: []string{"broken"}})
	if all.Status != StatusUnavailable {
		t.Fatalf("every keyword failed with no hits: %s, want unavailable", all)
	}
}

// A canceled walk searched nothing: unavailable, with the cancellation as
// its reason, and nothing cached.
func TestSearchKeywords_CanceledWalkIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.go", []byte("package a // needle\n"))
	r := newBoundedRetriever(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, outcome := r.SearchKeywords(ctx, &IssueKeywords{Primary: []string{"needle"}})
	if outcome.Status != StatusUnavailable || outcome.Reason != ReasonCanceled {
		t.Fatalf("outcome = %s, want unavailable (canceled)", outcome)
	}
	if r.cache.Len() != 0 {
		t.Fatal("an unfinished walk was cached")
	}
}

// A keyword that reaches the per-keyword cap is an overflow: partial, and
// reported again when the cached result is reused.
func TestSearchKeywords_OverflowIsPartial(t *testing.T) {
	r := newBoundedRetriever(t, t.TempDir())
	domain, err := r.searchDomain()
	if err != nil {
		t.Fatal(err)
	}
	r.cache.Set("kw", keywordResult{hits: []KeywordHit{{FilePath: "a.go"}}, overflow: true}, r.cache.Begin(domain))
	_, outcome := r.SearchKeywords(context.Background(), &IssueKeywords{Primary: []string{"kw"}})
	if outcome.Status != StatusPartial || outcome.Reason != ReasonOverflow || outcome.CacheHits != 1 {
		t.Fatalf("outcome = %s, want partial (overflow) from the cache", outcome)
	}
}

func TestCacheDelta_LeavesNewerResultsAlone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		domain string
	}{
		{name: "same domain replacement", domain: "original"},
		{name: "new domain replacement", domain: "replacement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := NewKeywordHitCache(10, DefaultSparseRetrieverConfig(".").CacheTTL)
			old := KeywordHit{FilePath: "old.go"}
			if !cache.Set("quasar", keywordResult{hits: []KeywordHit{old}}, cache.Begin("original")) {
				t.Fatal("could not seed cache")
			}

			epoch, keys := cache.beginDelta()
			_, hits, missing, _ := cache.lookup("original", []string{"quasar"})
			if len(hits) != 0 || len(missing) != 1 {
				t.Errorf("pending evidence was admitted: hits %v, missing %v", hits, missing)
			}

			replacement := KeywordHit{FilePath: "current.go"}
			if !cache.Set("quasar", keywordResult{hits: []KeywordHit{replacement}}, cache.Begin(tc.domain)) {
				t.Fatal("could not publish replacement")
			}
			removed := func(hit KeywordHit) bool { return hit == replacement }
			cache.applyDelta(epoch, keys, removed, map[string][]KeywordHit{"quasar": {old}})
			_, hits, missing, _ = cache.lookup(tc.domain, []string{"quasar"})
			if len(hits) != 1 || hits[0] != replacement || len(missing) != 0 {
				t.Fatalf("obsolete delta changed the replacement: hits %v, missing %v", hits, missing)
			}
		})
	}
}

type invalidationBarrierBackend struct {
	started chan struct{}
	resume  chan struct{}
}

func (invalidationBarrierBackend) Name() string { return "barrier" }

func (b invalidationBarrierBackend) Search(ctx context.Context, _, keyword string, _ []string) (BackendResult, error) {
	close(b.started)
	select {
	case <-b.resume:
		return BackendResult{Hits: []KeywordHit{{FilePath: "cold.go", Keyword: keyword}}}, nil
	case <-ctx.Done():
		return BackendResult{}, ctx.Err()
	}
}

func TestSearchKeywords_DiscardsResultsWhenInvalidatedDuringScan(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultSparseRetrieverConfig(dir)
	backend := invalidationBarrierBackend{started: make(chan struct{}), resume: make(chan struct{})}
	cfg.Backend = backend
	r := NewSparseRetriever(cfg)
	domain, err := r.searchDomain()
	if err != nil {
		t.Fatal(err)
	}
	r.cache.Set("warm", keywordResult{hits: []KeywordHit{{FilePath: "warm.go", Keyword: "warm"}}}, r.cache.Begin(domain))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var hits []KeywordHit
	var outcome TierOutcome
	done := make(chan struct{})
	go func() {
		defer close(done)
		hits, outcome = r.SearchKeywords(ctx, &IssueKeywords{Primary: []string{"warm", "cold"}})
	}()
	select {
	case <-backend.started:
	case <-done:
		t.Fatalf("search skipped the cold scan: %v", outcome)
	}
	r.ApplyFileChanges("warm.go")
	close(backend.resume)
	<-done
	if len(hits) != 0 || outcome.Status != StatusUnavailable || outcome.Reason != ReasonWorkspaceChanged || len(outcome.Incomplete) != 2 {
		t.Fatalf("superseded search emitted results: hits %v, outcome %+v", hits, outcome)
	}
	if r.cache.Len() != 0 {
		t.Fatal("superseded cold scan repopulated the cache")
	}

	kernel := newSeedKernel(t)
	issueID := NewTaskIssueID()
	if err := kernel.LoadFacts(OutcomeFacts(issueID, []TierOutcome{outcome})); err != nil {
		t.Fatal(err)
	}
	caveats, err := Caveats(kernel, issueID)
	if err != nil {
		t.Fatal(err)
	}
	if brief := RenderBrief(nil, caveats); !strings.Contains(brief, "workspace changed") {
		t.Fatalf("invalidation caveat missing from policy brief: %q", brief)
	}
}

func TestCacheDelta_KeepsHitsFromUnchangedPaths(t *testing.T) {
	for _, tc := range []struct {
		name      string
		unchanged string
		changed   string
	}{
		{name: "same suffix", unchanged: "nested/alpha.go", changed: "alpha.go"},
		{name: "case distinction", unchanged: "alpha.go", changed: "Alpha.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "nested"), 0755); err != nil {
				t.Fatal(err)
			}
			unchanged := writeFile(t, dir, tc.unchanged, []byte("// quasar\n"))
			changed := writeFile(t, dir, tc.changed, []byte("// quasar\n"))
			unchangedInfo, err := os.Stat(unchanged)
			if err != nil {
				t.Fatal(err)
			}
			changedInfo, err := os.Stat(changed)
			if err != nil {
				t.Fatal(err)
			}
			if os.SameFile(unchangedInfo, changedInfo) {
				t.Skip("filesystem uses the same file for both spellings")
			}
			t.Chdir(dir)
			r := newBoundedRetriever(t, ".")
			keywords := &IssueKeywords{Primary: []string{"quasar"}}
			hits, _ := r.SearchKeywords(context.Background(), keywords)
			if len(hits) != 2 {
				t.Fatalf("setup found %v, want both paths", hits)
			}
			if err := os.Remove(changed); err != nil {
				t.Fatal(err)
			}
			r.ApplyFileChanges(tc.changed)
			hits, outcome := r.SearchKeywords(context.Background(), keywords)
			if len(hits) != 1 || hits[0].FilePath != filepath.FromSlash(tc.unchanged) || outcome.CacheHits != 1 {
				t.Fatalf("change erased unrelated evidence: hits %v, outcome %+v", hits, outcome)
			}
		})
	}
}

func TestCacheDelta_UpdatesAlternateCaseSpellingOnInsensitiveVolume(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "alpha.go", []byte("// quasar\n"))
	alternate := filepath.Join(dir, "Alpha.go")
	if _, err := os.Stat(alternate); errors.Is(err, os.ErrNotExist) {
		t.Skip("filesystem distinguishes case spellings")
	} else if err != nil {
		t.Fatal(err)
	}
	r := newBoundedRetriever(t, dir)
	if hits, _ := searchOne(t, r, "quasar"); len(hits) != 1 {
		t.Fatalf("baseline hits = %v", hits)
	}
	if err := os.Remove(alternate); err != nil {
		t.Fatal(err)
	}
	r.ApplyFileChanges(alternate)
	if hits, outcome := searchOne(t, r, "quasar"); len(hits) != 0 || outcome.CacheHits != 1 {
		t.Fatalf("deletion via %s left evidence for %s: hits %v, outcome %+v", alternate, path, hits, outcome)
	}
}
