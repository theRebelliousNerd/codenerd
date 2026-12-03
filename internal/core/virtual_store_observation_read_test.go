package core

import (
	"strings"
	"testing"

	"codenerd/internal/store"
)

func TestVirtualObservationUnreadableSQLiteRows(t *testing.T) {
	tests := []struct {
		name, query, policy      string
		stmt, undo, failedColumn string
		seed                     func(*store.LocalStore) error
	}{
		{
			name:         "session",
			query:        `query_session("fixture", Turn, Input)`,
			policy:       `observed_virtual() :- query_session("fixture", _, V).`,
			stmt:         `UPDATE session_history SET turn_number = 'invalid-turn'`,
			undo:         `UPDATE session_history SET turn_number = 1`,
			failedColumn: "turn_number",
			seed: func(db *store.LocalStore) error {
				return db.StoreSessionTurn("fixture", 1, "observed", "{}", "response", "[]")
			},
		},
		{
			name:         "activation",
			query:        `query_activations("fixture", Score)`,
			policy:       `observed_virtual() :- query_activations("fixture", V).`,
			stmt:         `UPDATE activation_log SET activation_score = 'invalid-score'`,
			undo:         `UPDATE activation_log SET activation_score = 0.7`,
			failedColumn: "max_score",
			seed: func(db *store.LocalStore) error {
				return db.LogActivation("fixture", 0.7)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, err := store.NewLocalStore(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			kernel := setupMockKernel(t)
			vs := NewVirtualStore(nil)
			vs.SetLocalDB(db)
			kernel.SetVirtualStore(vs)
			if rows, err := kernel.Query(tt.query); err != nil || len(rows) != 0 {
				t.Fatalf("clean empty lookup = %v, %v", rows, err)
			}
			if err := tt.seed(db); err != nil {
				t.Fatal(err)
			}
			kernel.AppendPolicy(`
				Decl observed_virtual().
				Decl virtual_absence(Witness) bound [/string].
				virtual_absence("missing") :- !observed_virtual().
			` + tt.policy)
			if rows, err := kernel.Query("observed_virtual"); err != nil || len(rows) != 1 {
				t.Fatalf("initial observation = %v, %v", rows, err)
			}
			if _, err := db.GetDB().Exec(tt.stmt); err != nil {
				t.Fatal(err)
			}
			scanFailure := func(err error) bool {
				return err != nil && strings.Contains(err.Error(), "Scan error") && strings.Contains(err.Error(), tt.failedColumn)
			}
			checkFailure := func(query string) {
				t.Helper()
				if rows, err := kernel.Query(query); len(rows) != 0 || !scanFailure(err) {
					t.Errorf("Query(%s) = %v, %v; want the %s scan error and no rows", query, rows, err, tt.failedColumn)
				}
				calls := 0
				if err := kernel.QueryCallback(query, func(Fact) error { calls++; return nil }); calls != 0 || !scanFailure(err) {
					t.Errorf("QueryCallback(%s) = %d callbacks, %v; want the %s scan error", query, calls, err, tt.failedColumn)
				}
			}
			checkFailure(tt.query)
			if err := kernel.Evaluate(); !scanFailure(err) {
				t.Errorf("Evaluate = %v; want the %s scan error", err, tt.failedColumn)
			}
			checkFailure("observed_virtual")
			checkFailure("virtual_absence")
			if _, err := db.GetDB().Exec(tt.undo); err != nil {
				t.Fatal(err)
			}
			if rows, err := kernel.Query("observed_virtual"); err != nil || len(rows) != 1 {
				t.Fatalf("repaired observation = %v, %v", rows, err)
			}
			if rows, err := kernel.Query("virtual_absence"); err != nil || len(rows) != 0 {
				t.Fatalf("unsupported absence survived repaired evaluation: %v, %v", rows, err)
			}
			if tt.name == "session" {
				// Missing auxiliary fields do not erase the observed turn.
				if _, err := db.GetDB().Exec(`UPDATE session_history SET intent_json = NULL, response = NULL, atoms_json = NULL, created_at = NULL`); err != nil {
					t.Fatal(err)
				}
				if rows, err := kernel.Query(tt.query); err != nil || len(rows) != 1 || rows[0].Args[2] != "observed" {
					t.Errorf("observation with optional fields absent = %v, %v", rows, err)
				}
			}
		})
	}
}
