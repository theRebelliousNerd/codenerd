package knowledge

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"codenerd/internal/types"
)

// Measure reads one agent KB as the facts the refresh policy decides over
// (schemas_kb_refresh.mg): every source's last outcome on every subject, the
// acquired knowledge it holds with its age, what consultations retrieved, and
// the questions they found nothing for. agent is the agent's name constant
// (/goexpert). Ages are whole days before now.
func Measure(ctx context.Context, db *sql.DB, agent any, now time.Time) ([]types.Fact, error) {
	if db == nil {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tables, err := tableSet(ctx, db)
	if err != nil {
		return nil, err
	}
	nowUnix := now.UTC().Unix()
	days := func(unix sql.NullInt64) int64 {
		if !unix.Valid || unix.Int64 > nowUnix {
			return 0
		}
		return (nowUnix - unix.Int64) / int64((24 * time.Hour).Seconds())
	}
	var facts []types.Fact

	if tables["knowledge_acquisitions"] {
		version := "''"
		if cols, err := tableColumnSet(ctx, db, "knowledge_acquisitions"); err != nil {
			return nil, err
		} else if cols["version"] {
			version = "version"
		}
		status := "CASE WHEN status='acquired' THEN 'unmaterialized' ELSE status END"
		if tables["knowledge_acquisition_atoms"] && tables["knowledge_atoms"] {
			owners := ` FROM knowledge_acquisition_atoms o LEFT JOIN knowledge_atoms k ON k.id=o.atom_id`
			coverage := "COUNT(k.id)"
			if tables["knowledge_acquisition_retired_atoms"] {
				owners += " LEFT JOIN knowledge_acquisition_retired_atoms retired ON retired.atom_id=o.atom_id"
				coverage = "COUNT(CASE WHEN k.id IS NOT NULL OR retired.atom_id IS NOT NULL THEN 1 END)"
			}
			owners += " WHERE o.source=a.source AND o.subject=a.subject"
			status = "CASE WHEN status='acquired' THEN CASE " +
				"WHEN atoms=0 OR atoms!=(SELECT " + coverage + owners + ") THEN 'unmaterialized' " +
				"WHEN (SELECT COUNT(k.id)" + owners + ")=0 THEN 'retired' ELSE status END ELSE status END"
		}
		rows, err := db.QueryContext(ctx, `SELECT source, subject, `+status+`, CAST(strftime('%s', attempted_at) AS INTEGER), `+version+` FROM knowledge_acquisitions a ORDER BY source, subject`)
		if err != nil {
			return nil, fmt.Errorf("read outcomes: %w", err)
		}
		err = scanRows(rows, func(r *sql.Rows) error {
			var source, subject, status, pinned string
			var at sql.NullInt64
			if err := r.Scan(&source, &subject, &status, &at, &pinned); err != nil {
				return err
			}
			state := types.MangleAtom("/" + status)
			switch status {
			case "unmaterialized":
				state = types.MangleAtom("/unmaterialized")
			case "retired":
				state = types.MangleAtom("/retired")
			}
			facts = append(facts, types.Fact{Predicate: "knowledge_outcome", Args: []any{agent, subject, source, state, days(at)}})
			if (status == StatusAcquired || status == "retired") && pinned != "" {
				facts = append(facts, types.Fact{Predicate: "knowledge_acquired_version", Args: []any{agent, subject, pinned}})
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read outcomes: %w", err)
		}
	}

	if tables["knowledge_atoms"] {
		rows, err := db.QueryContext(ctx, `SELECT id, concept, content, COALESCE(source, ''), CAST(strftime('%s', created_at) AS INTEGER) FROM knowledge_atoms ORDER BY concept, content, COALESCE(source, '')`)
		if err != nil {
			return nil, fmt.Errorf("read knowledge: %w", err)
		}
		err = scanRows(rows, func(r *sql.Rows) error {
			var id int64
			var concept, content, source string
			var at sql.NullInt64
			if err := r.Scan(&id, &concept, &content, &source, &at); err != nil {
				return err
			}
			if IsLegacyPlaceholder(concept, content) {
				return nil
			}
			kind, age := SourceKind(source), days(at)
			facts = append(facts,
				types.Fact{Predicate: "knowledge_atom_held", Args: []any{agent, concept, kind, age}},
				types.Fact{Predicate: "knowledge_atom_row_age", Args: []any{agent, id, kind, age}},
				types.Fact{Predicate: "knowledge_atom_row", Args: []any{agent, concept, contentDigest(content), id}},
			)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read knowledge: %w", err)
		}
	}

	if tables["knowledge_usage"] {
		rows, err := db.QueryContext(ctx, `SELECT concept, retrieved FROM knowledge_usage ORDER BY concept`)
		if err != nil {
			return nil, fmt.Errorf("read usage: %w", err)
		}
		err = scanRows(rows, func(r *sql.Rows) error {
			var concept string
			var n int64
			if err := r.Scan(&concept, &n); err != nil {
				return err
			}
			facts = append(facts, types.Fact{Predicate: "knowledge_atom_retrieved", Args: []any{agent, concept, n}})
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read usage: %w", err)
		}
	}

	if tables["knowledge_misses"] {
		// recovered_at arrived 2026-10-30; a table made before has none,
		// and its rows have never recovered.
		// Only a miss from a search that found nothing is a gap; a row
		// written before searches recorded their outcome is not, until
		// SettleLegacyMisses shows it is (origin). A table with no origin
		// column holds only such rows.
		cols, err := tableColumnSet(ctx, db, "knowledge_misses")
		if err != nil {
			return nil, err
		}
		recovered, current := "NULL", "0"
		if cols["recovered_at"] {
			recovered = "recovered_at"
		}
		if cols["origin"] {
			current = "origin = '" + missOriginLookup + "'"
		}
		rows, err := db.QueryContext(ctx, `SELECT query, misses, last_missed_at, `+recovered+` FROM knowledge_misses WHERE `+current+` ORDER BY query`)
		if err != nil {
			return nil, fmt.Errorf("read misses: %w", err)
		}
		err = scanRows(rows, func(r *sql.Rows) error {
			var query, missedAt string
			var recoveredAt sql.NullString
			var n int64
			if err := r.Scan(&query, &n, &missedAt, &recoveredAt); err != nil {
				return err
			}
			facts = append(facts, types.Fact{Predicate: "knowledge_miss", Args: []any{agent, query, n}})
			// Parse both old whole-second and new precision-preserving stamps.
			missed, missErr := time.Parse(time.RFC3339Nano, missedAt)
			recovered, recoverErr := time.Parse(time.RFC3339Nano, recoveredAt.String)
			if recoveredAt.Valid && missErr == nil && recoverErr == nil && !recovered.Before(missed) {
				facts = append(facts, types.Fact{Predicate: "knowledge_miss_recovered", Args: []any{agent, query}})
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read misses: %w", err)
		}
	}
	sort.Slice(facts, func(i, j int) bool {
		if facts[i].Predicate != facts[j].Predicate {
			return facts[i].Predicate < facts[j].Predicate
		}
		return fmt.Sprint(facts[i].Args) < fmt.Sprint(facts[j].Args)
	})
	return facts, nil
}

// SourceFamily groups a knowledge row's provenance: web search keeps its
// provider ("web/openai"), a versioned or per-module source collapses to its
// kind ("godoc", "repo"); a row with no provenance is "(none)".
func SourceFamily(source string) string {
	if source == "" {
		return "(none)"
	}
	kind, rest, found := strings.Cut(source, "/")
	if kind == "web" && found {
		provider, _, _ := strings.Cut(rest, "/")
		return "web/" + provider
	}
	return kind
}

// SourceKind is the producer of a knowledge row ("web", "context7",
// "godoc", "repo"); a row with no provenance is "(none)".
func SourceKind(source string) string {
	if source == "" {
		return "(none)"
	}
	kind, _, _ := strings.Cut(source, "/")
	return kind
}

func tableSet(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	out := map[string]bool{}
	err = scanRows(rows, func(r *sql.Rows) error {
		var name string
		if err := r.Scan(&name); err != nil {
			return err
		}
		out[name] = true
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	return out, nil
}

func scanRows(rows *sql.Rows, each func(*sql.Rows) error) error {
	if rows == nil {
		return fmt.Errorf("scan nil rows")
	}
	defer rows.Close()
	for rows.Next() {
		if err := each(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// contentDigest identifies a row's content: two rows with one digest hold
// the same text (policy/knowledge_refresh.mg folds them).
func contentDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
