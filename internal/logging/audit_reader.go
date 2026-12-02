package logging

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Reading the audit log back is what makes `nerd transparency` and
// `nerd glassbox` truthful.
//
// Those commands used to query four kernel predicates — route_to,
// shard_routing, tool_invocation, file_state — that have no producer anywhere
// in the repo: the only occurrences of those strings are the queries
// themselves. Worse, the kernel facts that DO record decisions (user_intent,
// next_action, permitted) are session-scoped and die with the process, so a
// separate CLI invocation could never see a previous run's reasoning even with
// the right predicate names.
//
// The durable record already exists and is already being written: the audit
// log, one JSON object per line, each carrying a pre-formatted Mangle fact.
// These commands just never read it.

// ErrNoAuditLog reports that no audit log exists to read. Audit logging is
// gated on debug mode (see InitAudit), so its absence usually means
// logging.debug_mode is off rather than that nothing happened — a distinction
// the caller must be able to draw before telling the user "nothing recorded".
var ErrNoAuditLog = fmt.Errorf("no audit log found (audit logging requires logging.debug_mode)")

// AuditLogsDir returns the directory audit logs are written to, or "" if
// logging has not been initialized with a workspace.
func AuditLogsDir() string {
	configMu.RLock()
	defer configMu.RUnlock()
	return logsDir
}

// LatestAuditLogPath returns the most recent audit log file. run-prefixed audit
// filenames are lexically chronological because the UTC timestamp is the leading
// component, so lexical order is chronological order.
func LatestAuditLogPath() (string, error) {
	dir := AuditLogsDir()
	if dir == "" {
		return "", ErrNoAuditLog
	}

	matches, err := filepath.Glob(filepath.Join(dir, "*_audit.log"))
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", ErrNoAuditLog
	}

	sort.Strings(matches)
	return matches[len(matches)-1], nil
}

// ReadRecentAuditEvents returns the newest events whose type is in eventTypes,
// oldest first, capped at limit. An empty eventTypes matches every event.
//
// Match the decoded top-level event type. Only the newest limit matching
// events are retained.
func ReadRecentAuditEvents(path string, eventTypes []AuditEventType, limit int) ([]AuditEvent, error) {
	if limit <= 0 {
		return nil, nil
	}

	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoAuditLog
		}
		return nil, err
	}
	defer f.Close()

	allowed := make(map[AuditEventType]struct{}, len(eventTypes))
	quotedTypes := make([][]byte, 0, len(eventTypes))
	for _, t := range eventTypes {
		allowed[t] = struct{}{}
		if t != "" && strings.IndexFunc(string(t), func(c rune) bool {
			return c != '_' && (c < 'a' || c > 'z')
		}) == -1 {
			quotedTypes = append(quotedTypes, []byte(`"`+t+`"`))
		}
	}
	if len(quotedTypes) != len(eventTypes) {
		quotedTypes = nil
	}

	// Ring buffer: the newest `limit` matches, so memory stays flat no matter
	// how large the log grows.
	ring := make([]AuditEvent, 0, limit)
	next := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		// ASCII event labels must occur literally or use a Unicode escape.
		// This is only a rejection shortcut. A match anywhere in the
		// bytes cannot establish the top-level event type.
		if len(quotedTypes) > 0 && !bytes.Contains(line, []byte(`\u`)) &&
			!slices.ContainsFunc(quotedTypes, func(quoted []byte) bool { return bytes.Contains(line, quoted) }) {
			continue
		}

		var event AuditEvent
		if err := json.Unmarshal(line, &event); err != nil {
			continue // a torn final line from a live writer is not an error
		}
		if len(allowed) > 0 {
			if _, ok := allowed[event.EventType]; !ok {
				continue
			}
		}

		if len(ring) < limit {
			ring = append(ring, event)
			continue
		}
		ring[next] = event
		next = (next + 1) % limit
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading audit log %s: %w", path, err)
	}
	if next > 0 {
		// Rotate the full ring in place to put its oldest entry first.
		slices.Reverse(ring[:next])
		slices.Reverse(ring[next:])
		slices.Reverse(ring)
	}

	return ring, nil
}

// CountAuditEventTypes tallies every event type present in the log. Used to
// tell "this never happened" apart from "this is not instrumented" — several
// declared event families (action_route, tool_invoke, file_write) have no
// production call site, and reporting those as "none recorded" invites the
// reader to conclude the system did nothing.
func CountAuditEventTypes(path string) (map[AuditEventType]int, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoAuditLog
		}
		return nil, err
	}
	defer f.Close()

	counts := make(map[AuditEventType]int)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		var event AuditEvent
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		counts[event.EventType]++
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading audit log %s: %w", path, err)
	}

	return counts, nil
}
