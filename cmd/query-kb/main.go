package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"codenerd/internal/sqlitepath"
	"codenerd/internal/sqlpragmas"

	_ "modernc.org/sqlite"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout))
}

const usage = "Usage: query-kb [database.db [--deep|--vectors|--atoms]]\n" +
	"  no argument: sample every .nerd/shards/*.db\n" +
	"  database.db: schema and sample rows\n" +
	"  --deep: all atoms and the first 50 vectors with full content\n" +
	"  --vectors or --atoms: show only that section\n"

// run is the command: it writes to w and returns the exit code.
func run(args []string, w io.Writer) int {
	switch len(args) {
	case 0:
		return sampleShardDBs(filepath.Join(".nerd", "shards"), w)
	case 1:
		return queryDB(args[0], 10, w)
	case 2:
		switch args[1] {
		case "--deep":
			return runDeepQuery(args[0], true, true, w)
		case "--vectors":
			return runDeepQuery(args[0], true, false, w)
		case "--atoms":
			return runDeepQuery(args[0], false, true, w)
		default:
			fmt.Fprintf(w, "unknown option %q\n%s", args[1], usage)
			return 2
		}
	default:
		fmt.Fprint(w, usage)
		return 2
	}
}

// A report can include valid rows from the same database after an error.
// Its exit status records an incomplete read or an undeliverable report.
type queryReport struct {
	out    io.Writer
	failed bool
}

func (r *queryReport) Write(p []byte) (int, error) {
	n, err := r.out.Write(p)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	if err != nil {
		r.failed = true
	}
	return n, err
}

func (r *queryReport) errorf(format string, args ...any) {
	r.failed = true
	fmt.Fprintf(r, format, args...)
}

func (r *queryReport) status() int {
	if r.failed {
		return 1
	}
	return 0
}

// ReadDir returns names in order. Buffer one wave of reports at a time so
// sqlite handles and report buffers stay bounded even for large workspaces.
func sampleShardDBs(dir string, w io.Writer) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		fmt.Fprintf(w, "Error reading shards dir: %v\n", err)
		return 1
	}
	report := &queryReport{out: w}
	for batch := range slices.Chunk(entries, runtime.GOMAXPROCS(0)) {
		buffers := make([]bytes.Buffer, len(batch))
		codes := make([]int, len(batch))
		var wg sync.WaitGroup
		for i, entry := range batch {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".db" {
				continue
			}
			wg.Go(func() {
				fmt.Fprintf(&buffers[i], "\n=== %s ===\n", entry.Name())
				codes[i] = queryDB(filepath.Join(dir, entry.Name()), 5, &buffers[i])
			})
		}
		wg.Wait()
		for i := range buffers {
			if codes[i] != 0 {
				report.failed = true
			}
			if _, err := buffers[i].WriteTo(report); err != nil {
				return 1
			}
		}
	}
	return report.status()
}

// queryRowIter captures the subset of *sql.Rows used by the query-kb print
// loops so deterministic unit tests can inject scan and iteration failures
// without corrupting a database file. *sql.Rows satisfies it in production.
type queryRowIter interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}

// collectTableNames drains table-name rows, reporting per-row scan failures
// and a terminal iteration failure without aborting the listing.
func collectTableNames(rows queryRowIter, w *queryReport) []string {
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			w.errorf("Error scanning table row: %v\n", err)
			continue
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		w.errorf("Error iterating tables: %v\n", err)
	}
	return tables
}

// printSchemaRows drains PRAGMA table_info rows, reporting per-row scan
// failures and a terminal iteration failure.
func printSchemaRows(rows queryRowIter, w *queryReport) {
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			w.errorf("  - <scan error: %v>\n", err)
			continue
		}
		fmt.Fprintf(w, "  - %s (%s)\n", name, typ)
	}
	if err := rows.Err(); err != nil {
		w.errorf("  - <iteration error: %v>\n", err)
	}
}

// printKnowledgeSamples drains SELECT * FROM knowledge_atoms rows using the
// supplied column names, reporting per-row scan failures and a terminal
// iteration failure.
func printKnowledgeSamples(rows queryRowIter, cols []string, w *queryReport) {
	i := 0
	values := make([]any, len(cols))
	valuePtrs := make([]any, len(cols))
	for k := range values {
		valuePtrs[k] = &values[k]
	}
	for rows.Next() {
		if err := rows.Scan(valuePtrs...); err != nil {
			w.errorf("Scan error: %v\n", err)
			continue
		}
		i++
		fmt.Fprintf(w, "%d. ", i)
		for j, col := range cols {
			val := values[j]
			if s, ok := val.(string); ok {
				val = sampleText(s)
			}
			fmt.Fprintf(w, "%s=%v  ", col, val)
		}
		fmt.Fprintln(w)
	}
	if err := rows.Err(); err != nil {
		w.errorf("Error iterating knowledge: %v\n", err)
	}
}

// printVectorSamples drains vector sample rows, reporting per-row scan
// failures and a terminal iteration failure.
func printVectorSamples(rows queryRowIter, w *queryReport) {
	for rows.Next() {
		var id int
		var content, metadata string
		if err := rows.Scan(&id, &content, &metadata); err != nil {
			w.errorf("  <scan error: %v>\n", err)
			continue
		}
		fmt.Fprintf(w, "  %d: %s\n", id, sampleText(content))
	}
	if err := rows.Err(); err != nil {
		w.errorf("  <iteration error: %v>\n", err)
	}
}

func sampleText(s string) string {
	const previewBytes = 100
	if len(s) <= previewBytes {
		return s
	}
	end := previewBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "..."
}

func openQueryDB(path string) (*sql.DB, error) {
	dsn, err := sqlitepath.LiveURI(path, "mode=ro", false)
	if err != nil {
		return nil, err
	}
	return sqlpragmas.OpenWithPragmas("sqlite", dsn, sqlpragmas.ProfileReadOnly)
}

func queryDB(dbPath string, limit int, out io.Writer) int {
	w := &queryReport{out: out}
	db, err := openQueryDB(dbPath)
	if err != nil {
		w.errorf("Error opening DB: %v\n", err)
		return 1
	}
	defer db.Close()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		w.errorf("Error querying tables: %v\n", err)
		return 1
	}
	defer tx.Rollback()

	// Check table schema
	rows, err := tx.Query("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")
	if err != nil {
		w.errorf("Error querying tables: %v\n", err)
		return 1
	}

	tables := collectTableNames(rows, w)
	rows.Close()
	fmt.Fprintf(w, "Tables: %v\n", tables)

	// Get schema of knowledge_atoms table
	schemaRows, err := tx.Query("PRAGMA table_info(knowledge_atoms)")
	if err != nil {
		w.errorf("Error reading knowledge_atoms schema: %v\n", err)
		return 1
	}
	fmt.Fprintf(w, "\nSchema:\n")
	printSchemaRows(schemaRows, w)
	schemaRows.Close()

	// Query all columns
	rows, err = tx.Query("SELECT * FROM knowledge_atoms LIMIT ?", limit)
	if err != nil {
		w.errorf("Error querying knowledge: %v\n", err)
		return 1
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		w.errorf("Error listing columns: %v\n", err)
		return 1
	}
	fmt.Fprintf(w, "\nColumns: %v\n", cols)

	fmt.Fprintf(w, "\nSample data:\n")
	fmt.Fprintln(w, "─────────────────────────────────────────────────────────────")
	printKnowledgeSamples(rows, cols, w)

	// Count total
	var count int
	if err := tx.QueryRow("SELECT COUNT(*) FROM knowledge_atoms").Scan(&count); err != nil {
		w.errorf("\nError counting knowledge_atoms: %v\n", err)
	} else {
		fmt.Fprintf(w, "\nTotal knowledge_atoms: %d\n", count)
	}

	// Check vectors table
	var vecCount int
	if !slices.ContainsFunc(tables, func(name string) bool { return strings.EqualFold(name, "vectors") }) {
		fmt.Fprintln(w, "No vectors table")
		return w.status()
	}
	if err := tx.QueryRow("SELECT COUNT(*) FROM vectors").Scan(&vecCount); err != nil {
		w.errorf("Error counting vectors: %v\n", err)
	} else {
		fmt.Fprintf(w, "Total vectors: %d\n", vecCount)
	}

	// Sample vectors
	vecRows, err := tx.Query("SELECT id, content, metadata FROM vectors LIMIT 5")
	if err != nil {
		w.errorf("Error querying vectors: %v\n", err)
		return 1
	}
	fmt.Fprintln(w, "\nVector samples:")
	printVectorSamples(vecRows, w)
	vecRows.Close()
	return w.status()
}
