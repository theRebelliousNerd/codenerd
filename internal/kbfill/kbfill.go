// Package kbfill audits whether the knowledge databases codeNERD ships and
// builds are filled: every column of every row that should carry a value
// carries one. It is program item #14's gate ("every field of every expert KB
// and embedded database is filled, guaranteed"), in the starved-predicate
// style: Audit names each gap, the repository test
// (kbfill_test.go) holds the gaps in a baseline that may only shrink, and
// `nerd check-kb` runs the same audit over a workspace's shard-agent KBs.
//
// What "should carry" means is declared per database (specs.go): a column is
// required in every row unless its spec says when it applies or why it may be
// empty, so a column added to a schema is checked from the day it lands. A
// table is required to have rows unless its spec says why it may be empty.
package kbfill

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// Column declares one column's requirement.
type Column struct {
	// When, when set, is a SQL condition: the column is required only in
	// rows matching it (a column only some kinds of row carry).
	When string
	// Optional, when set, is why the column may be empty in any row.
	Optional string
}

// Table declares one table's requirements.
type Table struct {
	// MayBeEmpty, when set, is why the table may have no rows.
	MayBeEmpty string
	// Columns names the columns that are not simply required in every row.
	Columns map[string]Column
	// Filler, when set, is a SQL condition naming rows that fill the table
	// without content (templated placeholders): a table whose every row is
	// filler is a gap, GapPlaceholderOnly.
	Filler string
}

// Spec declares what a kind of database must carry.
type Spec struct {
	// Name identifies the database kind in gap keys ("predicate_corpus").
	Name string
	// Tables declares the tables whose rows the database exists to hold.
	Tables map[string]Table
	// OtherTables, when set, is why a table the spec does not list may be
	// empty (a schema shared with another store). A listed-less table that
	// has rows is still audited, every column required.
	OtherTables string
}

// Gap kinds.
const (
	// GapNeverWritten: the column is empty in every row it is required in.
	GapNeverWritten = "never_written"
	// GapPartial: the column is empty in some rows it is required in.
	GapPartial = "partial"
	// GapEmptyTable: a table that must hold rows holds none.
	GapEmptyTable = "empty_table"
	// GapPlaceholderOnly: a table that must hold rows holds only filler.
	GapPlaceholderOnly = "placeholder_only"
)

// Gap is one unfilled column or table.
type Gap struct {
	Spec   string
	Table  string
	Column string // "" for GapEmptyTable
	Kind   string
	Empty  int // rows the column is empty in
	Rows   int // rows the column is required in
}

// Key is the gap's identity in a baseline: stable while the gap stands,
// whatever the row counts.
func (g Gap) Key() string {
	if g.Column == "" {
		return fmt.Sprintf("%s %s %s", g.Spec, g.Table, g.Kind)
	}
	return fmt.Sprintf("%s %s.%s %s", g.Spec, g.Table, g.Column, g.Kind)
}

func (g Gap) String() string {
	if g.Column == "" {
		return g.Key()
	}
	return fmt.Sprintf("%s (%d/%d rows)", g.Key(), g.Empty, g.Rows)
}

// emptyValue is the SQL test for an unfilled value: NULL, an empty or
// whitespace-only string, an empty JSON array or object, or a zero-length
// blob.
func emptyValue(col string) string {
	q := quoteIdent(col)
	const whitespace = "9,10,11,12,13,32,133,160,5760,8192,8193,8194,8195,8196,8197,8198,8199,8200,8201,8202,8232,8233,8239,8287,12288"
	clean := "trim(" + q + ", char(" + whitespace + "))"
	return fmt.Sprintf(`CASE typeof(%[1]s)
		WHEN 'null' THEN 1
		WHEN 'text' THEN CASE
			WHEN %[1]s IN ('', '[]', '{}', 'null') THEN 1
			WHEN unicode(%[1]s) IN (91, 110, 123, %[3]s) THEN CASE
				WHEN %[2]s IN ('', '[]', '{}', 'null') THEN 1
				WHEN substr(%[2]s, 1, 1) IN ('[', '{') AND json_valid(%[2]s) THEN json(%[2]s) IN ('[]', '{}')
				ELSE 0 END
			ELSE 0 END
		WHEN 'blob' THEN length(%[1]s) = 0
		ELSE 0 END`, q, clean, whitespace)
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// Audit reports every gap in one read snapshot of db under spec, sorted by key.
func Audit(ctx context.Context, db *sql.DB, spec Spec) ([]Gap, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin knowledge audit: %w", err)
	}
	defer tx.Rollback()
	gaps, err := AuditSnapshot(ctx, tx, spec)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("finish knowledge audit: %w", err)
	}
	return gaps, nil
}

// AuditSnapshot reports gaps inside the caller's existing read transaction.
// Use it when other queries must describe the same SQLite revision.
func AuditSnapshot(ctx context.Context, tx *sql.Tx, spec Spec) ([]Gap, error) {
	tables, err := auditedTables(ctx, tx)
	if err != nil {
		return nil, err
	}
	var gaps []Gap
	for _, name := range tables {
		table, listed := spec.Tables[name]
		cols, err := tableColumns(ctx, tx, name)
		if err != nil {
			return nil, err
		}
		var rows, content int
		type counts struct{ required, empty int }
		countsByColumn := make([]counts, len(cols))
		// Keep wide schemas below SQLite's result-column limit. Typical
		// tables aggregate all their columns in one pass.
		const columnsPerPass = 256
		for start := 0; start == 0 || start < len(cols); start += columnsPerPass {
			aggregates := []string{"COUNT(*)"}
			args := []any{&rows}
			if start == 0 && table.Filler != "" {
				aggregates = append(aggregates, "COUNT(CASE WHEN NOT ("+table.Filler+") THEN 1 END)")
				args = append(args, &content)
			}
			end := min(start+columnsPerPass, len(cols))
			for i := start; i < end; i++ {
				col := cols[i]
				rule := table.Columns[col]
				if rule.Optional != "" {
					continue
				}
				empty := emptyValue(col)
				if rule.When != "" {
					scope := "(" + rule.When + ")"
					aggregates = append(aggregates, "COUNT(CASE WHEN "+scope+" THEN 1 END)")
					args = append(args, &countsByColumn[i].required)
					empty = scope + " AND (" + empty + ")"
				}
				aggregates = append(aggregates, "COUNT(CASE WHEN "+empty+" THEN 1 END)")
				args = append(args, &countsByColumn[i].empty)
			}
			query := "SELECT " + strings.Join(aggregates, ", ") + " FROM main." + quoteIdent(name)
			if err := tx.QueryRowContext(ctx, query).Scan(args...); err != nil {
				return nil, fmt.Errorf("audit %s: %w", name, err)
			}
			if rows == 0 {
				break
			}
		}
		if rows == 0 {
			if (listed && table.MayBeEmpty == "") || (!listed && spec.OtherTables == "") {
				gaps = append(gaps, Gap{Spec: spec.Name, Table: name, Kind: GapEmptyTable})
			}
			continue
		}
		if table.Filler != "" && content == 0 {
			gaps = append(gaps, Gap{Spec: spec.Name, Table: name, Kind: GapPlaceholderOnly, Empty: rows, Rows: rows})
		}
		for i, col := range cols {
			c := countsByColumn[i]
			if table.Columns[col].When == "" {
				c.required = rows
			}
			if c.empty == 0 {
				continue
			}
			kind := GapPartial
			if c.empty == c.required {
				kind = GapNeverWritten
			}
			gaps = append(gaps, Gap{Spec: spec.Name, Table: name, Column: col, Kind: kind, Empty: c.empty, Rows: c.required})
		}
	}
	// A listed table missing from the schema is a gap too: nothing was ever
	// written to it.
	present := map[string]bool{}
	for _, name := range tables {
		present[name] = true
	}
	for name, table := range spec.Tables {
		if !present[name] && table.MayBeEmpty == "" {
			gaps = append(gaps, Gap{Spec: spec.Name, Table: name, Kind: GapEmptyTable})
		}
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i].Key() < gaps[j].Key() })
	return gaps, nil
}

// auditedTables lists the ordinary tables of db: not SQLite's own, not a
// virtual table (the sqlite-vec indexes), not a virtual table's shadow
// tables.
func auditedTables(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_list WHERE schema = 'main' AND type = 'table' AND name NOT GLOB 'sqlite_*' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func tableColumns(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT name FROM pragma_table_xinfo(?, 'main') WHERE hidden != 1", table)
	if err != nil {
		return nil, fmt.Errorf("columns of %s: %w", table, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}
