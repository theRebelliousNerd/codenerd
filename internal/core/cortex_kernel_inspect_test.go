package core

import (
	"testing"

	"codenerd/internal/types"
	"github.com/stretchr/testify/require"
)

// twoShardCortex is a Cortex whose shards each own one base predicate and
// derive the unowned gamma from it: gamma is found in both shards, and a read
// of one shard sees half of it.
func twoShardCortex(t *testing.T) (*CortexKernel, *KernelShard, *KernelShard) {
	t.Helper()
	const program = `
Decl alpha(Value).
Decl beta(Value).
Decl gamma(Value).
gamma(X) :- alpha(X).
gamma(X) :- beta(X).
`
	c := NewCortexKernel("cortex")
	var shards []*KernelShard
	for _, cfg := range []KernelShardConfig{
		{Domain: "cortex", OwnedPredicates: []string{"alpha"}},
		{Domain: "other", OwnedPredicates: []string{"beta"}},
	} {
		s, err := NewKernelShard(cfg)
		if err != nil {
			t.Fatalf("NewKernelShard(%s): %v", cfg.Domain, err)
		}
		s.kernel.AppendPolicy(program)
		if err := c.RegisterShard(s); err != nil {
			t.Fatalf("RegisterShard(%s): %v", cfg.Domain, err)
		}
		shards = append(shards, s)
	}
	if err := c.Evaluate(); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if err := c.AssertString("alpha(/a)"); err != nil {
		t.Fatalf("AssertString(alpha): %v", err)
	}
	if err := c.AssertString("beta(/b)"); err != nil {
		t.Fatalf("AssertString(beta): %v", err)
	}
	return c, shards[0], shards[1]
}

// A fact asserted as a string lands in the shard that owns its predicate, as
// one asserted as a Fact does.
func TestCortexKernel_AssertStringLandsInTheOwnersShard(t *testing.T) {
	t.Parallel()
	_, catchAll, other := twoShardCortex(t)
	if rows, _ := other.kernel.Query("beta"); len(rows) != 1 {
		t.Errorf("the owner's shard holds %d beta rows, want 1", len(rows))
	}
	if rows, _ := catchAll.kernel.Query("beta"); len(rows) != 0 {
		t.Errorf("the catch-all holds %d beta rows, want 0: the string went past the owner", len(rows))
	}
}

// A trace reads where the query reads: gamma derives in both shards, and the
// trace has one root per derived fact, as the query has one row per fact.
// The catch-all alone -- what the chat session traced until 2026-09-23 --
// has one of the two.
func TestCortexKernel_TraceQueryReadsWhereTheQueryReads(t *testing.T) {
	t.Parallel()
	c, catchAll, _ := twoShardCortex(t)
	rows, err := c.Query("gamma")
	if err != nil || len(rows) != 2 {
		t.Fatalf("Query(gamma) = %v, %v; the fixture needs two rows", rows, err)
	}
	trace, err := c.TraceQuery(t.Context(), "gamma")
	if err != nil {
		t.Fatalf("TraceQuery: %v", err)
	}
	if len(trace.RootNodes) != len(rows) {
		t.Errorf("trace roots = %d, want one per query row (%d)", len(trace.RootNodes), len(rows))
	}
	if len(trace.AllNodes) < len(trace.RootNodes) {
		t.Errorf("AllNodes (%d) misses roots (%d)", len(trace.AllNodes), len(trace.RootNodes))
	}
	seenIDs := make(map[string]bool)
	for _, node := range trace.AllNodes {
		if seenIDs[node.ID] {
			t.Errorf("merged traces have a duplicate node ID %s", node.ID)
		}
		if node.ParentID != "" && !seenIDs[node.ParentID] {
			t.Errorf("node %s points to missing parent %s", node.ID, node.ParentID)
		}
		seenIDs[node.ID] = true
	}
	single, err := catchAll.kernel.TraceQuery(t.Context(), "gamma")
	if err != nil || len(single.RootNodes) != 1 {
		t.Fatalf("the catch-all's own trace = %v, %v; the fixture needs one root there", single, err)
	}
}

func TestCortexKernel_TraceQuestionMarkQueryUsesOwner(t *testing.T) {
	t.Parallel()
	c, _, _ := twoShardCortex(t)
	const query = "? beta(X)."
	rows, err := c.Query(query)
	if err != nil || len(rows) != 1 {
		t.Fatalf("owner query returned %v, %v, want one result", rows, err)
	}
	trace, err := c.TraceQuery(t.Context(), query)
	if err != nil || len(trace.RootNodes) != 1 || trace.RootNodes[0].FactText != "beta(/b)." {
		t.Fatalf("owner trace returned %v, %v, want proof for beta(/b)", trace, err)
	}
}

// A goal is proved in the shard that derived it; recording is on in every
// shard or it is not on.
func TestCortexKernel_ExplainFindsTheProofInItsShard(t *testing.T) {
	t.Parallel()
	c, _, _ := twoShardCortex(t)
	if c.IsProvenanceEnabled() {
		t.Fatal("provenance on before it was enabled")
	}
	c.EnableProvenance()
	if !c.IsProvenanceEnabled() {
		t.Fatal("EnableProvenance left a shard without recording")
	}
	// A fresh assertion re-evaluates both shards with the recorders on.
	if err := c.AssertString("beta(/c)"); err != nil {
		t.Fatal(err)
	}
	env, err := c.ExplainEnvelope("gamma(/c)", ExplainOptions{})
	if err != nil || len(env.Proofs) == 0 {
		t.Fatalf("ExplainEnvelope(gamma(/c)) = %v, %v; want a proof from the shard that owns beta", env, err)
	}
	if !env.RecordedThisEpoch || env.ProgramDigest == "" {
		t.Errorf("envelope not stamped with its epoch: recorded=%v digest=%q", env.RecordedThisEpoch, env.ProgramDigest)
	}
	if never, err := c.ExplainEnvelope("gamma(/never)", ExplainOptions{}); err != nil || len(never.Proofs) != 0 {
		t.Errorf("ExplainEnvelope of an underived goal = %v, %v; want an envelope without proofs", never, err)
	}
	c.DisableProvenance()
	if c.IsProvenanceEnabled() {
		t.Error("DisableProvenance left recording on")
	}
}

// A simulation copies one kernel over every shard's facts. ShadowMode used to
// clone the catch-all shard, which holds only the facts no other shard owns:
// a what-if was judged without the world, tool and policy facts. On the
// shadow copy a rule whose premises two shards own derives, as a what-if
// needs, and a commit writes back through the Cortex's routing.
func TestShadowKernel_OnTheCortexHoldsEveryShardsFacts(t *testing.T) {
	t.Parallel()
	c, catchAll, other := twoShardCortex(t)
	shadow, err := c.ShadowKernel()
	if err != nil {
		t.Fatalf("ShadowKernel: %v", err)
	}
	for pred, want := range map[string]int{"alpha": 1, "beta": 1, "gamma": 2} {
		if rows, err := shadow.Query(pred); err != nil || len(rows) != want {
			t.Errorf("the shadow holds %d %s rows (%v), want %d", len(rows), pred, err, want)
		}
	}
	if rows, _ := catchAll.kernel.Query("beta"); len(rows) != 0 {
		t.Fatalf("the copy wrote into a shard: the catch-all holds %d beta rows", len(rows))
	}

	sm := NewShadowMode(c)
	if err := sm.parentKernel.Assert(Fact{Predicate: "beta", Args: []any{MangleAtom("/c")}}); err != nil {
		t.Fatalf("assert through the shadow's parent: %v", err)
	}
	if rows, _ := other.kernel.Query("beta"); len(rows) != 2 {
		t.Errorf("a commit's assertion must land in the owner's shard; it holds %d beta rows", len(rows))
	}
	if err := sm.parentKernel.RetractExactFactsBatch([]Fact{{Predicate: "beta", Args: []any{MangleAtom("/c")}}}); err != nil {
		t.Fatalf("retract through the shadow's parent: %v", err)
	}
	if rows, _ := other.kernel.Query("beta"); len(rows) != 1 {
		t.Errorf("a commit's retraction must reach the owner's shard; it holds %d beta rows", len(rows))
	}
}

func TestCortexKernel_TraceDeduplicatesOnlyEqualTypedRoots(t *testing.T) {
	t.Parallel()
	c, first, second := twoShardCortex(t)
	// Both shards can derive the same Name. Only the second shard derives the
	// String with the same decoded Go value.
	for _, fact := range []Fact{
		{Predicate: "beta", Args: []any{MangleAtom("/a")}},
		{Predicate: "beta", Args: []any{types.MangleString("/a")}},
	} {
		if err := c.Assert(fact); err != nil {
			t.Fatal(err)
		}
	}
	// Both shards also emit two same-hash but distinct numeric facts.
	for _, shard := range []*KernelShard{first, second} {
		shard.kernel.AppendPolicy("gamma(0). gamma(0.0).")
	}
	trace, err := c.TraceQuery(t.Context(), "gamma(X)")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"gamma(/a).": true, `gamma("/a").`: true, "gamma(/b).": true,
		"gamma(0).": true, "gamma(0.0).": true,
	}
	for _, root := range trace.RootNodes {
		if !want[root.FactText] {
			t.Errorf("unexpected or repeated root %s", root.FactText)
		}
		delete(want, root.FactText)
	}
	if len(want) > 0 {
		t.Errorf("missing typed roots %v", want)
	}
}

func TestCortexRecordExplanationFindsNonPrimaryProofWithInspectionDisabled(t *testing.T) {
	c, primary, other := twoShardCortex(t)
	// A mixed operator state must stay exactly as it was on each shard.
	primary.kernel.EnableProvenance()
	require.False(t, other.kernel.IsProvenanceEnabled())
	env, err := c.RecordExplanation("gamma(/b)", ExplainOptions{})
	require.NoError(t, err)
	require.True(t, env.RecordedThisEpoch)
	require.Len(t, env.Proofs, 1)
	require.Equal(t, "gamma(/b)", env.Proofs[0].Fact.String())
	require.True(t, primary.kernel.IsProvenanceEnabled())
	require.False(t, other.kernel.IsProvenanceEnabled())
	require.Empty(t, other.kernel.proofs.byPred)
	_, err = c.ExplainEnvelope("gamma(/b)", ExplainOptions{})
	require.ErrorIs(t, err, ErrProvenanceDisabled)
}
