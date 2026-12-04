package retrieval

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"codenerd/internal/embedding"
	"codenerd/internal/logging"
)

// =============================================================================
// TIER 4: SEMANTIC EXPANSION
// =============================================================================
//
// Tier 4 ranks workspace files by vector similarity to the issue. It is
// optional on purpose: a session with no embedding backend running must still
// build a context, so an absent, failing or empty searcher falls through to
// the definition scan rather than emptying the tier.
//
// Embedding the corpus is not the turn's job. One searcher serves the process
// (built at boot, internal/system), warms the whole corpus in the background,
// and keeps every vector in a FileVectorStore keyed by content digest and
// embedding space, so a new process starts warm and an edit re-embeds only the
// files it changed. A turn embeds its query, embeds any changed file nobody
// else is already embedding, and ranks.

// SemanticMatch is one vector-similarity hit.
type SemanticMatch struct {
	FilePath string
	// Score is a signed cosine similarity in [-1, 1].
	Score float64
}

// SemanticResult is one similarity search: its matches and what it covered.
type SemanticResult struct {
	Matches []SemanticMatch
	// Eligible is how many files the corpus rule admits (source files, Go
	// tests excluded) that have text to embed; Covered is how many were
	// ranked. Covered below Eligible means part of the corpus had no vector
	// yet: Pending of them are being embedded by the background warm-up, and
	// Incomplete says what stopped the rest.
	Eligible int
	Covered  int
	Pending  int
	// Incomplete is the error or mismatch that left part of the corpus
	// unranked ("" when none did).
	Incomplete string
}

// SemanticSearcher ranks workspace files by semantic similarity to a query.
type SemanticSearcher interface {
	SimilarFiles(ctx context.Context, query string, limit int) (SemanticResult, error)
}

// Embedder is the slice of an embedding engine this package needs.
// embedding.EmbeddingEngine satisfies it; the narrow form keeps the dependency
// fakeable in tests that must not reach a live endpoint. Name is the embedding
// space a vector belongs to (internal/store/vector_identity.go): vectors from
// different spaces are never compared or shared.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
	EmbedBatch(ctx context.Context, texts []string) ([][]float32, error)
	Name() string
}

const (
	// semanticHeadBytes is how much of each file is embedded. Package docs,
	// imports and the first declarations carry most of a file's topic.
	semanticHeadBytes = 4 << 10

	// semanticEmbedChunkSize bounds one EmbedBatch call. Chunks are kept as
	// they complete: a budget expiring mid-corpus keeps the vectors already
	// paid for instead of restarting from zero.
	semanticEmbedChunkSize = 32
)

// EmbeddingSemanticSearcher implements SemanticSearcher over an embedding
// engine, the workspace source tree and an optional persistent vector store.
type EmbeddingSemanticSearcher struct {
	engine    Embedder
	workDir   string
	headBytes int
	// store persists vectors across processes; nil keeps them in memory
	// only. The searcher owns it and closes it in Close.
	store *FileVectorStore

	// mu guards vectors and inflight; it is never held across IO or an
	// embedding call.
	mu sync.Mutex
	// vectors is keyed by path and holds the digest and space of the exact
	// head bytes the vector represents: a hit needs both, so an edited file
	// or a changed model is embedded again and never ranked by stale text.
	vectors map[string]cachedVector
	// inflight are the heads some caller is embedding. Warm waits for them;
	// a turn does not (it counts them as not yet covered).
	inflight map[vectorKey]chan struct{}
}

type cachedVector struct {
	digest string
	space  string
	vec    []float32
}

type vectorKey struct{ path, digest, space string }

// NewEmbeddingSemanticSearcher builds a Tier 4 searcher over the given engine.
// store may be nil (vectors live for the searcher's lifetime only). Returns
// nil when no engine is supplied, so callers get the heuristic fallback.
func NewEmbeddingSemanticSearcher(engine Embedder, workDir string, store *FileVectorStore) *EmbeddingSemanticSearcher {
	if engine == nil {
		return nil
	}
	if workDir == "" {
		workDir = "."
	}
	return &EmbeddingSemanticSearcher{
		engine:    engine,
		workDir:   workDir,
		headBytes: semanticHeadBytes,
		store:     store,
		vectors:   make(map[string]cachedVector),
		inflight:  make(map[vectorKey]chan struct{}),
	}
}

// Close releases the persistent store, if any.
func (s *EmbeddingSemanticSearcher) Close() error {
	if s == nil {
		return nil
	}
	return s.store.Close()
}

// Warm embeds every corpus file that has no vector at its current content,
// off the turn's path: the persistent store answers what earlier processes
// embedded, and only new or edited files reach the engine. After a complete
// pass the store is trimmed to the files as they are now. Safe to run beside
// queries and to re-run: it waits for heads another caller is embedding
// instead of paying for them twice.
func (s *EmbeddingSemanticSearcher) Warm(ctx context.Context) (WarmReport, error) {
	var report WarmReport
	if s == nil || s.engine == nil {
		return report, nil
	}
	paths, err := s.corpus(ctx)
	if err != nil {
		return report, err
	}
	s.forget(paths)
	cv, err := s.vectorsFor(ctx, paths, true, 0)
	report.Eligible = cv.heads
	report.Covered = len(cv.vecs)
	report.Embedded = cv.embedded
	report.Stored = cv.stored
	if err != nil {
		return report, err
	}
	if cv.unusable > 0 {
		return report, unusableFileVectors(cv.unusable)
	}
	space := strings.TrimSpace(s.engine.Name())
	if s.store != nil && space != "" {
		removed, rerr := s.store.Retain(ctx, space, cv.digests)
		report.Pruned = removed
		if rerr != nil {
			return report, rerr
		}
	}
	return report, nil
}

// WarmReport is what one Warm pass did.
type WarmReport struct {
	// Eligible includes files with text and source candidates whose contents
	// could not be confirmed. Covered counts files that hold a vector now.
	Eligible, Covered int
	// Embedded is distinct heads successfully embedded, Stored counts files
	// served by the persistent store, and Pruned counts removed cache rows.
	Embedded, Stored, Pruned int
}

// SimilarFiles embeds the query and cosine-ranks the workspace corpus against
// it, reporting how much of the eligible corpus the ranking covered.
func (s *EmbeddingSemanticSearcher) SimilarFiles(ctx context.Context, query string, limit int) (SemanticResult, error) {
	var result SemanticResult
	if s == nil || s.engine == nil {
		return result, nil
	}
	if strings.TrimSpace(query) == "" {
		return result, nil
	}
	if limit <= 0 {
		limit = 10
	}

	queryVec, err := s.engine.Embed(ctx, query)
	if err != nil {
		return result, fmt.Errorf("embedding query: %w", err)
	}
	if len(queryVec) == 0 {
		return result, fmt.Errorf("embedding query: backend returned an empty vector")
	}
	if !usableSemanticVector(queryVec) {
		return result, fmt.Errorf("embedding query: backend returned an unusable vector (non-finite or zero magnitude)")
	}

	paths, err := s.corpus(ctx)
	result.Eligible = len(paths)
	if err != nil {
		return result, err
	}
	s.forget(paths)
	if len(paths) == 0 {
		return result, nil
	}

	cv, err := s.vectorsFor(ctx, paths, false, len(queryVec))
	result.Eligible = cv.heads
	result.Pending = cv.pending
	var reasons []string
	if err != nil {
		if len(cv.vecs) == 0 {
			result.Incomplete = err.Error()
			return result, err
		}
		// A budget can expire with most of the corpus embedded. Ranking the
		// vectors we hold is strictly better than pretending Tier 4 found
		// nothing; the remainder is embedded by the next caller.
		reasons = append(reasons, err.Error())
	}
	if cv.mismatched > 0 {
		reasons = append(reasons, fmt.Sprintf("%d vectors did not match the query's dimension", cv.mismatched))
	}
	result.Matches, result.Covered, result.Incomplete = rankSemanticFiles(queryVec, cv.vecs, limit, cv.unusable, reasons)
	if result.Covered < result.Eligible {
		logging.Context("TieredContextBuilder: semantic tier ranked %d/%d files (%d still embedding in the background) %s", result.Covered, result.Eligible, result.Pending, result.Incomplete)
	}
	return result, nil
}

func rankSemanticFiles(query []float32, vectors map[string][]float32, limit, unusable int, reasons []string) ([]SemanticMatch, int, string) {
	// For the usual small turn budget, keep only the best prefix; for larger
	// budgets, sorting avoids repeatedly shifting a long slice.
	const maxSortedPrefix = 32
	bounded := limit <= maxSortedPrefix && limit < len(vectors)
	capacity := len(vectors)
	if bounded {
		capacity = limit
	}
	matches := make([]SemanticMatch, 0, capacity)
	var covered, mismatched int
	for path, vec := range vectors {
		if len(vec) != len(query) {
			mismatched++
			continue
		}
		sim, err := embedding.CosineSimilarity(query, vec)
		if err != nil {
			unusable++
			continue
		}
		covered++
		match := SemanticMatch{FilePath: path, Score: sim}
		if !bounded {
			matches = append(matches, match)
			continue
		}
		if len(matches) == limit && compareSemanticMatches(match, matches[limit-1]) >= 0 {
			continue
		}
		index, _ := slices.BinarySearchFunc(matches, match, compareSemanticMatches)
		if len(matches) == limit {
			matches = matches[:limit-1]
		}
		matches = slices.Insert(matches, index, match)
	}
	if mismatched > 0 {
		reasons = append(reasons, fmt.Sprintf("%d vectors did not match the query's dimension", mismatched))
	}
	if unusable > 0 {
		reasons = append(reasons, unusableFileVectors(unusable).Error())
	}
	if !bounded {
		slices.SortFunc(matches, compareSemanticMatches)
		matches = matches[:min(limit, len(matches))]
	}
	return matches, covered, strings.Join(reasons, "; ")
}

func compareSemanticMatches(a, b SemanticMatch) int {
	if a.Score != b.Score {
		return cmp.Compare(b.Score, a.Score)
	}
	return cmp.Compare(a.FilePath, b.FilePath)
}

func usableSemanticVector(vec []float32) bool {
	nonzero := false
	for _, value := range vec {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return false
		}
		nonzero = nonzero || value != 0
	}
	return nonzero
}

func unusableFileVectors(count int) error {
	return fmt.Errorf("%d file vectors were unusable (empty, non-finite, or zero magnitude)", count)
}

// forget drops the in-memory vectors of files no longer in the corpus, so the
// cache is bounded by the corpus, not by every file ever embedded.
func (s *EmbeddingSemanticSearcher) forget(paths []string) {
	keep := make(map[string]bool, len(paths))
	for _, p := range paths {
		keep[p] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for p := range s.vectors {
		if !keep[p] {
			delete(s.vectors, p)
		}
	}
}

// corpus lists every source file eligible for embedding, sorted. There is no
// cap: with vectors persisted and embedded off the turn, the whole corpus is
// affordable, and a sample left files no query could ever reach.
func (s *EmbeddingSemanticSearcher) corpus(ctx context.Context) ([]string, error) {
	mem, err := membershipFor(s.workDir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errMembership, err)
	}
	var paths []string
	err = filepath.WalkDir(s.workDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return filepath.SkipAll
		}
		member, admErr := mem.Admit(path, d.IsDir())
		if admErr != nil {
			return admErr
		}
		if !member || d.IsDir() {
			return nil
		}
		if !isSemanticSourceFile(path) {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	return paths, ctx.Err()
}

// corpusVectors is what vectorsFor found for a set of paths.
type corpusVectors struct {
	// vecs holds a vector per path at its current content.
	vecs map[string][]float32
	// digests is every current head digest read, embedded or not: the set a
	// complete pass keeps in the store.
	digests map[string]bool
	// heads counts files with text and source candidates whose contents could
	// not be confirmed (known blank and binary files are excluded).
	heads int
	// pending counts heads another caller was embedding that this one did
	// not wait for.
	pending int
	// unusable counts invalid vectors returned by this pass's embedding batches.
	unusable int
	// mismatched counts fresh vectors rejected by the current query dimension.
	mismatched int
	// embedded heads reached the engine; stored ones came from the store.
	embedded, stored int
}

// vectorsFor returns embeddings for the given paths at their current heads.
// Memory answers first, then the persistent store; only the rest reach the
// engine, in chunks kept (in memory and in the store) as each completes. A
// head another caller is embedding is waited for when wait is set and
// counted as pending otherwise. On error it returns every vector it holds
// beside the error, so the caller can rank a partial corpus rather than none.
// A nonzero dimension comes from the current query. A mismatched cache
// entry is a miss, and only a compatible replacement can become a query hit.
func (s *EmbeddingSemanticSearcher) vectorsFor(ctx context.Context, paths []string, wait bool, dimension int) (corpusVectors, error) {
	cv := corpusVectors{vecs: make(map[string][]float32, len(paths)), digests: make(map[string]bool, len(paths))}
	space := strings.TrimSpace(s.engine.Name())
	fits := func(vec []float32) bool {
		return dimension == 0 || len(vec) == dimension
	}

	// Read every head first, outside the lock: the digest is the cache key.
	type head struct{ path, text, digest string }
	heads := make([]head, 0, len(paths))
	var firstReadErr error
	var failedReads int
	readError := func() error {
		if firstReadErr == nil {
			return nil
		}
		return fmt.Errorf("read %d semantic source heads: %w", failedReads, firstReadErr)
	}
	for i, p := range paths {
		if err := ctx.Err(); err != nil {
			cv.heads = len(heads) + failedReads + len(paths) - i
			return cv, errors.Join(readError(), err)
		}
		text, err := readHead(p, s.headBytes)
		if err != nil {
			failedReads++
			if firstReadErr == nil {
				firstReadErr = fmt.Errorf("%s: %w", p, err)
			}
			continue
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		sum := sha256.Sum256([]byte(text))
		h := head{path: p, text: text, digest: hex.EncodeToString(sum[:])}
		heads = append(heads, h)
		cv.digests[h.digest] = true
	}
	cv.heads = len(heads) + failedReads

	var owned, waits []head
	s.mu.Lock()
	for _, h := range heads {
		if v, ok := s.vectors[h.path]; ok && v.digest == h.digest && v.space == space && fits(v.vec) {
			cv.vecs[h.path] = v.vec
			continue
		}
		key := vectorKey{h.path, h.digest, space}
		if _, busy := s.inflight[key]; busy {
			if wait {
				waits = append(waits, h)
			} else {
				cv.pending++
			}
			continue
		}
		s.inflight[key] = make(chan struct{})
		owned = append(owned, h)
	}
	s.mu.Unlock()

	// release ends this caller's claim on hs and wakes waiters. The caller
	// holds s.mu, just as it does for keep.
	release := func(hs []head) {
		for _, h := range hs {
			key := vectorKey{h.path, h.digest, space}
			if ch, ok := s.inflight[key]; ok {
				close(ch)
				delete(s.inflight, key)
			}
		}
	}
	keep := func(h head, vec []float32) {
		s.vectors[h.path] = cachedVector{digest: h.digest, space: space, vec: vec}
		cv.vecs[h.path] = vec
	}

	// Group owned paths by digest within this pass. Inflight ownership stays
	// per path so concurrent searches and warm-ups still observe each file.
	var groups [][]head
	groupIndex := make(map[string]int, len(owned))
	for i, h := range owned {
		index, ok := groupIndex[h.digest]
		if !ok {
			groupIndex[h.digest] = len(groups)
			// Borrow the representative's slot until another path shares
			// this digest. The capped slice prevents overwriting owned.
			groups = append(groups, owned[i:i+1:i+1])
			continue
		}
		groups[index] = append(groups[index], h)
	}

	// The persistent store answers what any earlier process embedded.
	if s.store != nil && space != "" && len(groups) > 0 {
		digests := make([]string, 0, len(groups))
		for _, group := range groups {
			digests = append(digests, group[0].digest)
		}
		stored, err := s.store.Load(ctx, space, digests)
		if err != nil {
			logging.Get(logging.CategoryContext).Warn("semantic tier: file vector store unreadable, embedding instead: %v", err)
		}
		misses := groups[:0]
		s.mu.Lock()
		for _, group := range groups {
			if vec, ok := stored[group[0].digest]; ok && fits(vec) {
				for _, h := range group {
					keep(h, vec)
				}
				cv.stored += len(group)
				release(group)
			} else {
				misses = append(misses, group)
			}
		}
		s.mu.Unlock()
		groups = misses
	}

	var embedErr error
	for start := 0; start < len(groups); start += semanticEmbedChunkSize {
		end := min(start+semanticEmbedChunkSize, len(groups))
		chunk := groups[start:end]
		texts := make([]string, 0, len(chunk))
		for _, group := range chunk {
			texts = append(texts, group[0].text)
		}
		vecs, err := s.engine.EmbedBatch(ctx, texts)
		if err == nil && len(vecs) != len(texts) {
			err = fmt.Errorf("embedding backend returned %d vectors for %d distinct heads", len(vecs), len(texts))
		}
		if err != nil {
			embedErr = fmt.Errorf("embedding workspace heads %d-%d of %d: %w", start, end-1, len(groups), err)
			s.mu.Lock()
			for _, group := range groups[start:] {
				release(group)
			}
			s.mu.Unlock()
			break
		}
		fresh := make(map[string][]float32, len(chunk))
		s.mu.Lock()
		for i, group := range chunk {
			if !usableSemanticVector(vecs[i]) {
				cv.unusable += len(group)
				continue
			}
			if !fits(vecs[i]) {
				cv.mismatched += len(group)
				continue
			}
			for _, h := range group {
				keep(h, vecs[i])
			}
			fresh[group[0].digest] = vecs[i]
		}
		s.mu.Unlock()
		cv.embedded += len(fresh)
		if s.store != nil && space != "" {
			if err := s.store.Save(ctx, space, fresh); err != nil {
				logging.Get(logging.CategoryContext).Warn("semantic tier: %d vectors not persisted, the next process embeds them again: %v", len(fresh), err)
			}
		}
		s.mu.Lock()
		for _, group := range chunk {
			release(group)
		}
		s.mu.Unlock()
	}

	for _, h := range waits {
		s.mu.Lock()
		ch := s.inflight[vectorKey{h.path, h.digest, space}]
		s.mu.Unlock()
		if ch != nil {
			select {
			case <-ch:
			case <-ctx.Done():
				return cv, errors.Join(readError(), embedErr, ctx.Err())
			}
		}
		s.mu.Lock()
		if v, ok := s.vectors[h.path]; ok && v.digest == h.digest && v.space == space && fits(v.vec) {
			cv.vecs[h.path] = v.vec
		} else if embedErr == nil {
			embedErr = fmt.Errorf("embedding %s failed in a concurrent pass", h.path)
		}
		s.mu.Unlock()
	}
	return cv, errors.Join(readError(), embedErr)
}

func readHead(path string, n int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	buf := make([]byte, n)
	read, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return "", err
	}
	buf = buf[:read]
	if isBinaryContent(buf) {
		return "", nil
	}
	return string(buf), nil
}

var semanticSourceExts = map[string]bool{
	".go": true, ".py": true, ".js": true, ".ts": true, ".tsx": true, ".jsx": true,
	".rs": true, ".java": true, ".kt": true, ".rb": true, ".c": true, ".h": true,
	".cpp": true, ".hpp": true, ".cs": true, ".swift": true, ".php": true,
	".vue": true, ".svelte": true, ".scala": true, ".mg": true,
}

func isSemanticSourceFile(path string) bool {
	if strings.HasSuffix(path, "_test.go") {
		return false
	}
	return semanticSourceExts[strings.ToLower(filepath.Ext(path))]
}

// semanticMatchFiles converts vector hits into Tier 4 context files. Split out
// so the fallback path and the embedding path produce identical shapes.
func semanticMatchFiles(matches []SemanticMatch, max int, addedFiles map[string]bool) []ContextFile {
	var files []ContextFile
	for _, m := range matches {
		if len(files) >= max {
			break
		}
		if m.FilePath == "" || addedFiles[m.FilePath] {
			continue
		}
		if _, err := os.Stat(m.FilePath); err != nil {
			continue
		}
		addedFiles[m.FilePath] = true

		score := m.Score
		if score < 0 {
			score = 0
		}
		if score > 1 {
			score = 1
		}
		files = append(files, ContextFile{
			FilePath:        m.FilePath,
			Tier:            4,
			RelevanceScore:  score,
			SelectionReason: fmt.Sprintf("Semantically similar to the issue (%.2f)", score),
		})
	}
	if len(files) > 0 {
		logging.Context("TieredContextBuilder: Tier 4 - %d files from embedding similarity", len(files))
	}
	return files
}
