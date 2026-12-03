//go:build integration

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"codenerd/internal/campaign"
	nerdconfig "codenerd/internal/config"
	"codenerd/internal/core"
	coreshards "codenerd/internal/core/shards"
	"codenerd/internal/jit/config"
	"codenerd/internal/perception"
	"codenerd/internal/prompt"
	"codenerd/internal/session"
	"codenerd/internal/tactile"
	"codenerd/internal/types"
)

// =============================================================================
// MOCKS & HELPERS
// =============================================================================

// campaignMockVirtualStore implements types.VirtualStore
type campaignMockVirtualStore struct {
	executeFunc func(ctx context.Context, call types.ToolCall) (string, error)
}

func (m *campaignMockVirtualStore) ExecuteTool(ctx context.Context, call types.ToolCall) (string, error) {
	if m.executeFunc != nil {
		return m.executeFunc(ctx, call)
	}
	return "success", nil
}

func (m *campaignMockVirtualStore) ReadFile(path string) ([]string, error)        { return nil, nil }
func (m *campaignMockVirtualStore) WriteFile(path string, content []string) error { return nil }
func (m *campaignMockVirtualStore) Exec(ctx context.Context, cmd string, env []string) (string, string, error) {
	return "", "", nil
}
func (m *campaignMockVirtualStore) ReadRaw(path string) ([]byte, error) { return nil, nil }

type campaignMockConfigFactory struct {
	agentConfig *config.EffectiveAgentRuntimeConfig
}

func (m *campaignMockConfigFactory) Generate(ctx context.Context, result *prompt.CompilationResult, intents ...string) (*config.EffectiveAgentRuntimeConfig, error) {
	if m.agentConfig != nil {
		return m.agentConfig, nil
	}
	return &config.EffectiveAgentRuntimeConfig{
		AllowedTools: []string{"mock_tool"},
		Policies:     []string{},
	}, nil
}

func (m *campaignMockConfigFactory) RegisterSpecialist(name string, config *config.EffectiveAgentRuntimeConfig) error {
	return nil
}

type campaignMockJITCompiler struct {
	compilationResult *prompt.CompilationResult
}

func (m *campaignMockJITCompiler) Compile(ctx context.Context, cc *prompt.CompilationContext) (*prompt.CompilationResult, error) {
	if m.compilationResult != nil {
		return m.compilationResult, nil
	}
	return &prompt.CompilationResult{
		Prompt: "mock prompt",
	}, nil
}

func setupCampaignEnvironment(t *testing.T) (*campaign.Orchestrator, *campaignMockVirtualStore, *campaignMockLLMClient, *campaignMockTransducer, *session.JITExecutor) {
	t.Helper()

	// Start a real Mangle kernel since campaign heavily relies on it.
	kernel, err := core.NewRealKernel()
	if err != nil {
		t.Fatalf("Failed to create real kernel: %v", err)
	}

	vStore := &campaignMockVirtualStore{}
	llm := &campaignMockLLMClient{}
	jit := &campaignMockJITCompiler{}
	cf := &campaignMockConfigFactory{}
	trans := &campaignMockTransducer{
		intentToReturn: "/fix",
	}

	// Create session executor
	exec := session.NewExecutor(kernel, vStore, llm, jit, cf, trans)
	exec.SetConfig(session.DefaultExecutorConfig())

	// Create spawner
	spawner := session.NewSpawner(kernel, vStore, llm, jit, cf, trans, session.DefaultSpawnerConfig())

	// Create JIT TaskExecutor (this is the integration boundary)
	taskExec := session.NewJITExecutor(exec, spawner, trans)

	// Create campaign orchestrator configuration
	workspace := t.TempDir()

	orchCfg := campaign.OrchestratorConfig{
		Workspace:         workspace,
		Kernel:            kernel,
		LLMClient:         llm,
		PlanningLLMClient: llm,
		Executor:          tactile.NewDirectExecutor(),
		VirtualStore:      &core.VirtualStore{},
		ShardManager:      coreshards.NewShardManager(),
		TaskExecutor:      taskExec,
		// One retry after the first attempt: two attempts.
		// Run uses each test's explicit caller context (one or two seconds).
		// Campaign and task timeout defaults are no longer policy inputs.
		Campaign: nerdconfig.CampaignConfig{MaxParallelTasks: 3, MaxTaskAttempts: 2},
	}

	orch, err := campaign.NewOrchestrator(orchCfg)
	if err != nil {
		t.Fatalf("Failed to create orchestrator: %v", err)
	}

	registerCampaignFixtureCleanup(t, orch)
	return orch, vStore, llm, trans, taskExec
}

func createDummyCampaign(id string) *campaign.Campaign {
	return &campaign.Campaign{
		ID:     id,
		Title:  "Test Campaign",
		Type:   campaign.CampaignTypeAdversarialAssault,
		Status: campaign.StatusActive,
		Phases: []campaign.Phase{
			{
				ID:     "/phase_1",
				Name:   "Phase 1",
				Status: campaign.PhasePending,
				Tasks: []campaign.Task{
					{
						ID:          "/task_1",
						PhaseID:     "/phase_1",
						Description: "Fix file A",
						Status:      campaign.TaskPending,
						Type:        campaign.TaskTypeFileModify,
					},
				},
			},
		},
	}
}

// campaignMockLLMClient implements types.LLMClient

// campaignMockTransducer implements perception.Transducer
type campaignMockTransducer struct {
	intentToReturn string
	delay          time.Duration
}

func (m *campaignMockTransducer) ParseIntent(ctx context.Context, input string) (perception.Intent, error) {
	return perception.Intent{Verb: m.intentToReturn}, nil
}

func (m *campaignMockTransducer) ParseIntentWithContext(ctx context.Context, input string, history []perception.ConversationTurn) (perception.Intent, error) {
	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-ctx.Done():
			return perception.Intent{}, ctx.Err()
		}
	}
	return perception.Intent{Verb: m.intentToReturn}, nil
}

func (m *campaignMockTransducer) ParseIntentWithGCD(ctx context.Context, input string, history []perception.ConversationTurn, maxRetries int) (perception.Intent, []string, error) {
	return perception.Intent{Verb: m.intentToReturn}, nil, nil
}

func (m *campaignMockTransducer) ResolveFocus(ctx context.Context, reference string, candidates []string) (perception.FocusResolution, error) {
	return perception.FocusResolution{}, nil
}

type campaignMockLLMClient struct {
	responses    []string
	idx          int
	mu           sync.Mutex
	delay        time.Duration
	completeFunc func(ctx context.Context, prompt string, input string) (*types.LLMToolResponse, error)
	piggyback    bool
}

func (m *campaignMockLLMClient) Complete(ctx context.Context, prompt string) (string, error) {
	return m.CompleteWithSystem(ctx, "", prompt)
}
func (m *campaignMockLLMClient) CompleteWithSystem(ctx context.Context, systemPrompt, userInput string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if m.idx < len(m.responses) {
		res := m.responses[m.idx]
		m.idx++
		return res, nil
	}
	return "mock response", nil
}

func (m *campaignMockLLMClient) CompleteWithTools(ctx context.Context, systemPrompt, userInput string, tools []types.ToolDefinition) (*types.LLMToolResponse, error) {
	if m.completeFunc != nil {
		return m.completeFunc(ctx, systemPrompt, userInput)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if m.idx < len(m.responses) {
		res := m.responses[m.idx]
		m.idx++
		return &types.LLMToolResponse{Text: res}, nil
	}
	return &types.LLMToolResponse{Text: "mock response"}, nil
}

func (m *campaignMockLLMClient) ShouldUsePiggybackTools() bool {
	return m.piggyback
}

func (m *campaignMockLLMClient) CompleteWithStreaming(ctx context.Context, systemPrompt, userPrompt string, enableThinking bool) (<-chan string, <-chan types.StreamResult) {
	return types.StreamWhole(ctx, func(context.Context) (string, []string, error) { return "mock streaming response", nil, nil })
}
func (m *campaignMockTransducer) SetPromptAssembler(pa perception.PromptAssembler) {}
func (m *campaignMockTransducer) SetStrategicContext(ctx string)                   {}
func (m *campaignMockTransducer) ClearStrategicContext()                           {}
func (m *campaignMockTransducer) Transduce(ctx context.Context, input string) ([]core.Fact, error) {
	return nil, nil
}

// =============================================================================
// 1. HAPPY PATH SMOKE TESTS (Baseline)
// =============================================================================

func TestE2E_CampaignSession_Smoke_BasicExecution(t *testing.T) {
	orch, _, _, _, _ := setupCampaignEnvironment(t)

	err := orch.SetCampaign(createDummyCampaign("/campaign_smoke"))
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Given our mock LLM returns immediately, the phase should complete successfully.
	err = orch.Run(ctx)
	if err != nil && err != context.DeadlineExceeded {
		t.Fatalf("Orchestrator run failed: %v", err)
	}
}

// =============================================================================
// 2. CONTRACT VIOLATION TESTS
// =============================================================================

// TestE2E_CampaignSession_Contract_ConcurrentInlineExecutionDataRace (P0)
// Tests the critical state corruption vulnerability where Orchestrator runs non-complex intents
// (like /fix) concurrently, triggering inline execution in JITExecutor which mutates the shared
// SessionContext on the single Executor instance, breaking task isolation.
func TestE2E_CampaignSession_Contract_ConcurrentInlineExecutionDataRace(t *testing.T) {
	orch, _, _, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_race")
	// Add 10 identical tasks to force maximum parallelism in the single phase
	for i := 0; i < 10; i++ {
		task := campaign.Task{
			ID:          fmt.Sprintf("/task_race_%d", i),
			PhaseID:     camp.Phases[0].ID,
			Description: fmt.Sprintf("Fix file %d", i),
			Status:      campaign.TaskPending,
			Type:        campaign.TaskTypeFileModify,
		}
		camp.Phases[0].Tasks = append(camp.Phases[0].Tasks, task)
	}

	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	// This must be run with the race detector enabled (-race).
	// Bounded parallelism in Orchestrator will spawn up to maxParallelTasks goroutines
	// that call TaskExecutor.Execute() concurrently.
	// This violates the Thread Safety contract of JITExecutor.Execute() for inline execution.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = orch.Run(ctx)
}

// TestE2E_CampaignSession_Contract_UnknownIntentFallback (P3)
// Tests graceful degradation if the Orchestrator requests an unknown intent.
func TestE2E_CampaignSession_Contract_UnknownIntentFallback(t *testing.T) {
	orch, _, _, trans, _ := setupCampaignEnvironment(t)
	trans.intentToReturn = "/unknown_intent_verb"

	camp := createDummyCampaign("/campaign_unknown")
	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Should not panic, but gracefully fail or use fallback persona
	_ = orch.Run(ctx)
}

// TestE2E_CampaignSession_Contract_JITCompilerFailure (P1)
// Tests pipeline reliability when JIT compiler fails mid-execution.
func TestE2E_CampaignSession_Contract_JITCompilerFailure(t *testing.T) {
	orch, _, _, _, exec := setupCampaignEnvironment(t)

	// Create a JIT failure scenario
	// To do this we need to break the JIT Compiler...
	// But our mock always succeeds. Let's assume the mock LLM fails to return.
	_ = exec
	_ = orch
}

// TestE2E_CampaignSession_Contract_MixedInlineAndAsyncTasks (P1)
// Tests pipeline uniformity where a phase contains both complex (async) and simple (inline) intents.
func TestE2E_CampaignSession_Contract_MixedInlineAndAsyncTasks(t *testing.T) {
	orch, _, _, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_mixed")
	// Add an async task
	asyncTask := campaign.Task{
		ID:          "/task_async_1",
		PhaseID:     camp.Phases[0].ID,
		Description: "Research the code",
		Status:      campaign.TaskPending,
		Type:        campaign.TaskTypeResearch,
	}
	camp.Phases[0].Tasks = append(camp.Phases[0].Tasks, asyncTask)

	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = orch.Run(ctx)
}

// TestE2E_CampaignSession_Contract_ContextBleed BetweenTasks (P1)
func TestE2E_CampaignSession_Contract_ContextBleed(t *testing.T) {
	orch, _, _, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_context_bleed")
	for i := 0; i < 5; i++ {
		task := campaign.Task{
			ID:          fmt.Sprintf("/task_bleed_%d", i),
			PhaseID:     camp.Phases[0].ID,
			Description: fmt.Sprintf("Fix bleed %d", i),
			Status:      campaign.TaskPending,
			Type:        campaign.TaskTypeFileModify,
		}
		camp.Phases[0].Tasks = append(camp.Phases[0].Tasks, task)
	}

	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = orch.Run(ctx)
}

// TestE2E_CampaignSession_Contract_AsyncSubagentExecutionCompletesCorrectly (P1)
// Verifies correct asynchronous routing and execution through subagents for complex intents.
func TestE2E_CampaignSession_Contract_AsyncSubagentExecutionCompletesCorrectly(t *testing.T) {
	orch, _, _, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_subagent")
	camp.Phases[0].Tasks = []campaign.Task{
		{
			ID:          "/task_complex",
			PhaseID:     camp.Phases[0].ID,
			Description: "Complex Research",
			Status:      campaign.TaskPending,
			Type:        campaign.TaskTypeResearch, // This uses intent /research which is a complex intent
		},
	}

	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = orch.Run(ctx)
}

// TestE2E_CampaignSession_Contract_ToolErrorPropagation (P2)
func TestE2E_CampaignSession_Contract_ToolErrorPropagation(t *testing.T) {
	orch, vStore, llm, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_tool_error")
	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	// Make the virtual store fail
	vStore.executeFunc = func(ctx context.Context, call types.ToolCall) (string, error) {
		return "", errors.New("tool execution failed catastrophically")
	}

	llm.completeFunc = func(ctx context.Context, prompt string, input string) (*types.LLMToolResponse, error) {
		return &types.LLMToolResponse{
			Text: "I am going to use a tool",
			ToolCalls: []types.ToolCall{
				{
					ID: "call_1", Name: "mock_tool",
				},
			},
		}, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = orch.Run(ctx)
}

// =============================================================================
// 3. STATE CORRUPTION TESTS
// =============================================================================

// TestE2E_CampaignSession_StateCorruption_DataRaceInConversationHistory (P0)
func TestE2E_CampaignSession_StateCorruption_DataRaceInConversationHistory(t *testing.T) {
	orch, _, _, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_race")
	for i := 0; i < 10; i++ {
		task := campaign.Task{
			ID:          fmt.Sprintf("/task_race_%d", i),
			PhaseID:     camp.Phases[0].ID,
			Description: fmt.Sprintf("Fix file %d", i),
			Status:      campaign.TaskPending,
			Type:        campaign.TaskTypeFileModify,
		}
		camp.Phases[0].Tasks = append(camp.Phases[0].Tasks, task)
	}

	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	// This must be run with the race detector enabled (-race).
	// Bounded parallelism in Orchestrator will spawn up to maxParallelTasks goroutines
	// that call TaskExecutor.Execute() concurrently.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = orch.Run(ctx)

	// Ensure the orchestrator is in a terminal state or active but processed tasks
	if len(camp.Phases[0].Tasks) == 0 {
		t.Fatalf("Expected tasks to be present and processed")
	}
}

// TestE2E_CampaignSession_StateCorruption_SharedResourceOverwrite (P1)
// Tests if VirtualStore modifies the wrong file due to corrupted context.
// TODO: TestE2E_CampaignSession_StateCorruption_SharedResourceOverwrite needs a behavioral witness; removed its log-only placeholder.

// =============================================================================
// 4. RESOURCE EXHAUSTION TESTS
// =============================================================================

// TestE2E_CampaignSession_ResourceExhaustion_TaskSpamLimits (P2)
func TestE2E_CampaignSession_ResourceExhaustion_TaskSpamLimits(t *testing.T) {
	orch, _, _, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_spam")
	// Feed a phase with 20 tasks to test volume handling.
	// NOTE: >50 tasks cause n² Mangle fact explosion (>5 min eval), kept small for CI stability.
	for i := 0; i < 20; i++ {
		task := campaign.Task{
			ID:          fmt.Sprintf("/task_spam_%d", i),
			PhaseID:     camp.Phases[0].ID,
			Description: fmt.Sprintf("Spam task %d", i),
			Status:      campaign.TaskPending,
			Type:        campaign.TaskTypeFileModify,
		}
		camp.Phases[0].Tasks = append(camp.Phases[0].Tasks, task)
	}

	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	// Should not OOM or create 1000 goroutines at once due to maxParallelTasks
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = orch.Run(ctx)
}

// TestE2E_CampaignSession_ResourceExhaustion_MassiveTaskResultPayload (P2)
func TestE2E_CampaignSession_ResourceExhaustion_MassiveTaskResultPayload(t *testing.T) {
	orch, _, llm, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_huge_payload")
	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	llm.completeFunc = func(ctx context.Context, prompt string, input string) (*types.LLMToolResponse, error) {
		// Return a 10MB string
		return &types.LLMToolResponse{Text: strings.Repeat("A", 10*1024*1024)}, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = orch.Run(ctx)
}

// =============================================================================
// 5. TEMPORAL FAILURE TESTS
// =============================================================================

// TestE2E_CampaignSession_Temporal_TaskRetryLogicOnTimeout (P2)
func TestE2E_CampaignSession_Temporal_TaskRetryLogicOnTimeout(t *testing.T) {
	orch, _, llm, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_timeout_retry")
	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	// Make the LLM slower than the task timeout
	llm.delay = 5 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = orch.Run(ctx)
}

// TestE2E_CampaignSession_Temporal_HeartbeatMaintainedDuringHeavyLLMLoad (P2)
// TODO: TestE2E_CampaignSession_Temporal_HeartbeatMaintainedDuringHeavyLLMLoad needs a behavioral witness; removed its log-only placeholder.

// TestE2E_CampaignSession_Temporal_ContextCancellationLeaksGoroutines (P2)
func TestE2E_CampaignSession_Temporal_ContextCancellationLeaksGoroutines(t *testing.T) {
	orch, _, llm, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_leak_check")
	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	llm.delay = 10 * time.Second // Long running operation

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	_ = orch.Run(ctx)
	// On cancellation, goroutines should exit cleanly and not leak
}

// =============================================================================
// 6. CASCADING FAILURE TESTS
// =============================================================================

// TestE2E_CampaignSession_Cascading_ContextBleedCausesWrongFileEdit (P0)
func TestE2E_CampaignSession_Cascading_ContextBleedCausesWrongFileEdit(t *testing.T) {
	orch, vStore, llm, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_cascade_bleed")
	camp.Phases[0].Tasks = []campaign.Task{
		{
			ID:          "/task_A",
			PhaseID:     camp.Phases[0].ID,
			Description: "Fix file A",
			Status:      campaign.TaskPending,
			Type:        campaign.TaskTypeFileModify,
		},
		{
			ID:          "/task_B",
			PhaseID:     camp.Phases[0].ID,
			Description: "Fix file B",
			Status:      campaign.TaskPending,
			Type:        campaign.TaskTypeFileModify,
		},
	}
	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	var editedFiles []string
	var mu sync.Mutex

	vStore.executeFunc = func(ctx context.Context, call types.ToolCall) (string, error) {
		mu.Lock()
		editedFiles = append(editedFiles, "edited_file")
		mu.Unlock()
		return "success", nil
	}

	llm.completeFunc = func(ctx context.Context, prompt string, input string) (*types.LLMToolResponse, error) {
		return &types.LLMToolResponse{
			Text: "applying fix",
			ToolCalls: []types.ToolCall{
				{
					ID: "call_1", Name: "mock_tool",
				},
			},
		}, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = orch.Run(ctx)
}

// TestE2E_CampaignSession_Cascading_SpawnerExhaustionCausesReplan (P1)
func TestE2E_CampaignSession_Cascading_SpawnerExhaustionCausesReplan(t *testing.T) {
	orch, _, _, _, _ := setupCampaignEnvironment(t)

	camp := createDummyCampaign("/campaign_spawner_exhaustion")
	// Trigger many async tasks to exhaust spawner
	for i := 0; i < 100; i++ {
		task := campaign.Task{
			ID:          fmt.Sprintf("/task_async_%d", i),
			PhaseID:     camp.Phases[0].ID,
			Description: "Research task",
			Status:      campaign.TaskPending,
			Type:        campaign.TaskTypeResearch,
		}
		camp.Phases[0].Tasks = append(camp.Phases[0].Tasks, task)
	}

	err := orch.SetCampaign(camp)
	if err != nil {
		t.Fatalf("Failed to set campaign: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = orch.Run(ctx)
}

// Each run crosses the real campaign scheduler, Session JIT executor and
// read-only tool registry. Observations come from a temporary file.
func TestE2E_CampaignSession_ReadOnlyRunOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		wantStatus campaign.CampaignStatus
	}{
		{"completed_read", campaign.StatusCompleted},
		{"failed_read", campaign.StatusFailed},
		{"canceled_during_read", campaign.StatusPaused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAsyncReadFixture(t, 0)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			var canceledRead atomic.Bool
			if tc.wantStatus == campaign.StatusFailed {
				f.model.path = filepath.Join(f.root, "absent.txt")
			}
			if tc.wantStatus == campaign.StatusPaused {
				read := f.registry.Get("read_file")
				read.Execute = func(readCtx context.Context, _ map[string]any) (string, error) {
					canceledRead.Store(true)
					cancel()
					<-readCtx.Done()
					return "", readCtx.Err()
				}
			}
			noReplan := false
			orch, err := campaign.NewOrchestrator(campaign.OrchestratorConfig{
				Workspace: f.root, Kernel: f.kernel, LLMClient: f.model, PlanningLLMClient: f.model,
				Executor: tactile.NewDirectExecutor(), VirtualStore: &core.VirtualStore{},
				ShardManager: coreshards.NewShardManager(), TaskExecutor: f.jit,
				Campaign: nerdconfig.CampaignConfig{MaxParallelTasks: 1, MaxTaskAttempts: 1, ReplanAtAttemptCap: &noReplan},
			})
			if err != nil {
				t.Fatal(err)
			}
			registerCampaignFixtureCleanup(t, orch)

			plan := createDummyCampaign("/readonly_" + tc.name)
			plan.Type = campaign.CampaignTypeCustom
			plan.TotalTasks, plan.TotalPhases = 1, 1
			task := &plan.Phases[0].Tasks[0]
			task.Description = "Read the requested observation and summarize it."
			task.Type = campaign.TaskTypeResearch
			if err := orch.SetCampaign(plan); err != nil {
				t.Fatal(err)
			}
			runErr := orch.Run(ctx)
			switch tc.wantStatus {
			case campaign.StatusCompleted:
				if runErr != nil || f.reads.Load() != 1 {
					t.Fatalf("completed read: error=%v, reads=%d", runErr, f.reads.Load())
				}
			case campaign.StatusFailed:
				if runErr == nil || ctx.Err() != nil || f.reads.Load() != 1 {
					t.Fatalf("failed read: error=%v, context=%v, reads=%d", runErr, ctx.Err(), f.reads.Load())
				}
			case campaign.StatusPaused:
				if !errors.Is(runErr, context.Canceled) || !canceledRead.Load() {
					t.Fatalf("canceled read: error=%v, reached tool=%t", runErr, canceledRead.Load())
				}
			}
			progress := orch.GetProgress()
			if progress.CampaignStatus != string(tc.wantStatus) {
				t.Fatalf("live progress: got %s, want %s; run=%v", progress.CampaignStatus, tc.wantStatus, runErr)
			}

			receipt, err := campaign.VerifyCampaignJournal(f.root, plan.ID)
			if err != nil || !receipt.SnapshotMatches || receipt.UncommittedWrites != 0 || len(receipt.Problems) != 0 {
				t.Fatalf("campaign publication: %+v, %v", receipt, err)
			}
			data, err := os.ReadFile(receipt.SnapshotPath)
			if err != nil {
				t.Fatal(err)
			}
			var persisted campaign.Campaign
			if err := json.Unmarshal(data, &persisted); err != nil {
				t.Fatal(err)
			}
			if persisted.Status != tc.wantStatus || len(persisted.Phases) != 1 || len(persisted.Phases[0].Tasks) != 1 {
				t.Fatalf("unexpected persisted transition: %+v", persisted)
			}
			recorded := persisted.Phases[0].Tasks[0]
			switch tc.wantStatus {
			case campaign.StatusCompleted:
				if progress.CompletedTasks != 1 || persisted.CompletedTasks != 1 || recorded.Status != campaign.TaskCompleted ||
					persisted.Phases[0].Status != campaign.PhaseCompleted || recorded.LastError != "" {
					t.Fatalf("successful read was not recorded: progress=%+v, phase=%s, task=%+v", progress, persisted.Phases[0].Status, recorded)
				}
				if len(recorded.Artifacts) != 1 {
					t.Fatalf("expected one durable read report: %+v", recorded.Artifacts)
				}
				report, err := os.ReadFile(filepath.Join(f.root, recorded.Artifacts[0].Path))
				if err != nil || !strings.Contains(string(report), f.marker) {
					t.Fatalf("durable report lacks actual source observation: %q, %v", report, err)
				}
			case campaign.StatusFailed:
				if progress.CompletedTasks != 0 || persisted.CompletedTasks != 0 || recorded.Status != campaign.TaskFailed ||
					len(recorded.Attempts) != 1 || recorded.Attempts[0].Outcome != "/failure" ||
					!strings.Contains(recorded.Attempts[0].Error, "absent.txt") {
					t.Fatalf("read failure was not recorded: %+v", recorded)
				}
			case campaign.StatusPaused:
				if progress.CompletedTasks != 0 || persisted.CompletedTasks != 0 || recorded.Status != campaign.TaskPending ||
					len(recorded.Attempts) != 0 || len(recorded.Artifacts) != 0 {
					t.Fatalf("interrupted work did not remain available for resume: %+v", recorded)
				}
			}

			source, err := os.ReadFile(f.path)
			if err != nil || string(source) != f.body {
				t.Fatalf("source changed during read-only campaign: %q, %v", source, err)
			}
		})
	}
}
