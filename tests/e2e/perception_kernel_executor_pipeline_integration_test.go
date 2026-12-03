//go:build integration

package e2e_test

import (
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/mangle"
	"codenerd/internal/perception"
	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/stretchr/testify/require"
)

const pipelineReviewResponse = `{"understanding":{
	"primary_intent":"review","semantic_type":"state","action_type":"review","domain":"architecture",
	"scope":{"level":"file","target":"guide.md","file":"docs/guide.md"},
	"user_constraints":["read_only"],"confidence":0.9,
	"suggested_approach":{"mode":"normal","primary_shard":"coder","tools_needed":["read_file"]}
},"surface_response":"I can review the guide."}`

func newPipelineClassifier(t *testing.T, replies ...string) (*perception.UnderstandingTransducer, *core.RealKernel) {
	t.Helper()
	kernel, err := core.NewRealKernelWithWorkspace(t.TempDir())
	require.NoError(t, err)
	tr, ok := newPerceptionTransducer(t, newPCEMockClient(replies...)).(*perception.UnderstandingTransducer)
	require.True(t, ok)
	tr.SetKernel(kernel)
	return tr, kernel
}

func requirePipelineFact(t *testing.T, kernel *core.RealKernel, predicate string, args ...any) {
	t.Helper()
	facts, err := kernel.Query(predicate)
	require.NoError(t, err)
	require.Equal(t, []core.Fact{{Predicate: predicate, Args: args}}, facts)
}

func TestE2E_Pipeline_ReadOnlyClassificationPublishesExactRoutingFacts(t *testing.T) {
	const explainResponse = `{"understanding":{
		"primary_intent":"explain","semantic_type":"mechanism","action_type":"explain","domain":"testing",
		"scope":{"level":"function","target":"retryLoop","file":"worker.go","symbol":"retryLoop"},
		"user_constraints":["read_only"],"confidence":0.85,
		"signals":{"is_question":true},
		"suggested_approach":{"mode":"normal","primary_shard":"coder","tools_needed":["read_file"]}
	},"surface_response":"I can explain the retry loop."}`

	tr, kernel := newPipelineClassifier(t, pipelineReviewResponse, explainResponse)
	ctx := t.Context()
	review, err := tr.ParseIntent(ctx, "Review docs/guide.md without modifying it.")
	require.NoError(t, err)
	require.Equal(t, perception.ClassificationAdmitted, review.Outcome.Disposition)
	require.Equal(t, []any{types.MangleAtom("/current_intent"), types.MangleAtom("/query"),
		types.MangleAtom("/review"), "docs/guide.md", "read_only"}, review.ToFact().Args)
	requirePipelineFact(t, kernel, "current_understanding", "/state", "/review", "/architecture", "/file")
	requirePipelineFact(t, kernel, "derived_primary_shard", "/reviewer")

	explanation, err := tr.ParseIntent(ctx, "Explain the retryLoop function in worker.go without changes.")
	require.NoError(t, err)
	require.Equal(t, perception.ClassificationAdmitted, explanation.Outcome.Disposition)
	fact := explanation.ToFact()
	require.Equal(t, core.Fact{Predicate: "user_intent", Args: []any{
		types.MangleAtom("/current_intent"), types.MangleAtom("/query"),
		types.MangleAtom("/explain"), "retryLoop", "read_only",
	}}, fact)
	requirePipelineFact(t, kernel, "current_understanding", "/mechanism", "/explain", "/testing", "/function")
	understanding := tr.GetLastUnderstanding()
	require.NotNil(t, understanding)
	require.NotNil(t, understanding.Routing)
	require.True(t, understanding.IsReadOnly())
	require.Subset(t, understanding.Routing.BlockedTools, []string{"write_file", "edit_file"})

	require.NoError(t, kernel.Assert(fact))
	rows, err := kernel.QueryBound("user_intent", 5, map[int]any{2: types.MangleAtom("/explain"), 3: "retryLoop"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	// A quoted string with the same spelling does not match the verb name.
	rows, err = kernel.QueryBound("user_intent", 5, map[int]any{2: "/explain"})
	require.NoError(t, err)
	require.Empty(t, rows)

	wrongType := explanation.ToFact()
	wrongType.Args[3] = types.MangleAtom("/retryLoop")
	require.Error(t, kernel.Assert(wrongType))
	requirePipelineFact(t, kernel, "user_intent", "/current_intent", "/query", "/explain", "retryLoop", "read_only")
}

func TestE2E_Pipeline_MalformedClassificationReplacesOnlyItsOutcome(t *testing.T) {
	const current = "/current_intent"
	const independent = "/independent_intent"
	tr, kernel := newPipelineClassifier(t, pipelineReviewResponse,
		`{"understanding":{"semantic_type":"state","action_type":17,"confidence":0.9}}`)

	review, err := tr.ParseIntent(t.Context(), "Review docs/guide.md without modifying it.")
	require.NoError(t, err)
	require.Equal(t, perception.ClassificationAdmitted, review.Outcome.Disposition)
	require.NoError(t, perception.AdmitClassification(kernel, current, review))
	require.NoError(t, perception.AdmitClassification(kernel, independent, review))

	invalid, err := tr.ParseIntent(t.Context(), "Explain this glossary entry without changes.")
	require.NoError(t, err)
	require.Equal(t, perception.ClassificationInvalidResponse, invalid.Outcome.Disposition)
	require.Nil(t, tr.GetLastUnderstanding())
	var stop *perception.ClassificationStop
	require.ErrorAs(t, perception.AdmitClassification(kernel, current, invalid), &stop)
	require.Equal(t, "/retry", stop.Action)
	requirePipelineFact(t, kernel, "classification_failed", current)
	rows, err := kernel.Query("classification_outcome")
	require.NoError(t, err)
	require.Len(t, rows, 2)
	dispositions := make(map[string]string, 2)
	for _, row := range rows {
		require.Len(t, row.Args, 5)
		dispositions[types.ExtractString(row.Args[0])] = types.ExtractString(row.Args[1])
	}
	require.Equal(t, map[string]string{current: "/invalid_response", independent: "/admitted"}, dispositions)
}

func TestE2E_Pipeline_MangleParserPreservesConstantRule(t *testing.T) {
	const declarations = "Decl invariant_check(Value).\nDecl system_active().\n"
	const rule = "invariant_check(16) :- system_active()."
	unit, err := mangle.ParseUnit(strings.NewReader(declarations + rule))
	require.NoError(t, err)
	require.Len(t, unit.Clauses, 1)
	require.Equal(t, rule, unit.Clauses[0].String())
	_, err = analysis.Analyze([]parse.SourceUnit{unit}, nil)
	require.NoError(t, err)

	_, err = mangle.ParseUnit(strings.NewReader(declarations + "invariant_check(16) :- system_active(."))
	require.Error(t, err)

	unbound, err := mangle.ParseUnit(strings.NewReader(declarations + "invariant_check(Value) :- system_active()."))
	require.NoError(t, err)
	_, err = analysis.Analyze([]parse.SourceUnit{unbound}, nil)
	require.Error(t, err)
}
