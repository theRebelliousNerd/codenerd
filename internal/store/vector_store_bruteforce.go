package store

import (
	"cmp"
	"container/heap"
	"database/sql"
	"fmt"
	"slices"

	"codenerd/internal/embedding"
	"codenerd/internal/logging"
)

type vectorCandidate struct {
	entry      VectorEntry
	similarity float64
}

func compareVectorCandidates(a, b vectorCandidate) int {
	if score := cmp.Compare(b.similarity, a.similarity); score != 0 {
		return score
	}
	return cmp.Compare(a.entry.ID, b.entry.ID)
}

// vectorTopK keeps the worst retained candidate at its root, so a better row
// replaces it without retaining the rest of the scanned vector payloads.
type vectorTopK []vectorCandidate

func (h vectorTopK) Len() int           { return len(h) }
func (h vectorTopK) Less(i, j int) bool { return compareVectorCandidates(h[i], h[j]) > 0 }
func (h vectorTopK) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *vectorTopK) Push(value any)    { *h = append(*h, value.(vectorCandidate)) }
func (h *vectorTopK) Pop() any {
	last := len(*h) - 1
	value := (*h)[last]
	(*h)[last] = vectorCandidate{}
	*h = (*h)[:last]
	return value
}

// bruteForceRowsToEntries scans every eligible row while keeping a bounded
// exact top K. All fallback entry points use the same ranking and validation.
func bruteForceRowsToEntries(rows *sql.Rows, queryEmbedding []float32, limit int, keep func(VectorEntry) bool) ([]VectorEntry, error) {
	if limit <= 0 {
		return []VectorEntry{}, nil
	}
	var candidates vectorTopK

	var embeddingVec []float32
	for rows.Next() {
		var entry VectorEntry
		var embeddingJSON, metaJSON sql.RawBytes

		if err := rows.Scan(&entry.ID, &entry.Content, &embeddingJSON, &metaJSON, &entry.CreatedAt); err != nil {
			continue
		}

		if keep != nil {
			entry.Metadata = decodeRowMetadata(entry.ID, metaJSON)
			if !keep(entry) {
				continue
			}
		}

		var parseErr error
		embeddingVec, parseErr = fastParseVectorJSON(embeddingJSON, embeddingVec)
		if parseErr != nil {
			continue
		}

		similarity, err := embedding.CosineSimilarity(queryEmbedding, embeddingVec)
		if err != nil {
			continue
		}

		candidate := vectorCandidate{entry: entry, similarity: similarity}
		if len(candidates) == limit && compareVectorCandidates(candidate, candidates[0]) >= 0 {
			continue
		}
		if keep == nil {
			candidate.entry.Metadata = decodeRowMetadata(entry.ID, metaJSON)
		}
		if len(candidates) < limit {
			heap.Push(&candidates, candidate)
		} else {
			candidates[0] = candidate
			heap.Fix(&candidates, 0)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	slices.SortFunc(candidates, compareVectorCandidates)

	results := make([]VectorEntry, len(candidates))
	for i, c := range candidates {
		results[i] = c.entry
		if results[i].Metadata == nil {
			results[i].Metadata = make(map[string]any)
		}
		results[i].Metadata["similarity"] = c.similarity
	}
	return results, nil
}

// bruteForceBaseQuery selects the rows a query embedded in one space may be
// compared with (bound argument: the space). The indexed path applies the same
// gate through vecEligibleRowidFilter, so the two paths rank the same rows.
const bruteForceBaseQuery = "SELECT id, content, embedding, metadata, created_at FROM vectors WHERE " + vectorEligibleClause

// vectorRecallBruteForce is the fallback cosine similarity search.
func (s *LocalStore) vectorRecallBruteForce(queryText string, q semanticQuery, limit int) ([]VectorEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.noteExcludedLocked(q.space)

	rows, err := s.db.Query(bruteForceBaseQuery, q.space)
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to query vectors: %v", err)
		return nil, err
	}
	defer rows.Close()

	results, err := bruteForceRowsToEntries(rows, q.vec, limit, nil)
	if err != nil {
		return nil, err
	}

	if len(results) > 0 {
		logging.Store("VECTOR QUERY [brute-force] -> %d results (top match dist: %.4f | '%.30s...')", len(results), 1-results[0].Metadata["similarity"].(float64), results[0].Content)
	} else {
		logging.Store("VECTOR QUERY [brute-force] -> 0 results returned")
	}
	return results, nil
}

// vectorRecallBruteForceByPaths is the fallback cosine similarity search with path filtering.
func (s *LocalStore) vectorRecallBruteForceByPaths(queryText string, q semanticQuery, limit int, allowedPaths []string) ([]VectorEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.noteExcludedLocked(q.space)

	queryStr, args := buildPathFilteredQuery(q.space, allowedPaths)
	rows, err := s.db.Query(queryStr, args...)
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to query path-filtered vectors: %v", err)
		return nil, err
	}
	defer rows.Close()

	return bruteForceRowsToEntries(rows, q.vec, limit, nil)
}

// vectorRecallBruteForceFiltered is the fallback cosine similarity search with metadata filtering.
func (s *LocalStore) vectorRecallBruteForceFiltered(queryText string, q semanticQuery, limit int, metaKey string, metaValue any) ([]VectorEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.noteExcludedLocked(q.space)

	queryStr := bruteForceBaseQuery
	var rows *sql.Rows
	var err error

	// The prefilter uses json_extract, matching the ANN path and the count
	// helpers. It used to be `metadata LIKE '%"key":"value"%'`, which silently
	// dropped every row whose value is not a JSON string: a numeric {"n": 5}
	// never matches '%"n":"5"%', so filtered brute-force search lost numeric
	// rows the ANN path found.
	if metaKey != "" && metaValue != nil {
		path := fmt.Sprintf(`$."%s"`, metaKey)
		rows, err = s.db.Query(queryStr+" AND json_extract(metadata, ?) = ?", q.space, path, metaValue)
	} else {
		rows, err = s.db.Query(queryStr, q.space)
	}
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to query vectors: %v", err)
		return nil, err
	}
	defer rows.Close()

	return bruteForceRowsToEntries(rows, q.vec, limit, func(e VectorEntry) bool {
		return matchesMetadata(e.Metadata, metaKey, metaValue)
	})
}

// filterByContentType filters vector entries by content_type metadata field.
func filterByContentType(entries []VectorEntry, contentType string) []VectorEntry {
	out := make([]VectorEntry, 0, len(entries))
	for _, e := range entries {
		if e.Metadata != nil {
			if ct, ok := e.Metadata["content_type"].(string); ok && ct == contentType {
				out = append(out, e)
			}
		}
	}
	return out
}
