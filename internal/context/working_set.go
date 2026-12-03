package context

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"codenerd/internal/config"
	"codenerd/internal/core"
	"codenerd/internal/mangle"
	"codenerd/internal/tools"
)

//go:embed working_set.mg
var workingSetPolicy string

//go:embed holographic_render.mg
var holographicRenderPolicy string

// WorkingSet is a tool loop's task-private policy scope and its durable
// observations: the working policy (working_set.mg) decides the loop's regime,
// steering and stops, and what its context ledger carries. It never writes
// facts to the action kernel.
type WorkingSet struct {
	mu     sync.Mutex
	engine *mangle.Engine
	store  *WorkingStore
	root   string
}

// NewWorkingSet builds a task's working set. spans is the working section of
// .nerd/config.json: the policy reads every span it decides with from it
// (config_param rows), and the set refuses to build while one it requires is
// missing, rather than run a loop whose stop and finalize rules can never
// fire.
func NewWorkingSet(root, scope string, spans config.WorkingConfig) (*WorkingSet, error) {
	return NewWorkingSetWithContext(context.Background(), root, scope, spans)
}

// NewWorkingSetWithContext builds the working policy and opens its archive
// using the caller's context for startup.
func NewWorkingSetWithContext(ctx context.Context, root, scope string, spans config.WorkingConfig) (*WorkingSet, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := tools.CanonicalWorkspaceRoot(root)
	if err != nil {
		return nil, err
	}
	params, err := core.GetDefaultContent("policy/config_params.mg")
	if err != nil {
		return nil, err
	}
	cfg := mangle.DefaultConfig()
	cfg.AutoEval = true
	engine, err := mangle.NewEngine(cfg, nil)
	if err != nil {
		return nil, err
	}
	// These private policies declare all their own predicates and share only
	// the configuration parameter rules with the action kernel.
	if err = engine.LoadSchemaSources(
		mangle.SchemaSource{Name: "config_params.mg", Content: params},
		mangle.SchemaSource{Name: "working_set.mg", Content: workingSetPolicy},
		mangle.SchemaSource{Name: "holographic_render.mg", Content: holographicRenderPolicy},
	); err != nil {
		_ = engine.Close()
		return nil, err
	}
	var rows []mangle.Fact
	for _, p := range spans.Params() {
		rows = append(rows, mangle.Fact{Predicate: config.ConfigParamPredicate, Args: []any{p.Key, p.Value}})
	}
	if err = engine.AddFacts(rows); err != nil {
		_ = engine.Close()
		return nil, fmt.Errorf("assert the working spans: %w", err)
	}
	// Facts derived from the spans reach the fact store only when an
	// evaluation runs; before the first Ledger or Continue nothing could read
	// them back.
	if err = engine.Evaluate(); err != nil {
		_ = engine.Close()
		return nil, err
	}
	if missing := engine.QueryFacts("config_param_missing"); len(missing) > 0 {
		_ = engine.Close()
		var keys []string
		for _, f := range missing {
			if len(f.Args) == 2 {
				keys = append(keys, strings.TrimPrefix(fmt.Sprint(f.Args[1]), "/"))
			}
		}
		sort.Strings(keys)
		return nil, fmt.Errorf("the working policy needs %s from the working section of config.json", strings.Join(keys, ", "))
	}
	storage, err := OpenWorkingStoreWithContext(ctx, root, scope)
	if err != nil {
		_ = engine.Close()
		return nil, err
	}
	return &WorkingSet{engine: engine, store: storage, root: root}, nil
}

func (w *WorkingSet) Close() error                                    { _ = w.engine.Close(); return w.store.Close() }
func (w *WorkingSet) Save(ctx context.Context, r WorkingRecord) error { return w.store.Save(ctx, r) }
func (w *WorkingSet) Search(ctx context.Context, query string, offset, limit int) (string, error) {
	return w.store.Search(ctx, query, offset, limit)
}

// Recall returns a page of an archived observation from a character offset;
// a limit of zero or less returns the rest of the body. id is the short
// per-task handle (WorkingStore), not the storage id.
func (w *WorkingSet) Recall(ctx context.Context, id string, offset, limit int) (string, error) {
	r, total, err := w.store.Read(ctx, id, offset, limit)
	if err != nil {
		return "", err
	}
	current := w.Revision(r.Entity)
	data, err := json.Marshal(struct {
		Record          WorkingRecord `json:"record"`
		CurrentRevision string        `json:"current_revision"`
		Stale           bool          `json:"stale"`
		Offset          int           `json:"offset"`
		Total           int           `json:"total_chars"`
		Next            int           `json:"next_offset"`
	}{r, current, !sameWorkingRevision(r.Revision, current), offset, total, min(total, offset+len([]rune(r.Body)))})
	return string(data), err
}

// Handle is the short per-task ordinal for a storage id. The model-facing
// text uses it; the ledger joins observations by the storage id.
func (w *WorkingSet) Handle(ctx context.Context, id string) (string, error) {
	return w.store.Handle(ctx, id)
}

// ResolveHandle maps a short handle back to the storage id and the entity
// the observation was recorded under.
func (w *WorkingSet) ResolveHandle(ctx context.Context, handle string) (id, entity string, err error) {
	return w.store.ResolveHandle(ctx, handle)
}

// Entity names the file an archived observation was recorded under, or ""
// when the store holds no record with that storage id.
func (w *WorkingSet) Entity(ctx context.Context, id string) (string, error) {
	records, err := w.store.Records(ctx, []string{id})
	if err != nil || len(records) == 0 {
		return "", err
	}
	return records[0].Entity, nil
}

// LedgerEntry is one tool result a working request carries whole, or one
// repair payload (Payload): a repair round's prompt, which rides a user turn.
type LedgerEntry struct {
	Call  string // the tool call it answers; a payload's own row id
	ID    string // the observation it holds
	Bytes int    // its rendered size, with any harness text appended to it
	Round int    // the round it entered
	// Payload marks a repair round's prompt (working_payload): retired once a
	// later payload supersedes it (working_retire).
	Payload bool
}

// LedgerRound is what the harness measured for the round being prepared.
type LedgerRound struct {
	// Entries are the results the request carries whole, in arrival order:
	// every Call once, no negative Bytes, and Round never decreasing along
	// the slice (the policy's shed order reads arrival order as round order
	// within a rank; Ledger refuses a ledger that breaks it).
	Entries []LedgerEntry
	// Round is the latest round in the ledger.
	Round int
	// Restated maps an observation to the revision it was last restated at.
	Restated map[string]string
	// Hot are the files whose live observations are shed last (working_hot):
	// the loop's focus and the files it has written.
	Hot []string
	// Recalled are storage ids a recall_context this loop resolved; while that
	// observation is still live the policy does not move it out again
	// (working_recall_held).
	Recalled []string
	// Observe are entities beyond the ledger's own whose revision the harness
	// needs in the same observation epoch (the focus).
	Observe []string
	// Room is what the request's input window leaves for the ledger's
	// results, in bytes: the window less the system prompt, the tool catalog
	// and every message that is not one of Entries (working_ledger_room).
	// The policy compacts past the smaller of it and the configured ceiling.
	Room int
}

// LedgerDecision is the working policy's answer for the round being prepared.
type LedgerDecision struct {
	// Evict names the calls whose results a compaction moves out behind their
	// recall handles (working_evict); empty when the ledger is under its
	// ceiling (no working_compact).
	Evict []string
	// Retire names the repair payloads a later one supersedes
	// (working_retire): carried as their recall handles from this request
	// on, with no compaction and no new epoch.
	Retire []string
	// Restate names the observations still carried whose file changed after
	// they were made, and that have not been restated at its current revision
	// (working_restate).
	Restate []string
	// Revisions is the observation epoch the decision was made on: the
	// current revision of every entity the ledger carries and of every
	// LedgerRound.Observe entity. Bookkeeping that records "restated at" or
	// "viewed at" binds to these, not to a later read the policy never saw.
	Revisions map[string]string
}

// validate checks the host side of the shed order's contract
// (working_shed_run in working_set.mg).
func (r LedgerRound) validate() error {
	seen := make(map[string]bool, len(r.Entries))
	for i, e := range r.Entries {
		if e.Call == "" || seen[e.Call] {
			return fmt.Errorf("working ledger: entry %d: call %q is empty or carried twice", i, e.Call)
		}
		seen[e.Call] = true
		if e.Bytes < 0 {
			return fmt.Errorf("working ledger: entry %d (%s): negative size %d", i, e.Call, e.Bytes)
		}
		if i > 0 && e.Round < r.Entries[i-1].Round {
			return fmt.Errorf("working ledger: entry %d (%s): round %d after round %d; entries must arrive in round order", i, e.Call, e.Round, r.Entries[i-1].Round)
		}
	}
	if r.Room < 0 {
		return fmt.Errorf("working ledger: negative room %d", r.Room)
	}
	return nil
}

// Ledger asks the working policy what this round's request does with its
// ledger: whether it compacts and what goes, and which observations the
// harness restates. Go measures (sizes, rounds, file revisions, which
// entities the task touched, which observations a recall brought back); the
// policy decides. Every revision is observed once, in one epoch (revisions),
// and returned with the decision.
func (w *WorkingSet) Ledger(ctx context.Context, in LedgerRound) (LedgerDecision, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return LedgerDecision{}, err
	}
	if err := in.validate(); err != nil {
		return LedgerDecision{}, err
	}
	var facts []mangle.Fact
	add := func(p string, args ...any) { facts = append(facts, mangle.Fact{Predicate: p, Args: args}) }
	add("working_round_now", int64(in.Round))
	add("working_ledger_room", int64(in.Room))
	var ids []string
	seenID := map[string]bool{}
	for i, e := range in.Entries {
		add("working_ledger", e.Call, e.ID, int64(e.Bytes), int64(e.Round))
		// Arrival order, not call-id order: the shed order's tie-break and its
		// chain position, dense from 0.
		add("working_ledger_seq", e.Call, int64(i))
		if e.Payload {
			add("working_payload", e.ID)
		}
		if !seenID[e.ID] {
			seenID[e.ID] = true
			ids = append(ids, e.ID)
		}
	}
	records, err := w.store.Records(ctx, ids)
	if err != nil {
		return LedgerDecision{}, err
	}
	var entities []string
	seenEntity := map[string]bool{}
	for _, r := range records {
		if !seenEntity[r.Entity] {
			seenEntity[r.Entity] = true
			entities = append(entities, r.Entity)
		}
	}
	revisions := w.revisions(ctx, append(append([]string(nil), entities...), in.Observe...))
	if err := ctx.Err(); err != nil {
		return LedgerDecision{}, err
	}
	for _, r := range records {
		add("working_observation", r.ID, r.Entity, r.Revision, r.Kind, r.Step)
		add("working_digest", r.ID, r.Digest)
		if r.End > 0 {
			add("working_span", r.ID, r.Start, r.End)
		}
	}
	for _, entity := range entities {
		add("working_revision", entity, revisions[entity])
		add("working_entity_file", entity, EntityFile(entity))
		// The task touched this entity: it is a row of the ledger. Live is
		// derived from that fact, not from the text of the result.
		add("working_touch", entity)
	}
	for id, revision := range in.Restated {
		add("working_restated", id, revision)
	}
	seenHot := map[string]bool{}
	for _, file := range in.Hot {
		if file != "" && !seenHot[file] {
			seenHot[file] = true
			add("working_hot", file)
		}
	}
	seenRecall := map[string]bool{}
	for _, id := range in.Recalled {
		if id != "" && !seenRecall[id] {
			seenRecall[id] = true
			add("working_recalled", id)
		}
	}
	// Replace, not accumulate: every one of these describes this round only.
	// A recalled id or a touch left from the previous round would hold a
	// result the loop is no longer carrying.
	if err := w.engine.ReplaceControlFacts(facts, "working_round_now", "working_ledger_room", "working_ledger", "working_ledger_seq", "working_payload", "working_observation", "working_digest", "working_span", "working_revision", "working_restated", "working_entity_file", "working_hot", "working_touch", "working_recalled"); err != nil {
		return LedgerDecision{}, err
	}
	decision := LedgerDecision{Revisions: revisions}
	evict, err := w.engine.Query(ctx, "working_evict(Call)")
	if err != nil {
		return LedgerDecision{}, err
	}
	for _, row := range evict.Bindings {
		if call, _ := row["Call"].(string); call != "" {
			decision.Evict = append(decision.Evict, call)
		}
	}
	retire, err := w.engine.Query(ctx, "working_retire(Call)")
	if err != nil {
		return LedgerDecision{}, err
	}
	for _, row := range retire.Bindings {
		if call, _ := row["Call"].(string); call != "" {
			decision.Retire = append(decision.Retire, call)
		}
	}
	sort.Strings(decision.Retire)
	restate, err := w.engine.Query(ctx, "working_restate(ID)")
	if err != nil {
		return LedgerDecision{}, err
	}
	for _, row := range restate.Bindings {
		if id, _ := row["ID"].(string); id != "" {
			decision.Restate = append(decision.Restate, id)
		}
	}
	sort.Strings(decision.Evict)
	sort.Strings(decision.Restate)
	return decision, nil
}

// Observations returns the archived records with these ids, in no particular
// order; an id the store does not hold is left out.
func (w *WorkingSet) Observations(ctx context.Context, ids []string) ([]WorkingRecord, error) {
	return w.store.Records(ctx, ids)
}

// WorkingProgress is the loop's report to policy at a round boundary. The
// loop counts; the policy (working_set.mg) decides what the counts mean.
type WorkingProgress struct {
	Cycle        bool   // the tail of the tool trace repeats deterministically
	FailedRounds int    // consecutive rounds in which every tool failed
	WriteIntent  bool   // the turn's verb is write-oriented
	Rounds       int    // rounds completed this turn
	Writes       int    // durable writes so far
	SinceWrite   int    // rounds since the last durable write (Rounds when none)
	SinceVerify  int    // rounds since the last focused verification (Rounds when none)
	Regime       string // the regime the round just ran under ("" open, "commit", "repair")

	StructuralAttempts int // structural queries that ran (find_symbol, callers_of, ...)
	StructuralMisses   int // of those, the ones that errored or returned no rows
}

// WorkingDecision is policy's answer. A Stop means the task is unresolved. A
// Finalize means exploration is over and the harness collects the conclusion
// and runs verification. A Nudge is steering text for the model; it never
// ends the loop by itself.
type WorkingDecision struct {
	Continue bool
	Stop     string // working_stop reason, without the leading slash
	Finalize string // working_finalize reason, without the leading slash
	Nudge    string // working_nudge kind, without the leading slash
	Regime   string // working_regime for the next round, without the leading slash
	// SearchOpen is working_search_open: the raw search tools are offered.
	SearchOpen bool
}

// Continue asks policy whether observed execution should continue. A stop is
// an unresolved task, never a successful completion witness.
func (w *WorkingSet) Continue(ctx context.Context, p WorkingProgress) (WorkingDecision, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Plain "/"-prefixed strings: the engine encodes those as name atoms,
	// exactly like the types.MangleAtom form used for user_intent below
	// (convertValueToTypedTerm honours both; the old "MangleAtom became a
	// string constant" failure is pinned fixed in the mangle package).
	flag := "/no"
	if p.Cycle {
		flag = "/yes"
	}
	intent := "/read"
	if p.WriteIntent {
		intent = "/write"
	}
	regime := "/open"
	switch strings.TrimPrefix(strings.TrimSpace(p.Regime), "/") {
	case "commit":
		regime = "/commit"
	case "repair":
		regime = "/repair"
	}
	facts := []mangle.Fact{
		{Predicate: "working_control", Args: []any{flag, int64(p.FailedRounds)}},
		{Predicate: "working_progress", Args: []any{intent, int64(p.Rounds), int64(p.Writes), int64(p.SinceWrite), int64(p.SinceVerify)}},
		{Predicate: "working_regime_now", Args: []any{regime}},
		{Predicate: "working_structural", Args: []any{int64(p.StructuralAttempts), int64(p.StructuralMisses)}},
	}
	// Control facts are not file-keyed and their derivations must not outlive
	// them; ReplaceFactsForFile did neither (see Engine.ReplaceControlFacts).
	if err := w.engine.ReplaceControlFacts(facts, "working_control", "working_progress", "working_regime_now", "working_structural"); err != nil {
		return WorkingDecision{}, err
	}
	first := func(query, variable string) (string, error) {
		rows, err := w.engine.Query(ctx, query)
		if err != nil {
			return "", err
		}
		if len(rows.Bindings) == 0 {
			return "", nil
		}
		return strings.TrimPrefix(fmt.Sprint(rows.Bindings[0][variable]), "/"), nil
	}
	var decision WorkingDecision
	var err error
	if decision.Stop, err = first("working_stop(Reason)", "Reason"); err != nil {
		return WorkingDecision{}, err
	}
	if decision.Stop != "" {
		return decision, nil
	}
	if decision.Finalize, err = first("working_finalize(Reason)", "Reason"); err != nil {
		return WorkingDecision{}, err
	}
	if decision.Nudge, err = first("working_nudge(Kind)", "Kind"); err != nil {
		return WorkingDecision{}, err
	}
	if decision.Regime, err = first("working_regime(Regime)", "Regime"); err != nil {
		return WorkingDecision{}, err
	}
	open, err := w.engine.Query(ctx, "working_search_open()")
	if err != nil {
		return WorkingDecision{}, err
	}
	decision.SearchOpen = len(open.Bindings) > 0
	rows, err := w.engine.Query(ctx, "working_continue()")
	if err != nil {
		return WorkingDecision{}, err
	}
	decision.Continue = len(rows.Bindings) > 0
	return decision, nil
}

// RepeatThreshold is the policy's span for a deterministic trace cycle
// (working_repeat_threshold). The loop is the only side that can see the tool
// trace, so it does the measuring and reports the verdict as working_control/2;
// the span it measures against is policy's to set, like the nudge, commit,
// finalize and stall spans beside it. Read through QueryFacts: the query path
// answers nothing for a fact derived from a base fact alone, while the rules
// that join on it evaluate fine.
func (w *WorkingSet) RepeatThreshold(context.Context) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	facts := w.engine.QueryFacts("working_repeat_threshold")
	if len(facts) == 0 || len(facts[0].Args) != 1 {
		return 0, fmt.Errorf("working policy declares no working_repeat_threshold")
	}
	n, err := strconv.Atoi(fmt.Sprint(facts[0].Args[0]))
	if err != nil || n < 2 {
		return 0, fmt.Errorf("working_repeat_threshold must be at least 2, got %v", facts[0].Args[0])
	}
	return n, nil
}
