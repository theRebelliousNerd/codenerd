package core

import (
	"fmt"
	"strings"
	"testing"

	"codenerd/internal/store"
)

type graphResultOverride struct {
	backend *store.LocalStoreGraphAdapter
	result  any
}

func (a graphResultOverride) QueryGraph(kind string, params map[string]any) (any, error) {
	if _, err := a.backend.QueryGraph(kind, params); err != nil {
		return nil, err
	}
	return a.result, nil
}

func TestGraphQueryRejectsUnrepresentableResults(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.StoreLink("fixture", "related_to", "neighbor", 1, nil); err != nil {
		t.Fatal(err)
	}
	backend := store.NewLocalStoreGraphAdapter(db)
	const live = `query_graph("links", "fixture", R)`

	for _, tc := range []struct {
		name, text, typeName string
		result               any
	}{
		{"nil", "<nil>", "<nil>", nil},
		{"map", "map[label:ordinary]", "map[string]string", map[string]string{"label": "ordinary"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := setupMockKernel(t)
			vs := NewVirtualStore(nil)
			vs.SetGraphQuery(backend)
			k.SetVirtualStore(vs)
			if rows, err := k.Query(live); err != nil || len(rows) != 1 || rows[0].Args[2] != `["neighbor"]` {
				t.Fatalf("SQLite list control = %v, %v", rows, err)
			}
			vs.SetGraphQuery(graphResultOverride{backend, []string(nil)})
			if rows, err := k.Query(live); err != nil || len(rows) != 1 || rows[0].Args[2] != `[]` {
				t.Fatalf("typed nil slice represents an empty list: got %v, %v", rows, err)
			}
			k.AppendPolicy(fmt.Sprintf(`
				Decl graph_text_result(R) bound [/string].
				Decl graph_text_absent().
				graph_text_result(R) :- query_graph("links", "fixture", R), R = %q.
				graph_text_absent() :- !graph_text_result(%q).
			`, tc.text, tc.text))
			vs.SetGraphQuery(graphResultOverride{backend, tc.text})
			checkText := func() {
				t.Helper()
				rows, err := k.Query("graph_text_result")
				if err != nil || len(rows) != 1 || rows[0].Args[0] != tc.text {
					t.Fatalf("genuine text witness = %v, %v, want %q", rows, err, tc.text)
				}
			}
			checkText()

			vs.SetGraphQuery(graphResultOverride{backend, tc.result})
			wantErr := `query_graph "links": unsupported result type ` + tc.typeName
			checkRejected := func(query string) {
				t.Helper()
				rows, err := k.Query(query)
				if len(rows) != 0 || err == nil || !strings.Contains(err.Error(), wantErr) {
					t.Errorf("Query(%s) = %v, %v; want no rows and %q", query, rows, err, wantErr)
				}
				calls := 0
				err = k.QueryCallback(query, func(Fact) error {
					calls++
					return nil
				})
				if calls != 0 || err == nil || !strings.Contains(err.Error(), wantErr) {
					t.Errorf("QueryCallback(%s) = %d calls, %v; want no calls and %q", query, calls, err, wantErr)
				}
			}
			checkRejected(live)
			checkRejected(fmt.Sprintf(`query_graph("links", "fixture", %q)`, tc.text))
			if err := k.Evaluate(); err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Errorf("Evaluate = %v; want %q", err, wantErr)
			}
			checkRejected("graph_text_result")
			checkRejected("graph_text_absent")

			vs.SetGraphQuery(graphResultOverride{backend, tc.text})
			checkText()
		})
	}
}
