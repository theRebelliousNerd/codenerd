package retrieval

import (
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"codenerd/internal/logging"
)

// RelevanceJudge rates, for each candidate file, the probability that reading
// it helps with the request (turnjudge.RelevanceJudge asks Jev). It enhances
// Tier 2's keyword ranking: the judge sees a wider pool than the tier keeps,
// the most relevant files are kept, and a file it judges irrelevant is left
// out. A failed judgment is no evidence: the keyword ranking stands.
type RelevanceJudge interface {
	Relevance(ctx context.Context, request string, files []RelevanceCandidate) (map[string]float64, error)
}

// RelevanceCandidate is one file as the judge sees it.
type RelevanceCandidate struct {
	Path     string
	Keywords []string
	// Excerpt is the file's head, for judging only; the file itself is never
	// cut. ExcerptOf says how much of the file it is.
	Excerpt   string
	ExcerptOf int
}

// JudgedFile is one Tier 2 candidate's relevance judgment.
type JudgedFile struct {
	FilePath    string
	Probability float64
	Kept        bool
}

// judgeTier2 reorders ranked by the judge's probability (keyword score breaks
// ties) and drops candidates at or below drop. It returns the reordered
// candidates and every judgment; on a failed judgment, ranked unchanged.
func (b *TieredContextBuilder) judgeTier2(ctx context.Context, request string, ranked []CandidateFile, addedFiles map[string]bool) ([]CandidateFile, []JudgedFile) {
	var pool []CandidateFile
	var asks []RelevanceCandidate
	for _, c := range ranked {
		if addedFiles[c.FilePath] {
			continue
		}
		pool = append(pool, c)
		asks = append(asks, b.relevanceCandidate(c))
	}
	if len(pool) == 0 {
		return ranked, nil
	}
	probs, err := b.relevance.Relevance(ctx, request, asks)
	if err != nil {
		logging.Context("TieredContextBuilder: relevance judgment failed, keyword ranking stands: %v", err)
		return ranked, nil
	}
	probability := func(path string) (float64, bool) {
		p, ok := probs[path]
		return p, ok && !math.IsNaN(p) && p >= 0 && p <= 1
	}
	sort.SliceStable(pool, func(i, k int) bool {
		p, ok := probability(pool[i].FilePath)
		q, otherOK := probability(pool[k].FilePath)
		return ok && (!otherOK || p > q)
	})
	var kept []CandidateFile
	judged := make([]JudgedFile, 0, len(pool))
	for _, c := range pool {
		p, ok := probability(c.FilePath)
		keep := !ok || p > b.relevanceDrop
		if ok {
			judged = append(judged, JudgedFile{FilePath: c.FilePath, Probability: p, Kept: keep})
		}
		if keep {
			kept = append(kept, c)
		}
	}
	logging.Context("TieredContextBuilder: relevance judged %d Tier 2 candidates, %d kept", len(judged), len(kept))
	return kept, judged
}

func (b *TieredContextBuilder) relevanceCandidate(c CandidateFile) RelevanceCandidate {
	rc := RelevanceCandidate{Path: c.FilePath, Keywords: c.Keywords}
	path := c.FilePath
	if !filepath.IsAbs(path) {
		path = filepath.Join(b.workDir, path)
	}
	file, err := os.Open(path)
	if err != nil {
		return rc
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return rc
	}
	var source io.Reader = file
	if b.relevanceHead > 0 {
		source = io.LimitReader(file, int64(b.relevanceHead))
	}
	data, err := io.ReadAll(source)
	if err != nil {
		return rc
	}
	rc.ExcerptOf = max(int(info.Size()), len(data))
	rc.Excerpt = string(data)
	if b.relevanceHead > 0 && len(data) == b.relevanceHead {
		rc.Excerpt = strings.ToValidUTF8(rc.Excerpt, "")
	}
	return rc
}
