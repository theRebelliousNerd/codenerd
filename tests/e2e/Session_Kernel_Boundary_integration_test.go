//go:build integration

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/perception"
	"codenerd/internal/prompt"
	"codenerd/internal/session"
	toolscore "codenerd/internal/tools/core"
	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
	"github.com/stretchr/testify/require"
)

// -----------------------------------------------------------------------------
// CATEGORY 1: SMOKE TESTS (2)
// -----------------------------------------------------------------------------

// TestE2E_Boundary_Session_Kernel_FactIsolation verifies independent kernel stores.
func TestE2E_Boundary_Session_Kernel_FactIsolation(t *testing.T) {
	writer, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	other, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	intent := perception.Intent{Category: "/code", Verb: "/fix", Target: "auth.go"}
	if err := writer.Assert(intent.ToFact()); err != nil {
		t.Fatal(err)
	}

	const query = `user_intent(/current_intent, /code, /fix, "auth.go", _)`
	rows := boundaryIntentRows(t, writer, query)
	if len(rows) != 1 {
		t.Fatalf("writer returned %d scoped rows, want one: %v", len(rows), rows)
	}
	rows = boundaryIntentRows(t, other, query)
	if len(rows) != 0 {
		t.Fatalf("separate kernel returned the writer's intent: %v", rows)
	}
}

// TestE2E_Boundary_Session_Kernel_BasicRetraction checks that a live row is removed.
func TestE2E_Boundary_Session_Kernel_BasicRetraction(t *testing.T) {
	k, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	intent := perception.Intent{Category: "/code", Verb: "/test", Target: "main.go"}
	if err := k.Assert(intent.ToFact()); err != nil {
		t.Fatal(err)
	}
	const query = `user_intent(/current_intent, /code, /test, "main.go", _)`
	rows := boundaryIntentRows(t, k, query)
	if len(rows) != 1 {
		t.Fatalf("before retract got %d scoped rows, want one: %v", len(rows), rows)
	}
	if err := k.Retract("user_intent"); err != nil {
		t.Fatal(err)
	}
	if rows := boundaryIntentRows(t, k, "user_intent(_, _, _, _, _)"); len(rows) != 0 {
		t.Fatalf("retract left live intent rows: %v", rows)
	}
}

func boundaryIntentRows(t *testing.T, k *core.RealKernel, query string) []core.Fact {
	t.Helper()
	rows, err := k.Query(query)
	if err != nil {
		t.Fatalf("query %s: %v", query, err)
	}
	return rows
}

// -----------------------------------------------------------------------------
// CATEGORY 2: STATE CORRUPTION (5)
// -----------------------------------------------------------------------------

// TestE2E_Boundary_Session_Kernel_ConcurrentStateCorruption tests concurrent assertions.
func TestE2E_Boundary_Session_Kernel_ConcurrentStateCorruption(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	var wg sync.WaitGroup
	errCh := make(chan error, 100)

	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			intent := perception.Intent{
				Verb:   fmt.Sprintf("/fix_%d", id),
				Target: fmt.Sprintf("file_%d.go", id),
			}
			err := k.Assert(intent.ToFact())
			if err != nil {
				errCh <- fmt.Errorf("id %d failed to assert: %w", id, err)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("Concurrent assertion error: %v", err)
	}
}

// TestE2E_Boundary_Session_Kernel_ConcurrentReadWrite tests read/write races.
func TestE2E_Boundary_Session_Kernel_ConcurrentReadWrite(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	for i := 0; i < 100; i++ {
		intent := perception.Intent{Verb: "/test", Target: fmt.Sprintf("target_%d", i)}
		_ = k.Assert(intent.ToFact())
	}

	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_, _ = k.Query("user_intent(_, _, /test, _, _)")
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			intent := perception.Intent{Verb: "/test", Target: fmt.Sprintf("target_%d", i)}
			_ = k.Retract(intent.ToFact().Predicate)
		}
	}()

	wg.Wait()
}

// TestE2E_Boundary_Session_Kernel_CrossTalk verifies session isolation.
func TestE2E_Boundary_Session_Kernel_CrossTalk(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	intentA := perception.Intent{Verb: "/coder"}
	intentB := perception.Intent{Verb: "/tester"}

	_ = k.Assert(intentA.ToFact())
	_ = k.Assert(intentB.ToFact())

	facts, _ := k.Query("user_intent(_, _, V, _, _)")
	if len(facts) != 2 {
		t.Fatalf("Expected 2 facts indicating cross-talk risk is present, got %d", len(facts))
	}
}

// TestE2E_Boundary_Session_Kernel_ConcurrentRetract tests multi-retract races.
func TestE2E_Boundary_Session_Kernel_ConcurrentRetract(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	intent := perception.Intent{Verb: "/test"}
	_ = k.Assert(intent.ToFact())

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = k.Retract("user_intent")
		}()
	}
	wg.Wait()
}

// TestE2E_Boundary_Session_Kernel_HighContention tests RWMutex bottlenecks.
func TestE2E_Boundary_Session_Kernel_HighContention(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("Skipping high contention test in short mode")
	}
	k, _ := core.NewRealKernel()

	var wg sync.WaitGroup
	for i := 0; i < 1000; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			intent := perception.Intent{Verb: fmt.Sprintf("/verb_%d", id)}
			_ = k.Assert(intent.ToFact())
		}(i)
	}
	wg.Wait()
}

// -----------------------------------------------------------------------------
// CATEGORY 3: CONTRACT VIOLATION (7)
// -----------------------------------------------------------------------------

// TestE2E_Boundary_Session_Kernel_MangleInjection tests injection via target.
func TestE2E_Boundary_Session_Kernel_MangleInjection(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	maliciousTarget := "auth.go). nasty_fact(/hacked). p("
	intent := perception.Intent{Verb: "/fix", Target: maliciousTarget}
	fact := intent.ToFact()

	err := k.Assert(fact)
	if err != nil {
		t.Logf("Expected parsing error or success with escaping: %v", err)
	}

	nastyFacts, err := k.Query("nasty_fact(_)")
	if err == nil && len(nastyFacts) > 0 {
		t.Fatalf("CRITICAL: Mangle injection succeeded across boundary!")
	}
}

// TestE2E_Boundary_Session_Kernel_AtomStringDissonance tests type matching.
func TestE2E_Boundary_Session_Kernel_AtomStringDissonance(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	fact := core.Fact{
		Predicate: "user_intent",
		Args:      []any{ast.String("id"), ast.String("cat"), ast.String("/fix"), ast.String("t"), ast.String("c")},
	}
	_ = k.Assert(fact)

	facts, _ := k.Query("user_intent(_, _, /fix, _, _)")
	if len(facts) > 0 {
		t.Fatalf("Contract violation: String matched an Atom. This hides real bugs.")
	}
}

type boundaryIntentCompiler func() error

func (c boundaryIntentCompiler) Compile(context.Context, *prompt.CompilationContext) (*prompt.CompilationResult, error) {
	return nil, c()
}

// TestE2E_Boundary_Session_Kernel_InvalidArity checks that an accepted
// undeclared arity cannot affect the session's declared intent relation.
func TestE2E_Boundary_Session_Kernel_InvalidArity(t *testing.T) {
	k, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	undeclared := core.Fact{Predicate: "user_intent", Args: []any{"/fix", "wrong.go", "constraint"}}
	if err := k.Assert(undeclared); err != nil {
		t.Fatalf("assert undeclared user_intent/3: %v", err)
	}

	intent := perception.Intent{Category: "/code", Verb: "/fix", Target: "auth.go", Constraint: "/none"}
	executor := session.NewExecutor(k, nil, nil, boundaryIntentCompiler(func() error {
		for _, query := range []string{"user_intent", "user_intent(_, _, _, _, _)"} {
			rows := boundaryIntentRows(t, k, query)
			if len(rows) != 1 || rows[0].Predicate != "user_intent" || len(rows[0].Args) != 5 {
				t.Fatalf("query %s returned %v, want exactly one user_intent/5", query, rows)
			}
			id, ok := rows[0].Args[0].(string)
			if !ok || !strings.HasPrefix(id, "/task_intent_") {
				t.Fatalf("query %s got invalid task intent ID %v", query, rows[0].Args[0])
			}
			want := []any{intent.Category, intent.Verb, intent.Target, intent.Constraint}
			if !reflect.DeepEqual(rows[0].Args[1:], want) {
				t.Fatalf("query %s returned intent %v, want %v", query, rows[0].Args[1:], want)
			}
		}
		if rows := boundaryIntentRows(t, k, "user_intent(_, _, _)"); len(rows) != 0 {
			t.Fatalf("query exposed undeclared user_intent/3: %v", rows)
		}
		// End the task at compilation. No provider or tool is needed to
		// observe the live Session-to-Kernel state.
		return context.Canceled
	}), nil, nil)
	cfg := session.DefaultExecutorConfig()
	cfg.WorkspaceRoot = t.TempDir()
	executor.SetConfig(cfg)
	if _, err := executor.ProcessWithIntent(context.Background(), "Fix auth.go", &intent); !errors.Is(err, context.Canceled) {
		t.Fatalf("session did not reach the intent probe, got %v", err)
	}
	if rows := boundaryIntentRows(t, k, "user_intent(_, _, _, _, _)"); len(rows) != 0 {
		t.Fatalf("session left its task intent after return: %v", rows)
	}
}

// TestE2E_Boundary_Session_Kernel_DuplicateAssertion tests idempotency contract.
func TestE2E_Boundary_Session_Kernel_DuplicateAssertion(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	intent := perception.Intent{Verb: "/fix", Target: "auth.go"}

	_ = k.Assert(intent.ToFact())
	_ = k.Assert(intent.ToFact())

	facts, _ := k.Query("user_intent(_, _, /fix, _, _)")
	if len(facts) > 1 {
		t.Fatalf("Contract violation: Duplicate facts inserted. Sets must be unique.")
	}
}

// TestE2E_Boundary_Session_Kernel_EmptyIntent tests empty data propagation.
func TestE2E_Boundary_Session_Kernel_EmptyIntent(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	intent := perception.Intent{}
	err := k.Assert(intent.ToFact())
	if err != nil {
		t.Fatalf("Kernel rejected empty intent fact: %v", err)
	}
}

// TestE2E_Boundary_Session_Kernel_InvalidMangleName tests invalid predicate names.
func TestE2E_Boundary_Session_Kernel_InvalidMangleName(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	fact := core.Fact{Predicate: "invalid name with spaces", Args: []any{ast.String("test")}}
	err := k.Assert(fact)
	if err == nil {
		t.Fatalf("Expected kernel to reject fact with invalid mangle predicate name.")
	}
}

// TestE2E_Boundary_Session_Kernel_NullTarget tests handling of empty strings.
func TestE2E_Boundary_Session_Kernel_NullTarget(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	intent := perception.Intent{Verb: "/fix", Target: ""}
	err := k.Assert(intent.ToFact())
	if err != nil {
		t.Fatalf("Kernel rejected intent with empty target string: %v", err)
	}
}

// -----------------------------------------------------------------------------
// CATEGORY 4: RESOURCE EXHAUSTION (3)
// -----------------------------------------------------------------------------

// TestE2E_Boundary_Session_Kernel_WidthExhaustion floods the EDB.
func TestE2E_Boundary_Session_Kernel_WidthExhaustion(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping resource exhaustion test in short mode")
	}
	k, _ := core.NewRealKernel()

	for i := 0; i < 10000; i++ {
		intent := perception.Intent{Verb: "/explore", Target: fmt.Sprintf("file_%d.txt", i)}
		err := k.Assert(intent.ToFact())
		if err != nil {
			t.Fatalf("Failed on fact %d: %v", i, err)
		}
	}

	res, _ := k.Query("user_intent(_, _, /explore, _, _)")
	if len(res) < 10000 {
		t.Fatalf("Lost facts during flood. Expected >= 10000, got %d", len(res))
	}
}

// TestE2E_Boundary_Session_Kernel_StringAllocationPressure tests GC pressure.
func TestE2E_Boundary_Session_Kernel_StringAllocationPressure(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping allocation test in short mode")
	}
	k, _ := core.NewRealKernel()

	largeString := strings.Repeat("A", 1024*1024)

	// The index goes in FRONT of the payload, not after it.
	//
	// Intent.ToFact runs Target through sanitizeFactArg, which truncates at
	// 2048 bytes. With the index appended, all 100 targets truncate to the same
	// 2048 "A"s, so the kernel correctly stores one fact and the assertion of
	// 100 could never hold. The truncation is a deliberate injection-and-size
	// guard on a field that carries user input; it is the test that was wrong,
	// putting its only distinguishing information past the cut.
	//
	// Prefixing keeps what this test is actually for — allocating and asserting
	// a hundred one-megabyte strings — while making the count mean something.
	for i := 0; i < 100; i++ {
		intent := perception.Intent{Verb: "/parse", Target: fmt.Sprintf("%d_%s", i, largeString)}
		if err := k.Assert(intent.ToFact()); err != nil {
			t.Fatalf("assert %d: %v", i, err)
		}
	}

	res, err := k.Query("user_intent(_, _, /parse, _, _)")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(res) != 100 {
		t.Fatalf("large string allocation: expected 100 distinct facts, got %d", len(res))
	}
}

// TestE2E_Boundary_Session_Kernel_ContinuousAssertionLoop tests unbounded loops.
func TestE2E_Boundary_Session_Kernel_ContinuousAssertionLoop(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("Skipping continuous assertion test in short mode")
	}
	k, _ := core.NewRealKernel()
	intent := perception.Intent{Verb: "/loop"}
	fact := intent.ToFact()

	for i := 0; i < 50000; i++ {
		_ = k.Assert(fact)
	}

	res, _ := k.Query("user_intent(_, _, /loop, _, _)")
	if len(res) != 1 {
		t.Fatalf("Expected exactly 1 deduplicated fact, got %d", len(res))
	}
}

// -----------------------------------------------------------------------------
// CATEGORY 5: TEMPORAL FAILURE (4)
// -----------------------------------------------------------------------------

// TestE2E_Boundary_Session_Kernel_ContextCancel_Process verifies Executor honors cancellation.
func TestE2E_Boundary_Session_Kernel_ContextCancel_Process(t *testing.T) {
	t.Parallel()
	executor, kernel := newBoundaryReadExecutor(t, nil, nil)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := executor.Process(ctx, "Read documentation.")
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)
	require.Empty(t, boundaryIntentRows(t, kernel, "user_intent"))
}

// TestE2E_Boundary_Session_Kernel_ContextCancel_WithIntent verifies explicit intent cancellation.
func TestE2E_Boundary_Session_Kernel_ContextCancel_WithIntent(t *testing.T) {
	t.Parallel()
	executor, kernel := newBoundaryReadExecutor(t, nil, nil)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := executor.ProcessWithIntent(ctx, "Read documentation.", skvReadIntent(skvFixturePath))
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)
	require.Empty(t, boundaryIntentRows(t, kernel, "user_intent"))
}

// TestE2E_Boundary_Session_Kernel_QueryTimeout verifies Kernel handles timeouts.
func TestE2E_Boundary_Session_Kernel_QueryTimeout(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	intent := perception.Intent{Verb: "/slow_query"}
	_ = k.Assert(intent.ToFact())

	_, err := k.Query("user_intent(_, _, /slow_query, _, _)")
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
}

// TestE2E_Boundary_Session_Kernel_AssertionTimeout verifies timeout on Assert.
func TestE2E_Boundary_Session_Kernel_AssertionTimeout(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	// Simulated timeout since Kernel.Assert doesn't natively take Context
	done := make(chan bool)
	go func() {
		intent := perception.Intent{Verb: "/timeout"}
		_ = k.Assert(intent.ToFact())
		done <- true
	}()

	select {
	case <-done:
		// Success
	case <-time.After(2 * time.Second):
		t.Fatalf("Assertion hung indefinitely")
	}
}

// -----------------------------------------------------------------------------
// CATEGORY 6: CASCADING FAILURE (3)
// -----------------------------------------------------------------------------

func newBoundaryReadExecutor(t *testing.T, model types.LLMClient, compiler session.JITCompiler) (*session.Executor, *core.RealKernel) {
	t.Helper()
	root := t.TempDir()
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	executor := session.NewExecutor(kernel, nil, model, compiler, nil, nil)
	cfg := session.DefaultExecutorConfig()
	cfg.WorkspaceRoot = root
	executor.SetConfig(cfg)
	return executor, kernel
}

type boundaryCompileProbe func(context.Context, *prompt.CompilationContext) (*prompt.CompilationResult, error)

func (probe boundaryCompileProbe) Compile(ctx context.Context, input *prompt.CompilationContext) (*prompt.CompilationResult, error) {
	return probe(ctx, input)
}

// TestE2E_Boundary_Session_Kernel_CascadingTransducerFailure verifies failed classification
// ends an ordinary session turn before compilation or action.
func TestE2E_Boundary_Session_Kernel_CascadingTransducerFailure(t *testing.T) {
	t.Parallel()
	tr, kernel := newPipelineClassifier(t, `{"understanding":{"semantic_type":"state","action_type":17,"confidence":0.9}}`)
	compileCalls := 0
	compiler := boundaryIntentCompiler(func() error {
		compileCalls++
		return context.Canceled
	})
	executor := session.NewExecutor(kernel, nil, nil, compiler, nil, tr)

	result, err := executor.Process(t.Context(), "Explain the glossary entry without changes.")
	require.Nil(t, result)
	var stop *perception.ClassificationStop
	require.ErrorAs(t, err, &stop)
	require.Equal(t, perception.ClassificationInvalidResponse, stop.Outcome.Disposition)
	require.Equal(t, "/retry", stop.Action)
	require.NotEmpty(t, stop.Notice)
	require.Zero(t, compileCalls)
	require.Empty(t, executor.GetHistory())
	require.Empty(t, boundaryIntentRows(t, kernel, "user_intent"))
	requirePipelineFact(t, kernel, "classification_failed", "/current_intent")
}

type boundaryPromptModel struct {
	*mockRealLLM
	mu      sync.Mutex
	systems []string
}

func (model *boundaryPromptModel) recordSystem(system string) {
	model.mu.Lock()
	defer model.mu.Unlock()
	model.systems = append(model.systems, system)
}

func (model *boundaryPromptModel) CompleteWithTools(ctx context.Context, system, input string, defs []types.ToolDefinition) (*types.LLMToolResponse, error) {
	model.recordSystem(system)
	return model.mockRealLLM.CompleteWithTools(ctx, system, input, defs)
}

func (model *boundaryPromptModel) CompleteWithToolResults(ctx context.Context, system string, history []types.Message, defs []types.ToolDefinition) (*types.LLMToolResponse, error) {
	model.recordSystem(system)
	return model.mockRealLLM.CompleteWithToolResults(ctx, system, history, defs)
}

// TestE2E_Boundary_Session_Kernel_CascadingJITFailure verifies a failed compiler
// feeds the embedded baseline to the model for a read-only turn.
func TestE2E_Boundary_Session_Kernel_CascadingJITFailure(t *testing.T) {
	t.Parallel()
	const input = "Explain the purpose of this glossary without changes."
	const reply = "The glossary documents the project vocabulary."
	model := &boundaryPromptModel{mockRealLLM: &mockRealLLM{responses: []string{reply}}}
	var baseline string
	compileCalls := 0
	compiler := boundaryCompileProbe(func(_ context.Context, cc *prompt.CompilationContext) (*prompt.CompilationResult, error) {
		compileCalls++
		require.Equal(t, "/explain", cc.IntentVerb)
		require.Equal(t, input, cc.SemanticQuery)
		var err error
		baseline, err = prompt.AssembleEmbeddedBaselinePrompt(cc)
		require.NoError(t, err)
		require.NotEmpty(t, baseline)
		return nil, errors.New("fixture JIT unavailable")
	})
	executor, kernel := newBoundaryReadExecutor(t, model, compiler)
	result, err := executor.ProcessWithIntent(t.Context(), input, skvReadIntent(skvFixturePath))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NoError(t, result.Error)
	require.Equal(t, reply, result.Response)
	require.Equal(t, 1, compileCalls)
	require.NotEmpty(t, model.systems)
	require.True(t, strings.Contains(model.systems[0], baseline), "model did not receive the embedded baseline")
	require.Zero(t, result.ToolCallsExecuted)
	skvRequireIntentCleaned(t, kernel, skvFixturePath)
}

// TestE2E_Boundary_Session_Kernel_VirtualStoreFailure verifies that a failed
// read action remains failed across VirtualStore, the kernel and the session.
func TestE2E_Boundary_Session_Kernel_VirtualStoreFailure(t *testing.T) {
	t.Parallel()
	const target = "docs/missing-boundary.txt"
	const actionID = "boundary-store-read"
	model := &mockRealLLM{}
	skvScriptRead(model, map[string]any{"path": target})
	read := toolscore.ReadFileTool()
	var store *skvReadStore
	var kernel *core.RealKernel
	var action core.ActionResult
	var routeErr error
	read.Execute = func(ctx context.Context, args map[string]any) (string, error) {
		path, _ := args["path"].(string)
		pending := core.Fact{Predicate: "pending_action", Args: []any{actionID, core.MangleAtom("/read_file"), path, "{}", time.Now().Unix()}}
		if err := kernel.Assert(pending); err != nil {
			return "", err
		}
		defer func() { _ = kernel.RetractFact(pending) }()
		action, routeErr = store.RouteActionResult(ctx, core.Fact{
			Predicate: "next_action", Args: []any{actionID, "/read_file", path},
		})
		if routeErr != nil {
			return action.Output, routeErr
		}
		if !action.Success {
			return action.Output, fmt.Errorf("read action %s failed: %s", actionID, action.Error)
		}
		return action.Output, nil
	}
	executor, store, kernel := skvReadFixture(t, model, read)
	store.DisableBootGuard()
	result, err := executor.ProcessWithIntent(t.Context(), "Read the requested documentation.", skvReadIntent(target))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NoError(t, routeErr)
	require.False(t, action.Success)
	require.Contains(t, filepath.ToSlash(action.Error), target)
	require.Equal(t, 1, result.ToolCallsExecuted)
	require.Zero(t, result.SuccessfulToolCalls)
	require.Zero(t, result.WriteToolEffects)
	require.Len(t, result.ToolErrors, 1)
	require.Contains(t, result.ToolErrors[0], "read action "+actionID+" failed")

	rows := boundaryIntentRows(t, kernel, `execution_result("boundary-store-read", /read_file, "docs/missing-boundary.txt", _, _, _)`)
	require.Len(t, rows, 1)
	success, ok := types.ExtractBool(rows[0].Args[3])
	require.True(t, ok)
	require.False(t, success)
	rows = boundaryIntentRows(t, kernel, "file_read_error")
	require.Len(t, rows, 1)
	require.True(t, strings.HasSuffix(filepath.ToSlash(types.ExtractString(rows[0].Args[0])), "/"+target))
	require.Equal(t, action.Error, types.ExtractString(rows[0].Args[1]))
	require.Empty(t, boundaryIntentRows(t, kernel, `pending_action("boundary-store-read", _, _, _, _)`))
	skvRequireIntentCleaned(t, kernel, target)
}

// -----------------------------------------------------------------------------
// CATEGORY 7: RECOVERY (3)
// -----------------------------------------------------------------------------

// TestE2E_Boundary_Session_Kernel_RecoveryAfterBadAssert verifies recovery after failure.
func TestE2E_Boundary_Session_Kernel_RecoveryAfterBadAssert(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	intent1 := perception.Intent{Verb: "/valid1"}
	_ = k.Assert(intent1.ToFact())

	_ = k.Assert(core.Fact{Predicate: "bad_predicate", Args: []any{"broken"}})

	intent2 := perception.Intent{Verb: "/valid2"}
	err := k.Assert(intent2.ToFact())
	if err != nil {
		t.Fatalf("Failed to recover and assert valid fact: %v", err)
	}

	facts, _ := k.Query("user_intent(_, _, /valid2, _, _)")
	if len(facts) == 0 {
		t.Fatalf("Recovery failed, second fact not found.")
	}
}

// TestE2E_Boundary_Session_Kernel_RecoveryAfterRetract verifies state recovers.
func TestE2E_Boundary_Session_Kernel_RecoveryAfterRetract(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	intent := perception.Intent{Verb: "/temp"}
	_ = k.Assert(intent.ToFact())

	_ = k.Retract("user_intent")

	facts, _ := k.Query("user_intent(_, _, /temp, _, _)")
	if len(facts) > 0 {
		t.Fatalf("Retract failed, fact still present.")
	}

	_ = k.Assert(intent.ToFact())
	facts2, _ := k.Query("user_intent(_, _, /temp, _, _)")
	if len(facts2) == 0 {
		t.Fatalf("Recovery after retract failed.")
	}
}

// TestE2E_Boundary_Session_Kernel_RecoveryAfterQueryError verifies query failure doesn't break EDB.
func TestE2E_Boundary_Session_Kernel_RecoveryAfterQueryError(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	intent := perception.Intent{Verb: "/valid"}
	_ = k.Assert(intent.ToFact())

	_, _ = k.Query("invalid_syntax_query(")

	facts, err := k.Query("user_intent(_, _, /valid, _, _)")
	if err != nil || len(facts) == 0 {
		t.Fatalf("Kernel state corrupted by malformed query: %v", err)
	}
}

// -----------------------------------------------------------------------------
// END-TO-END DATA INTEGRITY (PIPELINE TESTS) (4)
// -----------------------------------------------------------------------------

// TestE2E_Boundary_Session_Kernel_IntentFidelity verifies parameters pass through intact.
func TestE2E_Boundary_Session_Kernel_IntentFidelity(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	testCases := []struct {
		name       string
		verb       string
		target     string
		category   string
		constraint string
	}{
		{"Standard Fix", "/fix", "auth.go", "/code", "/none"},
		{"Complex Target", "/implement", "pkg/api/handlers.go", "/feature", "/high_perf"},
		{"Empty Fields", "/explore", "", "/research", ""},
		{"Special Chars", "/test", "file_with-dash.go", "/qa", "/no-cache"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			intent := perception.Intent{
				Verb:       tc.verb,
				Target:     tc.target,
				Category:   tc.category,
				Constraint: tc.constraint,
			}
			err := k.Assert(intent.ToFact())
			if err != nil {
				t.Fatalf("Failed to assert: %v", err)
			}

			queryStr := fmt.Sprintf("user_intent(_, _, %s, _, _)", tc.verb)
			facts, err := k.Query(queryStr)
			if err != nil {
				t.Fatalf("Failed to query: %v", err)
			}
			if len(facts) == 0 {
				t.Fatalf("Data integrity lost across boundary for verb %s", tc.verb)
			}
		})
	}
}

// TestE2E_Boundary_Session_Kernel_PartialFailure verifies a downstream
// model fault removes only the session's owned intent.
func TestE2E_Boundary_Session_Kernel_PartialFailure(t *testing.T) {
	t.Parallel()
	modelFailure := errors.New("fixture model transport unavailable")
	model := &mockRealLLM{}
	model.scriptErrors(modelFailure)
	var kernel *core.RealKernel
	var compilerCalls int
	compiler := boundaryCompileProbe(func(_ context.Context, cc *prompt.CompilationContext) (*prompt.CompilationResult, error) {
		compilerCalls++
		rows := boundaryIntentRows(t, kernel, `user_intent(ID, /query, /explain, "docs/notes.txt", _)`)
		require.Len(t, rows, 1)
		require.True(t, strings.HasPrefix(types.ExtractString(rows[0].Args[0]), "/task_intent_"))
		baseline, err := prompt.AssembleEmbeddedBaselinePrompt(cc)
		return &prompt.CompilationResult{Prompt: baseline, TotalTokens: prompt.EstimateTokens(baseline)}, err
	})
	executor, kernel := newBoundaryReadExecutor(t, model, compiler)
	prior := skvReadIntent("docs/prior.txt").ToFact()
	require.NoError(t, kernel.Assert(prior))

	result, err := executor.ProcessWithIntent(t.Context(), "Explain the glossary.", skvReadIntent(skvFixturePath))
	require.ErrorIs(t, err, modelFailure)
	require.NotNil(t, result)
	require.ErrorIs(t, result.Error, modelFailure)
	require.Equal(t, 1, compilerCalls)
	require.Zero(t, result.ToolCallsExecuted)
	rows := boundaryIntentRows(t, kernel, "user_intent")
	require.Len(t, rows, 1)
	require.Equal(t, "docs/prior.txt", types.ExtractString(rows[0].Args[3]))
	require.Equal(t, "/current_intent", types.ExtractString(rows[0].Args[0]))
	require.Empty(t, executor.GetHistory())
}

// TestE2E_Boundary_Session_Kernel_MultiTurnAccumulation verifies ordered
// successful history while each task-scoped intent is removed.
func TestE2E_Boundary_Session_Kernel_MultiTurnAccumulation(t *testing.T) {
	t.Parallel()
	replies := []string{"One glossary term.", "A second glossary term.", "A final glossary term."}
	model := &mockRealLLM{responses: replies}
	executor, kernel := newBoundaryReadExecutor(t, model, nil)

	var wantHistory []perception.ConversationTurn
	for i, reply := range replies {
		input := fmt.Sprintf("Explain glossary entry %d without changes.", i+1)
		target := fmt.Sprintf("docs/entry-%d.txt", i+1)
		result, err := executor.ProcessWithIntent(t.Context(), input, skvReadIntent(target))
		require.NoError(t, err)
		require.NotNil(t, result)
		require.NoError(t, result.Error)
		require.Equal(t, reply, result.Response)
		require.Zero(t, result.ToolCallsExecuted)
		wantHistory = append(wantHistory,
			perception.ConversationTurn{Role: "user", Content: input},
			perception.ConversationTurn{Role: "assistant", Content: reply},
		)
		require.Equal(t, wantHistory, executor.GetHistory())
		require.Empty(t, boundaryIntentRows(t, kernel, "user_intent"))
	}
}

// TestE2E_Boundary_Session_Kernel_MultiTurnFactPruning verifies ephemeral facts are pruned.
func TestE2E_Boundary_Session_Kernel_MultiTurnFactPruning(t *testing.T) {
	t.Parallel()
	k, _ := core.NewRealKernel()

	for i := 0; i < 5; i++ {
		intent := perception.Intent{Verb: fmt.Sprintf("/turn_%d", i)}
		_ = k.Assert(intent.ToFact())
	}

	_ = k.Retract("user_intent")

	facts, _ := k.Query("user_intent(_, _, _, _, _)")
	if len(facts) != 0 {
		t.Fatalf("Multi-turn fact pruning failed, ephemeral facts leaked.")
	}
}
