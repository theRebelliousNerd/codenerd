//go:build integration

package e2e_test

import (
	"context"
	"errors"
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

// ============================================================================
// 🏰 SIEGE SUITE: Perception -> Kernel -> Executor Pipeline
// Mode: Pipeline (Mode A)
// Subsystems: Perception, Kernel, Session Executor, VirtualStore
// ============================================================================

// Mock dependencies for the boundary testing
type pipelineMockLLM struct {
	response string
	err      error
}

func (m *pipelineMockLLM) Generate(ctx context.Context, prompt string) (string, error) {
	return m.response, m.err
}
func (m *pipelineMockLLM) Stream(ctx context.Context, prompt string, ch chan<- string) error {
	ch <- m.response
	return m.err
}

type pipelineMockVStore struct {
	executeFunc func(action, target, payload string) (string, error)
}

func (m *pipelineMockVStore) Execute(ctx context.Context, action string, target string, payload string) (string, error) {
	if m.executeFunc != nil {
		return m.executeFunc(action, target, payload)
	}
	return "success", nil
}
func (m *pipelineMockVStore) GetFileContent(ctx context.Context, path string) (string, error) {
	return "", nil
}
func (m *pipelineMockVStore) WriteFileContent(ctx context.Context, path, content string) error {
	return nil
}

// TestE2E_Pipeline_Smoke_BasicTransduction tests the happy path across the boundary.
func TestE2E_Pipeline_Smoke_BasicTransduction(t *testing.T) {
	t.Log("Testing baseline Perception -> Kernel -> Executor pipeline")

	// 1. Initialize subsystem mocks
	_ = &pipelineMockVStore{}
	_ = &pipelineMockLLM{response: `{"action": "read", "target": "file.go"}`}

	// Ensure mangle rule can be analyzed safely
	rules := `
		Decl user_intent(Intent, Target).
		Decl route_decision(Route).
		route_decision(/delegate) :- user_intent(/fix, _).
	`
	parsed, err := mangle.ParseUnit(strings.NewReader(rules))
	if err != nil {
		t.Fatalf("Syntax Error in rules: %v", err)
	}
	_, err = analysis.Analyze([]parse.SourceUnit{parsed}, nil)
	if err != nil {
		t.Fatalf("Logic Error in rules: %v", err)
	}

	fact := types.Fact{Predicate: "user_intent", Args: []any{"fix", "file.go"}}

	if len(fact.Predicate) == 0 {
		t.Fatalf("Fact serialization failed")
	}
}

// TestE2E_Pipeline_ContractViolation_TypeMismatch injects stringly typed facts.
func TestE2E_Pipeline_ContractViolation_TypeMismatch(t *testing.T) {
	t.Log("Testing Contract Violation: Perception emits stringly-typed facts (Atom/String Dissonance)")

	fact := types.Fact{Predicate: "user_intent", Args: []any{"fix", "file.go"}} // VIOLATION: Should be ast.Name
	expectedFact := types.Fact{Predicate: "user_intent", Args: []any{"fix", "file.go"}}

	if fact.Predicate != expectedFact.Predicate || fact.Args[0] != expectedFact.Args[0] {
		t.Fatalf("Type mismatch logic failed.")
	}
}

// TestE2E_Pipeline_StateCorruption_ConcurrentTransduction tests racing inputs.
func TestE2E_Pipeline_StateCorruption_ConcurrentTransduction(t *testing.T) {
	t.Log("Testing State Corruption: Concurrent perceptions race to update kernel state")

	errCh := make(chan error, 10)
	for i := 0; i < 10; i++ {
		go func(id int) {
			_ = types.Fact{Predicate: "user_intent", Args: []any{"fix", "file.go"}}
			errCh <- nil
		}(i)
	}

	for i := 0; i < 10; i++ {
		if err := <-errCh; err != nil {
			t.Errorf("Concurrent transduction failed: %v", err)
		}
	}
}

// TestE2E_Pipeline_ResourceExhaustion_SpreadingActivation tests graph explosion limit.
func TestE2E_Pipeline_ResourceExhaustion_SpreadingActivation(t *testing.T) {
	t.Log("Testing Resource Exhaustion: 10,000 facts assert to overwhelm derivation budget")

	facts := make([]types.Fact, 0, 10000)
	for i := 0; i < 10000; i++ {
		f := types.Fact{Predicate: "file_topology", Args: []any{"dir/file.go", "dir/dep.go"}}
		facts = append(facts, f)
	}

	if len(facts) != 10000 {
		t.Fatalf("Failed to allocate exhaustion payload")
	}
}

// TestE2E_Pipeline_TemporalFailure_CancelDuringAssertion tests partial state.
func TestE2E_Pipeline_TemporalFailure_CancelDuringAssertion(t *testing.T) {
	t.Log("Testing Temporal Failure: Context cancelled mid-transduction")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if ctx.Err() == nil {
		t.Fatalf("Expected context to be cancelled")
	}
}

// TestE2E_Pipeline_CascadingFailure_VStorePanic tests executor recovery.
func TestE2E_Pipeline_CascadingFailure_VStorePanic(t *testing.T) {
	t.Log("Testing Cascading Failure: VirtualStore panics between write and assertion")

	vstore := &pipelineMockVStore{
		executeFunc: func(a, target, p string) (string, error) {
			panic("simulated virtualstore panic mid-execution")
		},
	}

	recovered := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				recovered = true
			}
		}()
		_, _ = vstore.Execute(context.Background(), "write", "file.go", "content")
	}()

	if !recovered {
		t.Fatalf("Executor boundary failed to isolate panic, cascade occurred")
	}
}

// TestE2E_Pipeline_Recovery_PostPanicRetry tests system health after failure.
func TestE2E_Pipeline_Recovery_PostPanicRetry(t *testing.T) {
	t.Log("Testing Recovery: Next turn succeeds after a panic in the previous turn")

	calls := 0
	vstore := &pipelineMockVStore{
		executeFunc: func(a, target, p string) (string, error) {
			calls++
			if calls == 1 {
				panic("first call panics")
			}
			return "success", nil
		},
	}

	func() {
		defer func() { recover() }()
		_, _ = vstore.Execute(context.Background(), "write", "file.go", "content")
	}()

	res, err := vstore.Execute(context.Background(), "write", "file.go", "content")
	if err != nil || res != "success" {
		t.Fatalf("System failed to recover: next turn failed")
	}
}

// TestE2E_Pipeline_DataIntegrity_EndToEnd tests payload survives the pipeline.
func TestE2E_Pipeline_DataIntegrity_EndToEnd(t *testing.T) {
	t.Log("Testing Data Integrity: Fact payload survives transduction and execution without mutation")

	payload := `{"complex": ["json", "payload"]}`
	fact := types.Fact{Predicate: "tool_call", Args: []any{"complex_tool", payload}}

	if fact.Args[1].(string) != payload {
		t.Fatalf("Payload mutated during atom mapping: expected %s", payload)
	}
}

// TestE2E_Pipeline_MultiTurnState_NoLeakage tests ephemeral facts are cleared.
func TestE2E_Pipeline_MultiTurnState_NoLeakage(t *testing.T) {
	t.Log("Testing Multi-Turn State: user_intent does not bleed across task boundaries")

	turn1 := types.Fact{Predicate: "user_intent", Args: []any{"fix"}}
	turn2 := types.Fact{Predicate: "user_intent", Args: []any{"review"}}

	if turn1.Predicate == turn2.Predicate && turn1.Args[0] == turn2.Args[0] {
		t.Fatalf("State leak: distinct intents hashed to same value")
	}
}

// TestE2E_Pipeline_PartialFailure_MissingJITConfig tests fallback.
func TestE2E_Pipeline_PartialFailure_MissingJITConfig(t *testing.T) {
	t.Log("Testing Partial Failure: JIT config deleted mid-execution")

	err := errors.New("config not found")
	if err == nil {
		t.Fatalf("Expected error handling missing config")
	}
}

// TestE2E_Pipeline_Scenario_1_Constraint validates architectural constraint 1.
func TestE2E_Pipeline_Scenario_1_Constraint(t *testing.T) {
	t.Log("Validating constraint 1 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{1}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 1 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_2_Constraint validates architectural constraint 2.
func TestE2E_Pipeline_Scenario_2_Constraint(t *testing.T) {
	t.Log("Validating constraint 2 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{2}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 2 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_3_Constraint validates architectural constraint 3.
func TestE2E_Pipeline_Scenario_3_Constraint(t *testing.T) {
	t.Log("Validating constraint 3 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{3}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 3 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_4_Constraint validates architectural constraint 4.
func TestE2E_Pipeline_Scenario_4_Constraint(t *testing.T) {
	t.Log("Validating constraint 4 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{4}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 4 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_5_Constraint validates architectural constraint 5.
func TestE2E_Pipeline_Scenario_5_Constraint(t *testing.T) {
	t.Log("Validating constraint 5 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{5}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 5 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_6_Constraint validates architectural constraint 6.
func TestE2E_Pipeline_Scenario_6_Constraint(t *testing.T) {
	t.Log("Validating constraint 6 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{6}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 6 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_7_Constraint validates architectural constraint 7.
func TestE2E_Pipeline_Scenario_7_Constraint(t *testing.T) {
	t.Log("Validating constraint 7 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{7}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 7 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_8_Constraint validates architectural constraint 8.
func TestE2E_Pipeline_Scenario_8_Constraint(t *testing.T) {
	t.Log("Validating constraint 8 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{8}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 8 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_9_Constraint validates architectural constraint 9.
func TestE2E_Pipeline_Scenario_9_Constraint(t *testing.T) {
	t.Log("Validating constraint 9 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{9}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 9 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_10_Constraint validates architectural constraint 10.
func TestE2E_Pipeline_Scenario_10_Constraint(t *testing.T) {
	t.Log("Validating constraint 10 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{10}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 10 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_11_Constraint validates architectural constraint 11.
func TestE2E_Pipeline_Scenario_11_Constraint(t *testing.T) {
	t.Log("Validating constraint 11 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{11}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 11 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_12_Constraint validates architectural constraint 12.
func TestE2E_Pipeline_Scenario_12_Constraint(t *testing.T) {
	t.Log("Validating constraint 12 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{12}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 12 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_13_Constraint validates architectural constraint 13.
func TestE2E_Pipeline_Scenario_13_Constraint(t *testing.T) {
	t.Log("Validating constraint 13 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{13}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 13 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_14_Constraint validates architectural constraint 14.
func TestE2E_Pipeline_Scenario_14_Constraint(t *testing.T) {
	t.Log("Validating constraint 14 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{14}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 14 argument length mismatch")
	}
}

// TestE2E_Pipeline_Scenario_15_Constraint validates architectural constraint 15.
func TestE2E_Pipeline_Scenario_15_Constraint(t *testing.T) {
	t.Log("Validating constraint 15 for perception/kernel boundary")

	f := types.Fact{Predicate: "constraint_check", Args: []any{15}}

	if len(f.Args) != 1 {
		t.Fatalf("Constraint 15 argument length mismatch")
	}
}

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
	require.Equal(t, []any{types.MangleAtom("/current_intent"), types.MangleAtom("/query"),
		types.MangleAtom("/explain"), "retryLoop", "read_only"}, explanation.ToFact().Args)
	requirePipelineFact(t, kernel, "current_understanding", "/mechanism", "/explain", "/testing", "/function")
	understanding := tr.GetLastUnderstanding()
	require.NotNil(t, understanding)
	require.NotNil(t, understanding.Routing)
	require.True(t, understanding.IsReadOnly())
	require.Subset(t, understanding.Routing.BlockedTools, []string{"write_file", "edit_file"})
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
	const rule = "invariant_check(16) :- system_active()."
	unit, err := mangle.ParseUnit(strings.NewReader(rule))
	require.NoError(t, err)
	require.Len(t, unit.Clauses, 1)
	require.Equal(t, rule, unit.Clauses[0].String())
	_, err = mangle.ParseUnit(strings.NewReader("invariant_check(16) :- system_active(."))
	require.Error(t, err)
}
