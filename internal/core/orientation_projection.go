package core

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"

	"codenerd/internal/atomicfile"
	"codenerd/internal/mangle"

	"golang.org/x/sync/singleflight"
)

// The cache retains one parsed snapshot per projection path. Published entries
// are immutable. Each kernel receives its own argument and row slices.
type orientationProjectionCacheEntry struct {
	key [sha256.Size]byte
	parsedOrientationProjection
}

type parsedOrientationProjection struct {
	decls        string
	facts        []Fact
	usesZoneData bool
}

var (
	orientationProjectionCacheMu sync.Mutex
	orientationProjectionCache   = map[string]orientationProjectionCacheEntry{}
	orientationProjectionFlight  singleflight.Group
	orientationFileBuffers       = sync.Pool{New: func() any { return new(bytes.Buffer) }}
)

func cloneOrientationFacts(rows []Fact) []Fact {
	if rows == nil {
		return nil
	}
	var count int
	for _, row := range rows {
		count += len(row.Args)
	}
	out := make([]Fact, len(rows))
	args := make([]any, count)
	for i, row := range rows {
		n := copy(args, row.Args)
		out[i] = Fact{Predicate: row.Predicate, Args: args[:n:n]}
		args = args[n:]
	}
	return out
}

// readProjectionFile permits concurrent atomic replacement on Windows. The
// caller returns the buffer after it has consumed the bytes of this snapshot.
func readProjectionFile(path string) (*bytes.Buffer, error) {
	file, err := atomicfile.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	buffer := orientationFileBuffers.Get().(*bytes.Buffer)
	buffer.Reset()
	if _, err := buffer.ReadFrom(file); err != nil {
		orientationFileBuffers.Put(buffer)
		return nil, err
	}
	return buffer, nil
}

// loadOrientationProjection splits the orientation projection (.nerd/
// orientation/orientation.mg) into its declarations and its rows. The rows are
// returned as EDB facts, not program text: an incremental scan refreshes them
// with an exact retract (orient.RefreshResult.Apply), and a row compiled into
// the program is a clause no retract can remove, so every refresh would stack
// a new head, document digest and role on top of the stale ones.
func loadOrientationProjection(path string) (string, []Fact, error) {
	buffer, err := readProjectionFile(path)
	if err != nil {
		return "", nil, err
	}
	defer orientationFileBuffers.Put(buffer)
	body := buffer.Bytes()
	key := sha256.Sum256(body)
	// Concurrent boots can span a refresh. Only readers of the same path
	// and source bytes can share a parse independent of named timezones.
	v, err, shared := orientationProjectionFlight.Do(path+"\x00"+string(key[:]), func() (any, error) {
		orientationProjectionCacheMu.Lock()
		entry, found := orientationProjectionCache[path]
		orientationProjectionCacheMu.Unlock()
		if found && entry.key == key {
			return entry, nil
		}
		projection, err := cachedProjectionParse(projectionCachePath(path), key, func() (parsedOrientationProjection, error) {
			return parseProjectionText(path, body)
		})
		entry = orientationProjectionCacheEntry{key: key, parsedOrientationProjection: projection}
		if err == nil && !projection.usesZoneData {
			orientationProjectionCacheMu.Lock()
			orientationProjectionCache[path] = entry
			orientationProjectionCacheMu.Unlock()
		}
		return entry, err
	})
	projection := v.(orientationProjectionCacheEntry).parsedOrientationProjection
	if projection.usesZoneData && shared {
		// A result (or error) that depended on zone files belongs to its
		// own read. Only an unshared evaluation can be returned directly.
		projection, err = parseProjectionText(path, body)
	}
	if err != nil {
		return "", nil, err
	}
	return projection.decls, cloneOrientationFacts(projection.facts), nil
}

// parseProjectionText splits the projection text into its declarations and
// parses its rows, which must all be ground facts.
func parseProjectionText(path string, body []byte) (parsedOrientationProjection, error) {
	var decls, rows strings.Builder
	rowCount := 0
	for _, line := range strings.Split(string(body), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "" || strings.HasPrefix(trimmed, "#"):
			continue
		case strings.HasPrefix(trimmed, "Decl "):
			decls.WriteString(trimmed)
			decls.WriteString("\n")
		default:
			rows.WriteString(trimmed)
			rows.WriteString("\n")
			rowCount++
		}
	}
	declarations := decls.String()
	if declarations != "" {
		unit, err := parseUnit(strings.NewReader(declarations))
		if err != nil {
			return parsedOrientationProjection{}, fmt.Errorf("orientation projection %s declarations: %w", path, err)
		}
		if len(unit.Clauses) != 0 {
			return parsedOrientationProjection{}, fmt.Errorf("orientation projection %s: declarations contain clauses", path)
		}
	}
	if rowCount == 0 {
		return parsedOrientationProjection{decls: declarations}, nil
	}
	var evaluation mangle.GroundSourceEvaluation
	facts, err := parseGroundSourceFacts(rows.String(), false, evaluation.Eval)
	if err != nil {
		return parsedOrientationProjection{usesZoneData: evaluation.UsesZoneData}, fmt.Errorf("orientation projection %s: %w", path, err)
	}
	if len(facts) != rowCount {
		return parsedOrientationProjection{}, fmt.Errorf("orientation projection %s: %d of %d rows are ground facts; the projection carries rows only", path, len(facts), rowCount)
	}
	return parsedOrientationProjection{decls: declarations, facts: facts, usesZoneData: evaluation.UsesZoneData}, nil
}
