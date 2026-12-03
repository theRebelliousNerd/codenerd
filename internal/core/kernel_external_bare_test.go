package core

import (
	"reflect"
	"testing"

	"codenerd/internal/store"
)

func TestBareHasLearnedReadsDurablePredicates(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	args := []any{"evidence"}
	if err := db.StoreFact("first_witness", args, "fact", 0); err != nil {
		t.Fatal(err)
	}

	k := setupMockKernel(t)
	vs := NewVirtualStore(nil)
	vs.SetLocalDB(db)
	k.SetVirtualStore(vs)

	check := func(query, want string) {
		t.Helper()
		expected := []Fact{{Predicate: "has_learned", Args: []any{want}}}
		if got, err := k.Query(query); err != nil || !reflect.DeepEqual(got, expected) {
			t.Errorf("Query(%q) = %v, %v; want %v", query, got, err, expected)
		}
		var streamed []Fact
		err := k.QueryCallback(query, func(f Fact) error {
			streamed = append(streamed, f)
			return nil
		})
		if err != nil || !reflect.DeepEqual(streamed, expected) {
			t.Errorf("QueryCallback(%q) = %v, %v; want %v", query, streamed, err, expected)
		}
	}
	check("has_learned(P)", "first_witness")
	check("has_learned", "first_witness")

	// Read the external in a rule to materialize the old answer in the
	// kernel's evaluation store. Change only the durable backing store.
	k.AppendPolicy(`
		Decl readback_observation(P) bound [/string].
		readback_observation(P) :- has_learned(P).
	`)
	if rows, err := k.Query("readback_observation"); err != nil || len(rows) != 1 || rows[0].Args[0] != "first_witness" {
		t.Fatalf("could not seed the evaluation cache: %v, %v", rows, err)
	}
	if err := db.DeleteFact("first_witness", args); err != nil {
		t.Fatal(err)
	}
	if err := db.StoreFact("second_witness", args, "fact", 0); err != nil {
		t.Fatal(err)
	}
	check("has_learned(P)", "second_witness")
	check("has_learned", "second_witness")
	rows, err := k.QueryAll()
	if err != nil || len(rows["has_learned"]) != 1 || rows["has_learned"][0].Args[0] != "first_witness" {
		t.Fatalf("QueryAll no longer reports the materialized snapshot: %v, %v", rows["has_learned"], err)
	}
	trace, err := k.TraceQuery(t.Context(), "has_learned")
	if err != nil || len(trace.RootNodes) != 1 || !reflect.DeepEqual(trace.RootNodes[0].Fact.Args, []any{"first_witness"}) {
		t.Fatalf("bare TraceQuery no longer reports the materialized snapshot: %+v, %v", trace, err)
	}

	newDB, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = newDB.Close() })
	if err := newDB.StoreFact("replacement_witness", args, "fact", 0); err != nil {
		t.Fatal(err)
	}
	replacement := NewVirtualStore(nil)
	replacement.SetLocalDB(newDB)
	k.SetVirtualStore(replacement)
	check("has_learned", "replacement_witness")
	if rows, err := k.Query("readback_observation"); err != nil || len(rows) != 1 || rows[0].Args[0] != "replacement_witness" {
		t.Fatalf("evaluation still used the old VirtualStore: %v, %v", rows, err)
	}
}

func TestBareEnumerableExternalMatchesLivePattern(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.StoreFact("observed_fact", []any{"evidence"}, "fact", 0); err != nil {
		t.Fatal(err)
	}
	if err := db.StoreKnowledgeAtom("strategic/vision", "observed vision", 0.8, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := db.LogActivation("observed_activation", 0.6); err != nil {
		t.Fatal(err)
	}
	k := setupMockKernel(t)
	if rows, err := k.Query("has_learned"); err != nil || len(rows) != 0 {
		t.Fatalf("optional VirtualStore: bare Query = %v, %v", rows, err)
	}
	vs := NewVirtualStore(nil)
	vs.SetLocalDB(db)
	k.SetVirtualStore(vs)

	for _, tc := range []struct {
		name, pattern string
		key           string
	}{
		{"has_learned", "has_learned(P)", "observed_fact"},
		{"query_learned", "query_learned(P, A)", "observed_fact"},
		{"query_strategic", "query_strategic(C, T, R)", "/vision"},
		{"query_activations", "query_activations(F, S)", "observed_activation"},
	} {
		want, err := k.Query(tc.pattern)
		if err != nil || len(want) != 1 || want[0].Args[0] != tc.key {
			t.Fatalf("live pattern %s = %v, %v; want durable %q", tc.pattern, want, err, tc.key)
		}
		if got, err := k.Query(tc.name); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("bare Query(%q) = %v, %v; want live %v", tc.name, got, err, want)
		}
		var got []Fact
		if err := k.QueryCallback(tc.name, func(f Fact) error { got = append(got, f); return nil }); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("bare QueryCallback(%q) = %v, %v; want live %v", tc.name, got, err, want)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"has_learned", "query_learned", "query_strategic", "query_activations"} {
		if rows, err := k.Query(name); err == nil || len(rows) != 0 {
			t.Errorf("bare closed-backend Query(%q) = %v, %v; want an error and no rows", name, rows, err)
		}
		if err := k.QueryCallback(name, func(Fact) error { t.Errorf("unexpected callback after failure for %s", name); return nil }); err == nil {
			t.Errorf("bare closed-backend QueryCallback(%q) succeeded", name)
		}
	}
	for _, name := range []string{"query_session", "query_knowledge_graph", "recall_similar"} {
		if rows, err := k.Query(name); err != nil || len(rows) != 0 {
			t.Errorf("bare required-input Query(%q) = %v, %v; want no backend request", name, rows, err)
		}
		if err := k.QueryCallback(name, func(Fact) error { t.Errorf("unexpected required-input row for %s", name); return nil }); err != nil {
			t.Errorf("bare required-input QueryCallback(%q) = %v", name, err)
		}
	}
}
