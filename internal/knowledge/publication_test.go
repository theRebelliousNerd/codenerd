package knowledge

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"
	"strings"
	"testing"
	"time"
)

type labelCollisionSource struct{ revision int }

func (*labelCollisionSource) Name() string { return "context7" }

func (s *labelCollisionSource) Acquire(_ context.Context, subject Subject) ([]Atom, error) {
	return []Atom{{Concept: "context7/" + slug(subject.Key()) + "/section_0", Content: fmt.Sprintf("%s revision %d", subject.Topic, s.revision), Source: s.Name()}}, nil
}

func knowledgeContents(t *testing.T, db *store.LocalStore) []string {
	t.Helper()
	rows, err := db.GetAllKnowledgeAtoms()
	if err != nil {
		t.Fatal(err)
	}
	var result []string
	for _, row := range rows {
		result = append(result, row.Content)
	}
	sort.Strings(result)
	return result
}

func TestRefreshOwnsExactRowsAndRollsBackFailedPublication(t *testing.T) {
	db := newKB(t)
	source := &labelCollisionSource{revision: 1}
	acq := Acquirer{Sources: []Source{source}}
	subjects := []Subject{{Topic: "C++"}, {Topic: "C#"}}
	if n, _, err := Fill(t.Context(), db, acq, subjects); err != nil || n != 2 {
		t.Fatalf("fill = %d, %v", n, err)
	}
	source.revision = 2
	if _, err := db.GetDB().Exec(`CREATE TRIGGER stop_replacement BEFORE INSERT ON knowledge_atoms
		WHEN NEW.content LIKE '%revision 2' BEGIN SELECT RAISE(ABORT, 'test write failure'); END`); err != nil {
		t.Fatal(err)
	}
	if n, _, err := Refresh(t.Context(), db, acq, subjects[:1]); err == nil || !strings.Contains(err.Error(), "test write failure") || n != 0 {
		t.Fatalf("failed refresh = %d, %v", n, err)
	}
	if got := knowledgeContents(t, db); !reflect.DeepEqual(got, []string{"C# revision 1", "C++ revision 1"}) {
		t.Fatalf("failed refresh changed held rows: %q", got)
	}
	if _, err := db.GetDB().Exec(`DROP TRIGGER stop_replacement`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetDB().Exec(`CREATE TRIGGER stop_receipt BEFORE UPDATE ON knowledge_acquisitions
		BEGIN SELECT RAISE(ABORT, 'test receipt failure'); END`); err != nil {
		t.Fatal(err)
	}
	if n, _, err := Refresh(t.Context(), db, acq, subjects[:1]); err == nil || !strings.Contains(err.Error(), "test receipt failure") || n != 0 {
		t.Fatalf("failed receipt = %d, %v", n, err)
	}
	if got := knowledgeContents(t, db); !reflect.DeepEqual(got, []string{"C# revision 1", "C++ revision 1"}) {
		t.Fatalf("failed receipt changed held rows: %q", got)
	}
	if _, err := db.GetDB().Exec(`DROP TRIGGER stop_receipt`); err != nil {
		t.Fatal(err)
	}
	if n, _, err := Refresh(t.Context(), db, acq, subjects[:1]); err != nil || n != 1 {
		t.Fatalf("refresh retry = %d, %v", n, err)
	}
	if got := knowledgeContents(t, db); !reflect.DeepEqual(got, []string{"C# revision 1", "C++ revision 2"}) {
		t.Fatalf("refresh touched the sibling with the exact same concept: %q", got)
	}
	if _, err := db.GetDB().Exec(`DELETE FROM knowledge_atoms WHERE content='C++ revision 2'`); err != nil {
		t.Fatal(err)
	}
	facts, err := Measure(t.Context(), db.GetDB(), types.MangleAtom("/testagent"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	k, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	facts = append(facts, types.Fact{Predicate: "knowledge_source_available", Args: []any{"context7"}})
	if err := k.AssertBatch(facts); err != nil {
		t.Fatal(err)
	}
	repairs, err := k.QueryBound("knowledge_refresh", 3, map[int]any{0: types.MangleAtom("/testagent"), 2: types.MangleAtom("/retry")})
	if err != nil || len(repairs) != 1 || types.ExtractString(repairs[0].Args[1]) != "C++" {
		t.Fatalf("missing row did not yield the exact retry: %+v, %v", repairs, err)
	}
	source.revision = 3
	if n, out, err := Fill(t.Context(), db, acq, subjects); err != nil || n != 1 || len(out) != 1 || out[0].Subject != "C++" {
		t.Fatalf("fill did not recover missing canonical rows: %d, %+v, %v", n, out, err)
	}
}

func TestGoDocRejectsVersionItDidNotObserve(t *testing.T) {
	source := GoDocSource{Workspace: "/ws", Run: func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
		if args[0] == "list" {
			return []byte("v1.2.0"), nil
		}
		return nil, errors.New("go doc ran before the declared version was verified")
	}}
	_, err := source.Acquire(t.Context(), Subject{Topic: "example", Module: "example.com/lib", Ecosystem: "go", Version: "v1.3.0"})
	if err == nil || !strings.Contains(err.Error(), "v1.2.0") || !strings.Contains(err.Error(), "v1.3.0") {
		t.Fatalf("version mismatch = %v", err)
	}
}

type blockedKnowledgeEmbedding struct {
	entered, resumed chan struct{}
}

func (e blockedKnowledgeEmbedding) Embed(ctx context.Context, text string) ([]float32, error) {
	if strings.Contains(text, "revision 1") {
		close(e.entered)
		select {
		case <-e.resumed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []float32{1, 0}, nil
}

func (e blockedKnowledgeEmbedding) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	vecs := make([][]float32, len(texts))
	for i, text := range texts {
		vec, err := e.Embed(ctx, text)
		if err != nil {
			return nil, err
		}
		vecs[i] = vec
	}
	return vecs, nil
}

func (blockedKnowledgeEmbedding) Dimensions() int { return 2 }
func (blockedKnowledgeEmbedding) Name() string    { return "test:knowledge-publication" }

func TestRetiredAcquisitionCannotPublishDelayedEmbedding(t *testing.T) {
	db := newKB(t)
	embedder := blockedKnowledgeEmbedding{entered: make(chan struct{}), resumed: make(chan struct{})}
	db.SetEmbeddingEngine(embedder)
	defer close(embedder.resumed)
	first := Acquirer{Sources: []Source{&labelCollisionSource{revision: 1}}}
	second := Acquirer{Sources: []Source{&labelCollisionSource{revision: 2}}}
	subject := []Subject{{Topic: "ordinary docs"}}
	done := make(chan error, 1)
	go func() {
		_, _, err := Fill(t.Context(), db, first, subject)
		done <- err
	}()
	select {
	case <-embedder.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first publication did not reach the embedder")
	}
	if _, _, err := Refresh(t.Context(), db, second, subject); err != nil {
		t.Fatal(err)
	}
	embedder.resumed <- struct{}{}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var old, current int
	if err := db.GetDB().QueryRow(`SELECT COUNT(CASE WHEN content LIKE '%revision 1' THEN 1 END),
		COUNT(CASE WHEN content LIKE '%revision 2' THEN 1 END) FROM vectors`).Scan(&old, &current); err != nil {
		t.Fatal(err)
	}
	if old != 0 || current != 1 {
		t.Fatalf("old vectors=%d, current vectors=%d", old, current)
	}
}

type renamedLegacySource struct{}

func (renamedLegacySource) Name() string { return "context7" }

func (s renamedLegacySource) Acquire(_ context.Context, subject Subject) ([]Atom, error) {
	return []Atom{{Concept: "context7/new/" + subject.Topic, Content: "new " + subject.Topic, Source: s.Name()}}, nil
}

func TestLegacyAmbiguitySurvivesSequentialReceiptReplacement(t *testing.T) {
	db := newKB(t)
	if err := ensureAcquisitionsTable(t.Context(), db.GetDB()); err != nil {
		t.Fatal(err)
	}
	if err := db.StoreKnowledgeAtom("context7/c/section_0", "old row with uncertain owner", 0.5, "context7"); err != nil {
		t.Fatal(err)
	}
	for _, topic := range []string{"C++", "C#"} {
		if _, err := db.GetDB().Exec(`INSERT INTO knowledge_acquisitions
			(source, subject, status, atoms, detail, attempted_at, concepts, version)
			VALUES('context7', ?, 'acquired', 1, '', '2026-10-01', 'context7/c/section_0', '')`, topic); err != nil {
			t.Fatal(err)
		}
	}
	for _, topic := range []string{"C++", "C#"} {
		if _, _, err := Fill(t.Context(), db, Acquirer{Sources: []Source{renamedLegacySource{}}}, []Subject{{Topic: topic}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := knowledgeContents(t, db); !reflect.DeepEqual(got, []string{"new C#", "new C++", "old row with uncertain owner"}) {
		t.Fatalf("legacy row changed owners after the first receipt was replaced: %q", got)
	}
}

func TestUsageRollbackAndObservationOrder(t *testing.T) {
	db := newKB(t).GetDB()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if _, err := db.Exec(usageSchema + `; CREATE TRIGGER fail_usage BEFORE INSERT ON knowledge_usage
		WHEN NEW.concept='second' BEGIN SELECT RAISE(ABORT,'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := RecordRetrieval(t.Context(), db, []string{"first", "second"}, now); err == nil {
		t.Fatal("expected the second usage write to fail")
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM knowledge_usage").Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial consultation was published: count=%d, %v", count, err)
	}
	const query = "ordinary knowledge question"
	writeMiss := func(offset time.Duration) {
		t.Helper()
		if err := RecordMiss(t.Context(), db, query, now.Add(offset)); err != nil {
			t.Fatal(err)
		}
	}
	recover := func(offset time.Duration) {
		t.Helper()
		if err := RecordRecovery(t.Context(), db, query, now.Add(offset)); err != nil {
			t.Fatal(err)
		}
	}
	hasRecovery := func() bool {
		t.Helper()
		facts, err := Measure(t.Context(), db, "/agent", now.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range facts {
			if f.Predicate == "knowledge_miss_recovered" {
				return true
			}
		}
		return false
	}
	writeMiss(100 * time.Millisecond)
	recover(200 * time.Millisecond)
	recover(50 * time.Millisecond)
	if !hasRecovery() {
		t.Fatal("an older delivery undid recovery")
	}
	writeMiss(300 * time.Millisecond)
	writeMiss(150 * time.Millisecond)
	if hasRecovery() {
		t.Fatal("a newer miss in the same second remained recovered")
	}
}

func TestWebAcquisitionPreservesEcosystemAndParagraphBoundaries(t *testing.T) {
	good := strings.Repeat("界", 51)
	searcher := &fakeSearcher{supports: true, result: &types.GroundedWebSearchResult{
		Text:      good + "\r\n\r\n" + strings.Repeat("短", 20) + "\r\n\r\n" + good,
		Citations: []types.GroundedCitation{{URL: "https://example.com/docs"}},
	}}
	atoms, err := (WebSource{Provider: "docs", Searcher: searcher}).Acquire(t.Context(),
		Subject{Topic: "release migration", Module: "example", Ecosystem: "npm", Version: "2.0.0"})
	if err != nil || len(atoms) != 2 {
		t.Fatalf("paragraphs were incorrectly merged or admitted: %v, %v", atoms, err)
	}
	if len(searcher.queries) != 1 || !strings.Contains(searcher.queries[0], "npm package example at version 2.0.0") {
		t.Fatalf("wrong research target: %v", searcher.queries)
	}
}

func TestDeliberatePruneDoesNotRetryUntilDemandReturns(t *testing.T) {
	db := newKB(t)
	source := &labelCollisionSource{revision: 1}
	acq := Acquirer{Sources: []Source{source}}
	subjects := []Subject{{Topic: "retired docs"}}
	if _, _, err := Fill(t.Context(), db, acq, subjects); err != nil {
		t.Fatal(err)
	}
	generation, err := db.KnowledgeGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if n, err := db.DeleteKnowledgeAtomsByIDThrough(generation, generation.Atoms); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	if n, out, err := Fill(t.Context(), db, acq, subjects); err != nil || n != 0 || len(out) != 0 {
		t.Fatalf("fill reacquired deliberately retired row: %d, %v, %v", n, out, err)
	}
	agent := types.MangleAtom("/testagent")
	facts, err := Measure(t.Context(), db.GetDB(), agent, time.Now().AddDate(0, 0, 7))
	if err != nil {
		t.Fatal(err)
	}
	facts = append(facts,
		types.Fact{Predicate: "knowledge_wanted", Args: []any{agent, "retired docs"}},
		types.Fact{Predicate: "knowledge_source_available", Args: []any{"context7"}})
	k, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	if err := k.AssertBatch(facts); err != nil {
		t.Fatal(err)
	}
	reasons, err := k.QueryBound("knowledge_refresh", 3, map[int]any{0: agent})
	if err != nil || len(reasons) != 0 {
		t.Fatalf("policy tried to reacquire retired evidence: %+v %v", reasons, err)
	}
	if err := k.Assert(types.Fact{Predicate: "knowledge_miss", Args: []any{agent, "retired docs", int64(1)}}); err != nil {
		t.Fatal(err)
	}
	reasons, err = k.QueryBound("knowledge_refresh", 3, map[int]any{0: agent})
	if err != nil || len(reasons) != 1 || types.ExtractString(reasons[0].Args[2]) != "/gap" {
		t.Fatalf("a new gap did not authorize reacquisition: %+v %v", reasons, err)
	}
}

func TestPrunePolicyCorrelatesAgeWithTheExactRow(t *testing.T) {
	db := newKB(t)
	const concept = "web/colliding"
	if err := db.StoreKnowledgeAtom(concept, "older body", 0.8, "web"); err != nil {
		t.Fatal(err)
	}
	var old int64
	if err := db.GetDB().QueryRow("SELECT id FROM knowledge_atoms WHERE content='older body'").Scan(&old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetDB().Exec("UPDATE knowledge_atoms SET created_at=datetime('now','-90 days') WHERE id=?", old); err != nil {
		t.Fatal(err)
	}
	if err := db.StoreKnowledgeAtom(concept, "fresh body", 0.8, "web"); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if err := RecordRetrieval(t.Context(), db.GetDB(), []string{"independent consulted topic"}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	agent := types.MangleAtom("/testagent")
	facts, err := Measure(t.Context(), db.GetDB(), agent, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	k, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	if err := k.AssertBatch(facts); err != nil {
		t.Fatal(err)
	}
	selected, err := k.QueryBound("knowledge_prune", 4, map[int]any{0: agent})
	if err != nil || len(selected) != 1 || selected[0].Args[2] != old {
		t.Fatalf("prune did not select only the old row: %+v, %v", selected, err)
	}
	generation, err := db.KnowledgeGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if n, err := db.DeleteKnowledgeAtomsByIDThrough(generation, selected[0].Args[2].(int64)); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	if got := knowledgeContents(t, db); !reflect.DeepEqual(got, []string{"fresh body"}) {
		t.Fatalf("same-label sibling did not survive: %v", got)
	}
}

func BenchmarkFillReusesCompleteReceipt(b *testing.B) {
	db, err := store.NewLocalStore(filepath.Join(b.TempDir(), "knowledge.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	if _, err := db.GetDB().Exec(`WITH RECURSIVE row(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM row WHERE n<2048)
		INSERT INTO knowledge_atoms(concept,content,source) SELECT 'archive/'||n, ?, 'archive' FROM row`,
		strings.Repeat("ordinary historical knowledge. ", 32)); err != nil {
		b.Fatal(err)
	}
	acq := Acquirer{Sources: []Source{&labelCollisionSource{revision: 1}}}
	subjects := []Subject{{Topic: "current documentation"}}
	if _, _, err := Fill(b.Context(), db, acq, subjects); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if n, outcomes, err := Fill(b.Context(), db, acq, subjects); err != nil || n != 0 || len(outcomes) != 0 {
			b.Fatalf("cached fill = %d, %+v, %v", n, outcomes, err)
		}
	}
}
