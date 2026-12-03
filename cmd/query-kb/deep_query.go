package main

import (
	"context"
	"fmt"
	"io"
	"strings"
)

// printDeepAtoms drains full knowledge-atom rows, reporting per-row scan
// failures and a terminal iteration failure. It takes queryRowIter so
// deterministic tests can inject failures without corrupting a database
// file; *sql.Rows satisfies it in production.
func printDeepAtoms(rows queryRowIter, w *queryReport) {
	for rows.Next() {
		var id int
		var concept, content string
		var confidence float64
		if err := rows.Scan(&id, &concept, &content, &confidence); err != nil {
			w.errorf("Error scanning atom row: %v\n", err)
			continue
		}
		fmt.Fprintf(w, "\n[%d] %s (%.0f%%)\n", id, concept, confidence*100)
		fmt.Fprintf(w, "    %s\n", content)
	}
	if err := rows.Err(); err != nil {
		w.errorf("Error iterating atoms: %v\n", err)
	}
}

// printDeepVectors prints vector samples returned by the bounded SQL query.
func printDeepVectors(rows queryRowIter, w *queryReport) int {
	count := 0
	for rows.Next() {
		var id int
		var content, metadata string
		if err := rows.Scan(&id, &content, &metadata); err != nil {
			w.errorf("Error scanning vector row: %v\n", err)
			continue
		}
		count++

		fmt.Fprintf(w, "\n[%d] %s\n", id, content)
		if metadata != "" && metadata != "{}" {
			fmt.Fprintf(w, "    META: %s\n", metadata)
		}
	}
	if err := rows.Err(); err != nil {
		w.errorf("Error iterating vectors: %v\n", err)
	}
	return count
}

// runDeepQuery prints all atoms and up to 50 complete vector records.
// showVectors and showAtoms select which sections run. All row iteration
// goes through printDeepAtoms and printDeepVectors so every Scan and Err
// branch stays reachable by deterministic queryRowIter fakes.
func runDeepQuery(dbPath string, showVectors, showAtoms bool, out io.Writer) int {
	w := &queryReport{out: out}
	db, err := openQueryDB(dbPath)
	if err != nil {
		w.errorf("Error: %v\n", err)
		return 1
	}
	defer db.Close()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		w.errorf("Error: %v\n", err)
		return 1
	}
	defer tx.Rollback()

	if showAtoms {
		fmt.Fprintln(w, "\n"+strings.Repeat("=", 80))
		fmt.Fprintln(w, "KNOWLEDGE ATOMS (Full Content)")
		fmt.Fprintln(w, strings.Repeat("=", 80))

		rows, err := tx.Query(`SELECT id, concept, content, confidence FROM knowledge_atoms ORDER BY id`)
		if err != nil {
			w.errorf("Error: %v\n", err)
		} else {
			printDeepAtoms(rows, w)
			rows.Close()
		}
	}

	if showVectors {
		const previewLimit = 50
		fmt.Fprintln(w, "\n"+strings.Repeat("=", 80))
		fmt.Fprintf(w, "VECTORS (Full Content with Metadata) — first %d by ID\n", previewLimit)
		fmt.Fprintln(w, strings.Repeat("=", 80))

		rows, err := tx.Query(`SELECT id, content, metadata FROM vectors ORDER BY id LIMIT ?`, previewLimit)
		if err != nil {
			w.errorf("Error: %v\n", err)
		} else {
			displayed := printDeepVectors(rows, w)
			rows.Close()
			var total int
			if err := tx.QueryRow("SELECT COUNT(*) FROM vectors").Scan(&total); err != nil {
				w.errorf("Error counting vectors: %v\n", err)
			} else if total > previewLimit {
				fmt.Fprintf(w, "\n... and %d more vectors beyond the preview (displayed %d of the first %d)\nTotal vectors: %d\n", total-previewLimit, displayed, previewLimit, total)
			}
		}
	}
	return w.status()
}
