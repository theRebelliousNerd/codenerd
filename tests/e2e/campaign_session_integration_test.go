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

// Each run crosses the real campaign scheduler, Session JIT executor and
// read-only tool registry. Observations come from a temporary file.
func TestE2E_CampaignSession_ReadOnlyRunOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		wantStatus campaign.CampaignStatus
	}{
		{"completed_read", campaign.StatusCompleted},
		{"retry_after_read_failure", campaign.StatusCompleted},
		{"failed_read", campaign.StatusFailed},
		{"canceled_during_read", campaign.StatusPaused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAsyncReadFixture(t, 0)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			var canceledRead atomic.Pointer[session.SubAgent]
			var releaseRead chan struct{}
			noReplan := false
			policy := nerdconfig.CampaignConfig{MaxParallelTasks: 1, MaxTaskAttempts: 1, ReplanAtAttemptCap: &noReplan}
			wantReads := int32(1)
			if tc.name == "retry_after_read_failure" {
				wantReads = 2
				policy.MaxTaskAttempts = 2
				policy.RetryBackoffBase = "1ms"
				f.model.retryAfterToolError = true
				read := f.registry.Get("read_file")
				execute := read.Execute
				read.Execute = func(ctx context.Context, args map[string]any) (string, error) {
					if f.reads.Load() == 0 {
						args = map[string]any{"path": filepath.Join(f.root, "absent.txt")}
					}
					return execute(ctx, args)
				}
			}
			if tc.wantStatus == campaign.StatusFailed {
				f.model.path = filepath.Join(f.root, "absent.txt")
			}
			if tc.wantStatus == campaign.StatusPaused {
				releaseRead = make(chan struct{})
				read := f.registry.Get("read_file")
				read.Execute = func(readCtx context.Context, _ map[string]any) (string, error) {
					active := f.spawner.ListActive()
					if len(active) != 1 {
						return "", fmt.Errorf("read callback belongs to %d active subagents, want one", len(active))
					}
					canceledRead.Store(active[0])
					cancel()
					<-readCtx.Done()
					// Hold the canceled reader through the campaign's
					// pause acknowledgement. Fixture shutdown joins it.
					<-releaseRead
					return "", readCtx.Err()
				}
			}
			orch, err := campaign.NewOrchestrator(campaign.OrchestratorConfig{
				Workspace: f.root, Kernel: f.kernel, LLMClient: f.model, PlanningLLMClient: f.model,
				Executor: tactile.NewDirectExecutor(), VirtualStore: &core.VirtualStore{},
				ShardManager: coreshards.NewShardManager(), TaskExecutor: f.jit,
				Campaign: policy,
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
			var runErr error
			if releaseRead == nil {
				runErr = orch.Run(ctx)
			} else {
				runResult := make(chan error, 1)
				go func() { runResult <- orch.Run(ctx) }()
				returned := false
				defer func() {
					close(releaseRead)
					if !returned {
						cancel()
						select {
						case <-runResult:
						case <-time.After(5 * time.Second):
							t.Error("campaign owner did not exit after read release")
						}
					}
				}()
				// The campaign context has already canceled during the
				// read. A separate bound detects a waiter that hangs.
				select {
				case runErr = <-runResult:
					returned = true
				case <-time.After(20 * time.Second):
					t.Fatal("campaign cancellation did not return while the canceled reader was held")
				}
			}
			switch tc.wantStatus {
			case campaign.StatusCompleted:
				if runErr != nil || f.reads.Load() != wantReads {
					t.Fatalf("completed read: error=%v, reads=%d", runErr, f.reads.Load())
				}
			case campaign.StatusFailed:
				if runErr == nil || ctx.Err() != nil || f.reads.Load() != 1 {
					t.Fatalf("failed read: error=%v, context=%v, reads=%d", runErr, ctx.Err(), f.reads.Load())
				}
			case campaign.StatusPaused:
				child := canceledRead.Load()
				if !errors.Is(runErr, context.Canceled) || child == nil {
					t.Fatalf("canceled read: error=%v, reached tool=%t", runErr, child != nil)
				}
				select {
				case <-child.Done():
					t.Fatal("subagent retired before the canceled read was released")
				default:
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
					persisted.Phases[0].Status != campaign.PhaseCompleted {
					t.Fatalf("successful read was not recorded: progress=%+v, phase=%s, task=%+v", progress, persisted.Phases[0].Status, recorded)
				}
				if len(recorded.Artifacts) != 1 {
					t.Fatalf("expected one durable read report: %+v", recorded.Artifacts)
				}
				report, err := os.ReadFile(filepath.Join(f.root, recorded.Artifacts[0].Path))
				if err != nil || !strings.Contains(string(report), f.marker) {
					t.Fatalf("durable report lacks actual source observation: %q, %v", report, err)
				}
				if tc.name == "retry_after_read_failure" {
					if len(recorded.Attempts) != 1 || recorded.Attempts[0].Outcome != "/failure" ||
						!strings.Contains(recorded.Attempts[0].Error, "absent.txt") {
						t.Fatalf("completion lost the recorded failed attempt: %+v", recorded)
					}
				} else if len(recorded.Attempts) != 0 || recorded.LastError != "" {
					t.Fatalf("first-attempt completion recorded a failure: %+v", recorded)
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

			if child := canceledRead.Load(); child != nil {
				// A stop request is not retirement. The owner must
				// report this still-held reader when its wait expires.
				waitCtx, stopWaiting := context.WithCancel(t.Context())
				stopWaiting()
				unjoined, err := f.spawner.Shutdown(waitCtx)
				if err == nil || len(unjoined) != 1 || unjoined[0] != child.GetID() {
					t.Fatalf("shutdown acknowledged a held reader: unjoined=%v err=%v", unjoined, err)
				}
			}

			source, err := os.ReadFile(f.path)
			if err != nil || string(source) != f.body {
				t.Fatalf("source changed during read-only campaign: %q, %v", source, err)
			}
		})
	}
}
