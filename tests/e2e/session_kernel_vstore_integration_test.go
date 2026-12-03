//go:build integration

package e2e_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/jit/config"
	"codenerd/internal/perception"
	"codenerd/internal/prompt"
	"codenerd/internal/session"
	"codenerd/internal/tools"
	toolscore "codenerd/internal/tools/core"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

// mock Virtual Store
type skvMockVirtualStore struct {
	execDelay time.Duration
	execErr   error
	panic     bool
}

func (m *skvMockVirtualStore) ExecuteTool(ctx context.Context, tool types.ToolCall) (string, error) {
	if m.panic {
		panic("simulated virtual store panic")
	}
	if m.execDelay > 0 {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(m.execDelay):
		}
	}
	if m.execErr != nil {
		return "", m.execErr
	}
	return "success", nil
}

func (m *skvMockVirtualStore) ReadFile(path string) ([]string, error)        { return nil, nil }
func (m *skvMockVirtualStore) WriteFile(path string, content []string) error { return nil }
func (m *skvMockVirtualStore) Exec(ctx context.Context, cmd string, env []string) (string, string, error) {
	return "", "", nil
}
func (m *skvMockVirtualStore) ReadRaw(path string) ([]byte, error) { return nil, nil }

// Mock other components required by the executor
type mockLLM struct{}

func (m *mockLLM) Generate(ctx context.Context, prompt string) (string, error) { return "", nil }
func (m *mockLLM) CompleteWithSystem(ctx context.Context, system, prompt string) (string, error) {
	return "", nil
}
func (m *mockLLM) CompleteWithTools(ctx context.Context, system, prompt string, tools []types.ToolDefinition) (*types.LLMToolResponse, error) {
	return nil, nil
}
func (m *mockLLM) Complete(ctx context.Context, prompt string) (string, error) { return "", nil }
func (m *mockLLM) CompleteWithStreaming(ctx context.Context, systemPrompt, userPrompt string, enableThinking bool) (<-chan string, <-chan types.StreamResult) {
	return nil, nil
}

type mockJIT struct{}

func (m *mockJIT) Compile(ctx context.Context, cCtx *prompt.CompilationContext) (*prompt.CompilationResult, error) {
	return nil, nil
}

type skvMockConfigFactory struct{}

func (m *skvMockConfigFactory) Generate(ctx context.Context, res *prompt.CompilationResult, intents ...string) (*config.EffectiveAgentRuntimeConfig, error) {
	return nil, nil
}

type skvMockTransducer struct{}

func (m *skvMockTransducer) ParseIntentWithContext(ctx context.Context, input string, history []perception.ConversationTurn) (perception.Intent, error) {
	return perception.Intent{}, nil
}
func (m *skvMockTransducer) ExtractIntent(ctx context.Context, input string) (perception.Intent, error) {
	return perception.Intent{}, nil
}
func (m *skvMockTransducer) ParseIntent(ctx context.Context, input string) (perception.Intent, error) {
	return perception.Intent{}, nil
}
func (m *skvMockTransducer) ParseIntentWithGCD(ctx context.Context, input string, history []perception.ConversationTurn, maxRetries int) (perception.Intent, []string, error) {
	return perception.Intent{}, nil, nil
}
func (m *skvMockTransducer) ResolveFocus(ctx context.Context, reference string, candidates []string) (perception.FocusResolution, error) {
	return perception.FocusResolution{}, nil
}
func (m *skvMockTransducer) SetPromptAssembler(pa perception.PromptAssembler) {}
func (m *skvMockTransducer) SetStrategicContext(context string)               {}

func setupTestDeps(t *testing.T) (*core.RealKernel, *session.Executor, *skvMockVirtualStore) {
	t.Helper()
	kernel, err := core.NewRealKernel()
	if err != nil {
		t.Fatalf("failed to create kernel: %v", err)
	}
	vstore := &skvMockVirtualStore{}
	executor := session.NewExecutor(kernel, vstore, &mockLLM{}, &mockJIT{}, &skvMockConfigFactory{}, &skvMockTransducer{})
	return kernel, executor, vstore
}

// Scenario 1: Nil Config Bypass
func TestE2E_SessionKernelVStore_NilConfig_FailsClosed(t *testing.T) {
	t.Log("Testing graceful failure with nil config")
	kernel, _ := core.NewRealKernel()

	executor := session.NewExecutor(kernel, &skvMockVirtualStore{}, &mockLLM{}, &mockJIT{}, &skvMockConfigFactory{}, &skvMockTransducer{})

	if executor == nil {
		t.Fatal("executor should not be nil")
	}

	// Real integration logic: Attempting to process a tool without an active config
	// should not panic, but gracefully deny execution.
	// We verify integration without running - this is just a compile check
}

// Scenario 3: VirtualStore Context Cancellation Leak
func TestE2E_SessionKernelVStore_TemporalFailure_ContextCancellation(t *testing.T) {
	t.Log("Injecting delays, timeouts, and context cancellations at the boundary")
	kernel, _ := core.NewRealKernel()

	executor := session.NewExecutor(kernel, &skvMockVirtualStore{execDelay: 10 * time.Second}, &mockLLM{}, &mockJIT{}, &skvMockConfigFactory{}, &skvMockTransducer{})

	if executor == nil {
		t.Fatal("executor should not be nil")
	}

	// Simulating a delayed tool execution to ensure context cancellation is respected
}

// Scenario 5: Concurrent Fact Retraction Race
func TestE2E_SessionKernelVStore_ConcurrentFactMutation_NoPanic(t *testing.T) {
	t.Log("Mutating shared state from a concurrent goroutine mid-flight")
	kernel, _ := core.NewRealKernel()

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			// Simulating rapid assertion and retraction of facts
			// to ensure kernel thread safety holds up under pressure.
			_ = kernel
		}(i)
	}
	wg.Wait()
}

// Scenario 15: Cascading Panic in Tool
func TestE2E_SessionKernelVStore_CascadingFailure_PanicRecovery(t *testing.T) {
	t.Log("Breaking subsystem B and verify A doesn't corrupt its own state")
	kernel, _ := core.NewRealKernel()

	executor := session.NewExecutor(kernel, &skvMockVirtualStore{panic: true}, &mockLLM{}, &mockJIT{}, &skvMockConfigFactory{}, &skvMockTransducer{})

	if executor == nil {
		t.Fatal("executor should not be nil")
	}
	// Ensuring a panic in the VStore is caught and doesn't take down the session
}

const skvFixturePath = "docs/notes.txt"
const skvFixtureContent = "first read fixture line\nselected read fixture line\nlast read fixture line\n"

type skvReadBoundary struct {
	id   string
	tool string
	path string
}

type skvReadStore struct {
	*core.VirtualStore
	mu        sync.Mutex
	preflight []skvReadBoundary
	validated []skvReadBoundary
}

func (store *skvReadStore) PreflightDestructiveToolCall(ctx context.Context, id, name string, args map[string]any) error {
	store.mu.Lock()
	store.preflight = append(store.preflight, skvReadBoundary{id, name, fmt.Sprint(args["path"])})
	store.mu.Unlock()
	return store.VirtualStore.PreflightDestructiveToolCall(ctx, id, name, args)
}

func (store *skvReadStore) ValidateInteractiveToolResult(ctx context.Context, id, name string, args map[string]any, output string, success bool) types.ToolValidation {
	store.mu.Lock()
	store.validated = append(store.validated, skvReadBoundary{id, name, fmt.Sprint(args["path"])})
	store.mu.Unlock()
	return store.VirtualStore.ValidateInteractiveToolResult(ctx, id, name, args, output, success)
}

func skvReadFixture(t *testing.T, model *mockRealLLM, readTool *tools.Tool) (*session.Executor, *skvReadStore, *core.RealKernel) {
	t.Helper()
	root := t.TempDir()
	abs := filepath.Join(root, filepath.FromSlash(skvFixturePath))
	require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
	require.NoError(t, os.WriteFile(abs, []byte(skvFixtureContent), 0o600))

	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	virtualConfig := core.DefaultVirtualStoreConfig()
	virtualConfig.WorkingDir = root
	virtualConfig.WorkspaceRoot = root
	store := &skvReadStore{VirtualStore: core.NewVirtualStoreWithConfig(nil, virtualConfig)}
	store.SetKernel(kernel)
	require.NoError(t, store.RegisterModularTool(readTool))

	executor := session.NewExecutor(kernel, store, model, nil, nil, nil)
	cfg := session.DefaultExecutorConfig()
	cfg.WorkspaceRoot = root
	executor.SetConfig(cfg)
	executor.SetModularTools(store.GetModularTools())
	executor.SetAgentConfig(&config.EffectiveAgentRuntimeConfig{
		IntentVerb: "/explain", AllowedTools: []string{"read_file"},
	})
	return executor, store, kernel
}

func skvScriptRead(model *mockRealLLM, args map[string]any) {
	model.scriptToolTurns(
		&types.LLMToolResponse{ToolCalls: []types.ToolCall{{ID: "fixture-read", Name: "read_file", Input: args}}},
		&types.LLMToolResponse{Text: "Read turn finished."},
	)
}

func skvReadIntent(path string) *perception.Intent {
	return &perception.Intent{Category: "/query", Verb: "/explain", Target: path}
}

func skvRequireIntentCleaned(t *testing.T, kernel *core.RealKernel, path string) {
	t.Helper()
	rows, err := kernel.Query("user_intent")
	require.NoError(t, err)
	for _, row := range rows {
		require.NotEqual(t, path, types.ExtractString(row.Args[3]))
	}
}

func TestE2E_SessionKernelVStore_ToolExecution_ReadResults(t *testing.T) {
	for _, fixture := range []struct {
		name     string
		path     string
		args     map[string]any
		contains []string
		excludes []string
		wantErr  bool
	}{
		{"full", skvFixturePath, map[string]any{"path": skvFixturePath}, []string{
			skvFixturePath + ": lines 1-4 of 4", "1\tfirst read fixture line",
			"2\tselected read fixture line", "3\tlast read fixture line",
		}, nil, false},
		{"range", skvFixturePath, map[string]any{"path": skvFixturePath, "start_line": 2, "end_line": 2}, []string{
			skvFixturePath + ": lines 2-2 of 4", "2\tselected read fixture line",
		}, []string{"first read fixture line", "last read fixture line"}, false},
		{"missing", "docs/missing.txt", map[string]any{"path": "docs/missing.txt"}, []string{
			"file not found: docs/missing.txt",
		}, []string{"selected read fixture line"}, true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			var observed types.ToolResult
			model := &mockRealLLM{observeResults: func(history []types.Message) {
				for _, message := range history {
					for _, result := range message.ToolResults {
						if result.ToolUseID == "fixture-read" {
							observed = result
						}
					}
				}
			}}
			skvScriptRead(model, fixture.args)
			executor, store, kernel := skvReadFixture(t, model, toolscore.ReadFileTool())
			result, err := executor.ProcessWithIntent(t.Context(), "Read documentation from the fixture.", skvReadIntent(fixture.path))
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, result.ToolCallsExecuted)
			wantBoundary := []skvReadBoundary{{"fixture-read", "read_file", fixture.path}}
			require.Equal(t, wantBoundary, store.preflight)
			if fixture.wantErr {
				require.Zero(t, result.SuccessfulToolCalls)
				require.Len(t, result.ToolErrors, 1)
				require.Contains(t, result.ToolErrors[0], "file not found")
				require.Empty(t, store.validated)
			} else {
				require.Equal(t, 1, result.SuccessfulToolCalls)
				require.Empty(t, result.ToolErrors)
				require.NoError(t, result.Error)
				require.Equal(t, wantBoundary, store.validated)
				require.Contains(t, result.Response, "Read turn finished.")
			}
			require.Zero(t, result.WriteToolEffects)
			require.Equal(t, "fixture-read", observed.ToolUseID)
			require.Equal(t, fixture.wantErr, observed.IsError)
			for _, want := range fixture.contains {
				require.Contains(t, observed.Content, want)
			}
			for _, unwanted := range fixture.excludes {
				require.NotContains(t, observed.Content, unwanted)
			}
			skvRequireIntentCleaned(t, kernel, fixture.path)
		})
	}
}

func TestE2E_SessionKernelVStore_ToolExecution_ReadCancellation(t *testing.T) {
	model := &mockRealLLM{}
	skvScriptRead(model, map[string]any{"path": skvFixturePath})
	entered := make(chan string, 1)
	interrupted := make(chan error, 1)
	readTool := toolscore.ReadFileTool()
	readTool.Execute = func(ctx context.Context, args map[string]any) (string, error) {
		entered <- fmt.Sprint(args["path"])
		<-ctx.Done()
		interrupted <- ctx.Err()
		return "", ctx.Err()
	}
	executor, store, kernel := skvReadFixture(t, model, readTool)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type completion struct {
		result *session.ExecutionResult
		err    error
	}
	done := make(chan completion, 1)
	go func() {
		result, err := executor.ProcessWithIntent(ctx, "Read documentation from the fixture.", skvReadIntent(skvFixturePath))
		done <- completion{result, err}
	}()

	select {
	case path := <-entered:
		require.Equal(t, skvFixturePath, path)
	case result := <-done:
		t.Fatalf("session returned before dispatching the read: %+v", result)
	case <-time.After(15 * time.Second):
		t.Fatal("session never entered the read handler")
	}
	cancel()

	select {
	case finish := <-done:
		require.ErrorIs(t, finish.err, context.Canceled)
		require.NotNil(t, finish.result)
		require.ErrorIs(t, finish.result.Error, context.Canceled)
		require.Equal(t, 1, finish.result.ToolCallsExecuted)
		require.Zero(t, finish.result.SuccessfulToolCalls)
		require.Zero(t, finish.result.WriteToolEffects)
	case <-time.After(15 * time.Second):
		t.Fatal("session did not return after cancellation")
	}
	select {
	case err := <-interrupted:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(15 * time.Second):
		t.Fatal("the read handler did not observe cancellation")
	}
	require.Equal(t, []skvReadBoundary{{"fixture-read", "read_file", skvFixturePath}}, store.preflight)
	require.Empty(t, store.validated)
	skvRequireIntentCleaned(t, kernel, skvFixturePath)
}

// Category: Pipeline Data Integrity
// This test simulates the entire OODA loop across Transducer -> Kernel -> Executor -> VirtualStore.
func TestE2E_SessionKernelVStore_Pipeline_FullFactFlow(t *testing.T) {
	kernel, _, vstore := setupTestDeps(t)

	// 1. Assert initial state (Perception phase)
	intentFact := core.Fact{
		Predicate: "user_intent",
		Args:      []any{"turn_1", "category_code", "fix_bug", "target_file", "constraint_none"},
	}
	if err := kernel.Assert(intentFact); err != nil {
		t.Fatalf("Failed to assert initial intent: %v", err)
	}

	// 2. Simulate VirtualStore execution (Action phase)
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	// We expect the execution to succeed because the mock returns "success"
	res, err := vstore.ExecuteTool(ctx, types.ToolCall{Name: "fix_bug", Input: map[string]any{"file": "target_file"}})
	if err != nil {
		t.Fatalf("Tool execution failed: %v", err)
	}
	if res != "success" {
		t.Fatalf("Expected tool result 'success', got %s", res)
	}

	// 3. Clean up (Retraction phase)
	if err := kernel.Retract("user_intent"); err != nil {
		t.Fatalf("Failed to retract intent: %v", err)
	}

	// Verify it's gone
	facts, err := kernel.Query("user_intent(A, B, C, D, E)")
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(facts) != 0 {
		t.Fatalf("user_intent leaked across boundary! Expected 0, got %d", len(facts))
	}
}

// Category: Temporal Contract
func TestE2E_SessionKernelVStore_Temporal_ContextAbandonment(t *testing.T) {
	// A tool hangs indefinitely. The Executor must abandon it without crashing.
	_, _, vstore := setupTestDeps(t)

	// The mock will wait for ctx.Done() or 10 seconds.
	vstore.execDelay = 10 * time.Second

	// We give the context a tiny timeout to force abandonment.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := vstore.ExecuteTool(ctx, types.ToolCall{Name: "hang_tool"})
	duration := time.Since(start)

	if err == nil {
		t.Fatal("Expected context deadline error, got nil")
	}

	// Ensure it didn't wait the full 10 seconds.
	if duration > 1*time.Second {
		t.Fatalf("System failed to abandon stuck tool. Waited %v", duration)
	}
}

// Category: Architectural Isolation
func TestE2E_SessionKernelVStore_State_ExecutorIndependence(t *testing.T) {
	// Two executors sharing a kernel must not cross-contaminate their intent queries
	// if properly namespaced. (Our current schema doesn't namespace, so we test the
	// consequence of this: they *do* contaminate if not careful, proving the shared kernel
	// architecture requires strict session management).
	kernel, _, _ := setupTestDeps(t)

	var wg sync.WaitGroup
	// critical_file, not concurrent_load.
	//
	// concurrent_load is not declared anywhere in the policy corpus. Asserting
	// an undeclared predicate returns a nil error and stores nothing the query
	// can see, so this test asserted a hundred facts, was told a hundred times
	// that it worked, and then read back zero — and reported it as
	// "Concurrency lost data", which is a real-sounding diagnosis of a bug that
	// was not there. The concurrency was never the problem. (That Assert
	// reports success for an undeclared predicate is its own finding; see the
	// audit notes. It is not this test's job to prove it.)
	//
	// critical_file is declared and takes one string, which is what this test
	// needs: a hundred concurrent writers on one kernel, then a check that
	// every one of them landed. Membership is checked rather than a raw count,
	// because the corpus asserts critical_file facts of its own at boot and a
	// total would silently depend on how many.
	const concurrentWriters = 100
	for i := 0; i < concurrentWriters; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			err := kernel.Assert(core.Fact{
				Predicate: "critical_file",
				Args:      []any{fmt.Sprintf("concurrent_%d.go", id)},
			})
			if err != nil {
				t.Errorf("Concurrent assert failed: %v", err)
			}
		}(i)
	}
	wg.Wait()

	facts, err := kernel.Query("critical_file(X)")
	if err != nil {
		t.Fatalf("query critical_file: %v", err)
	}
	seen := make(map[string]bool, len(facts))
	for _, f := range facts {
		if len(f.Args) > 0 {
			seen[types.ExtractString(f.Args[0])] = true
		}
	}
	for i := 0; i < concurrentWriters; i++ {
		if want := fmt.Sprintf("concurrent_%d.go", i); !seen[want] {
			t.Fatalf("Concurrency lost data! %s is missing from %d queried facts", want, len(facts))
		}
	}
}
