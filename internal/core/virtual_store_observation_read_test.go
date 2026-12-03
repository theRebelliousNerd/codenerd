package core

import (
	"strings"
	"testing"

	"codenerd/internal/store"

	"codeberg.org/TauCeti/mangle-go/ast"
)

func TestVirtualObservationUnrepresentableStrategicCategory(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, category := range []string{"team/notes", "space category"} {
		if err := db.StoreKnowledgeAtom("strategic/"+category, "marker", 0.9, "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	kernel := setupMockKernel(t)
	vs := NewVirtualStore(nil)
	vs.SetLocalDB(db)
	kernel.SetVirtualStore(vs)
	kernel.AppendPolicy(`
		Decl strategic_observed(Category) bound [/name].
		Decl strategic_marker().
		Decl strategic_absence().
		strategic_observed(C) :- query_strategic(C, "marker", 90).
		strategic_marker() :- query_strategic(_, "unrepresentable", 80).
		strategic_absence() :- !strategic_marker().
	`)
	for _, query := range []string{"query_strategic(Category, Content, Confidence)", "strategic_observed"} {
		if got := diffAssertSameSet(t, kernel, query); len(got) != 2 {
			t.Fatalf("%s = %v; want both representable categories", query, got)
		}
	}
	const badConcept = "strategic/team//other"
	// The public writer accepts this text. Empty name components fail the
	// actual AST constructor, whereas a space alone is accepted by it.
	if err := db.StoreKnowledgeAtom(badConcept, "unrepresentable", 0.8, "fixture"); err != nil {
		t.Fatal(err)
	}
	conversionFailure := func(err error) bool {
		return err != nil && strings.Contains(err.Error(), "query_strategic") &&
			strings.Contains(err.Error(), "/team//other") && strings.Contains(err.Error(), "empty part")
	}
	if atoms, err := vs.Get(ast.NewQuery(ast.PredicateSym{Symbol: "query_strategic", Arity: 3})); len(atoms) != 0 || !conversionFailure(err) {
		t.Errorf("VirtualStore.Get = %v, %v; want a conversion error and no partial atoms", atoms, err)
	}
	checkFailure := func(query string) {
		t.Helper()
		if rows, err := kernel.Query(query); len(rows) != 0 || !conversionFailure(err) {
			t.Errorf("Query(%s) = %v, %v; want a conversion error and no rows", query, rows, err)
		}
		calls := 0
		if err := kernel.QueryCallback(query, func(Fact) error { calls++; return nil }); calls != 0 || !conversionFailure(err) {
			t.Errorf("QueryCallback(%s) = %d callbacks, %v; want a conversion error and no callbacks", query, calls, err)
		}
	}
	checkFailure("query_strategic(Category, Content, Confidence)")
	checkFailure("query_strategic")
	if rows := diffAssertSameSet(t, kernel, `query_strategic(/team/notes, "marker", 90)`); len(rows) != 1 {
		t.Errorf("bound query with a distinct valid prefix = %v; want marker", rows)
	}
	if err := kernel.Evaluate(); !conversionFailure(err) {
		t.Errorf("Evaluate = %v; want a conversion error", err)
	}
	checkFailure("strategic_observed")
	checkFailure("strategic_absence")
	if n, err := db.DeleteKnowledgeAtomsByConcept(badConcept); n != 1 || err != nil {
		t.Fatalf("repair fixture: removed %d, %v", n, err)
	}
	if rows, err := kernel.Query("strategic_observed"); len(rows) != 2 || err != nil {
		t.Errorf("repaired evaluation = %v, %v; want both valid witness rows", rows, err)
	}
}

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

func TestVirtualObservationBindsLiteralSessionIdentity(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for id, body := range map[string]string{"fixture": "base", "/fixture": "slash", "?fixture": "question", " fixture ": "spaces", "name-like": "/marker"} {
		if err := db.StoreSessionTurn(id, 1, body, "{}", "", "[]"); err != nil {
			t.Fatal(err)
		}
	}
	kernel := setupMockKernel(t)
	vs := NewVirtualStore(nil)
	vs.SetLocalDB(db)
	kernel.SetVirtualStore(vs)
	kernel.AppendPolicy(`
		Decl session_literal_key(ID) bound [/string].
		Decl session_literal_result(Input) bound [/string].
		session_literal_key("?fixture").
		session_literal_result(V) :- session_literal_key(S), query_session(S, 1, V).
	`)
	for query, want := range map[string]string{
		`query_session("fixture", 1, V)`:           "base",
		`query_session("/fixture", 1, V)`:          "slash",
		`query_session("?fixture", 1, V)`:          "question",
		`query_session(" fixture ", 1, V)`:         "spaces",
		`query_session("name-like", 1, "/marker")`: "/marker",
		`query_session("missing", 1, V)`:           "",
		`query_session(Session, 1, V)`:             "",
		"session_literal_result":                   "question",
	} {
		assertVirtualObservationText(t, kernel, query, want)
	}
}

func TestVirtualObservationEnumeratesAndBindsLiteralLearnedPredicates(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, pred := range []string{"fixture", "/fixture", "?fixture"} {
		if err := db.StoreFact(pred, []any{"value"}, "fact", 1); err != nil {
			t.Fatal(err)
		}
	}
	kernel := setupMockKernel(t)
	vs := NewVirtualStore(nil)
	vs.SetLocalDB(db)
	kernel.SetVirtualStore(vs)
	kernel.AppendPolicy(`
		Decl literal_learned_enumerated(Predicate) bound [/string].
		literal_learned_enumerated(P) :- has_learned(P).
	`)
	for _, query := range []string{"has_learned(P)", "query_learned(P, V)", "literal_learned_enumerated(P)"} {
		rows := diffAssertSameSet(t, kernel, query)
		if len(rows) != 3 {
			t.Errorf("%s enumerated %d rows, want 3", query, len(rows))
		}
	}
	for query, want := range map[string]string{
		`has_learned("?fixture")`:                "?fixture",
		`has_learned("/fixture")`:                "/fixture",
		`has_learned("missing")`:                 "",
		`literal_learned_enumerated("/fixture")`: "/fixture",
	} {
		assertVirtualObservationText(t, kernel, query, want)
	}
}

func TestVirtualObservationKnowledgeGraphKeepsDirectedFacts(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for from, to := range map[string]string{"a": "b", "/a": "slash-target"} {
		if err := db.StoreLink(from, "related_to", to, 1, nil); err != nil {
			t.Fatal(err)
		}
	}
	kernel := setupMockKernel(t)
	vs := NewVirtualStore(nil)
	vs.SetLocalDB(db)
	kernel.SetVirtualStore(vs)
	kernel.AppendPolicy(`
		Decl directed_forward(Target) bound [/string].
		Decl directed_false_incoming(Target) bound [/string].
		directed_forward(T) :- query_knowledge_graph("a", _, T).
		directed_false_incoming(T) :- query_knowledge_graph("b", _, T).
	`)
	for query, want := range map[string]string{
		`query_knowledge_graph("a", R, T)`:             "b",
		`query_knowledge_graph("a", "/related_to", T)`: "b",
		`query_knowledge_graph("/a", R, T)`:            "slash-target",
		`query_knowledge_graph("b", R, T)`:             "",
		`query_knowledge_graph(Entity, R, T)`:          "",
		"directed_forward":                             "b",
		"directed_false_incoming":                      "",
	} {
		assertVirtualObservationText(t, kernel, query, want)
	}
}

func TestVirtualObservationRecallBindsQuotedSearch(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const content = "/?recall-fixture marker"
	if err := db.StoreVector(content, map[string]any{"doc_id": "fixture"}); err != nil {
		t.Fatal(err)
	}
	kernel := setupMockKernel(t)
	vs := NewVirtualStore(nil)
	vs.SetLocalDB(db)
	kernel.SetVirtualStore(vs)
	assertVirtualObservationText(t, kernel, `recall_similar("?recall-fixture", 1, Result)`, content)
	assertVirtualObservationText(t, kernel, `recall_similar(Query, 1, Result)`, "")
}

func TestVirtualObservationUnknownInputDoesNotReadMissingProvider(t *testing.T) {
	kernel := setupMockKernel(t)
	kernel.SetVirtualStore(NewVirtualStore(nil))
	for _, tc := range []struct{ free, literal string }{
		{`query_session(ID, T, V)`, `query_session("?fixture", T, V)`},
		{`recall_similar(Query, T, V)`, `recall_similar("?fixture", T, V)`},
		{`query_knowledge_graph(From, Rel, To)`, `query_knowledge_graph("?fixture", Rel, To)`},
	} {
		assertVirtualObservationText(t, kernel, tc.free, "")
		if rows, err := kernel.Query(tc.literal); len(rows) != 0 || err == nil || !strings.Contains(err.Error(), "no knowledge database configured") {
			t.Errorf("Query(%s) = %v, %v; want missing provider error", tc.literal, rows, err)
		}
		calls := 0
		err := kernel.QueryCallback(tc.literal, func(Fact) error { calls++; return nil })
		if calls != 0 || err == nil || !strings.Contains(err.Error(), "no knowledge database configured") {
			t.Errorf("QueryCallback(%s) = %d callbacks, %v; want missing provider error", tc.literal, calls, err)
		}
	}
}

func assertVirtualObservationText(t *testing.T, kernel *RealKernel, query, want string) {
	t.Helper()
	check := func(label string, rows []Fact, err error) {
		t.Helper()
		if err != nil || (want == "" && len(rows) != 0) ||
			(want != "" && (len(rows) != 1 || rows[0].Args[len(rows[0].Args)-1] != want)) {
			t.Errorf("%s(%s) = %v, %v; want result %q (empty means no rows)", label, query, rows, err, want)
		}
	}
	rows, err := kernel.Query(query)
	check("Query", rows, err)
	rows = nil
	err = kernel.QueryCallback(query, func(f Fact) error {
		rows = append(rows, f)
		return nil
	})
	check("QueryCallback", rows, err)
}
