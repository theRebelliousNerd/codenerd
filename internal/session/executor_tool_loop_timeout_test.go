package session

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"codenerd/internal/jit/config"
	"codenerd/internal/perception"
	"codenerd/internal/tools"
	"codenerd/internal/types"
)

// The defect this guards (F-TIMEOUT-1, observed live on
// `nerd analyze internal/projectdoc`):
//
//	Error: shard execution failed: execution failed: LLM generation failed:
//	tool-result follow-up failed: context deadline exceeded
//
// That names neither the budget that expired, nor how much work had already
// succeeded, nor the flag that controls it. It is indistinguishable from a
// broken shard, and it sent this session chasing a non-defect — the run was
// progressing normally and simply needed longer, exactly as `nerd security`
// had minutes earlier.
//
// This is the third command where a timeout looked like a failure:
// `nerd tool generate` (fixed by describeStageTimeout) and `nerd dream` (fixed
// by dreamSummary) came first. The recurrence is why this is worth a helper
// rather than a one-off string.

func TestDescribeToolLoopFailure_NamesBudgetAndProgress(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	err := describeToolLoopFailure(ctx, 3, 5, context.DeadlineExceeded)
	if err == nil {
		t.Fatal("expected an error")
	}
	msg := err.Error()

	if !strings.Contains(msg, "4 tool iteration") {
		t.Errorf("does not report how many iterations completed: %s", msg)
	}
	if !strings.Contains(msg, "5 tool call") {
		t.Errorf("does not report the work done in the final round: %s", msg)
	}
	if !strings.Contains(msg, "--timeout") {
		t.Errorf("does not name the flag that fixes it: %s", msg)
	}
	if !strings.Contains(msg, "not stuck") {
		t.Errorf("does not distinguish a slow run from a broken one: %s", msg)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Error("wrapping lost the sentinel; callers can no longer test for a timeout")
	}
}

// Non-timeout failures must pass through with their original framing. Dressing
// an unrelated error as a budget problem sends the reader the wrong way — the
// exact mistake this helper exists to stop.
func TestDescribeToolLoopFailure_PassesThroughOtherErrors(t *testing.T) {
	orig := errors.New("provider returned malformed tool_use block")

	got := describeToolLoopFailure(context.Background(), 1, 1, orig)
	if got == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(got, orig) {
		t.Errorf("original error was not wrapped: %v", got)
	}
	if strings.Contains(got.Error(), "--timeout") {
		t.Errorf("a non-timeout failure was blamed on the budget: %v", got)
	}
}

func TestDescribeToolLoopFailure_NilStaysNil(t *testing.T) {
	if err := describeToolLoopFailure(context.Background(), 0, 0, nil); err != nil {
		t.Errorf("nil became %v", err)
	}
}

// A context with no deadline must still produce a usable message rather than
// claiming a budget it cannot name.
func TestDescribeToolLoopFailure_NoDeadlineStillExplains(t *testing.T) {
	err := describeToolLoopFailure(context.Background(), 0, 2, context.DeadlineExceeded)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "--timeout") {
		t.Errorf("lost the actionable hint: %v", err)
	}
}

func TestToolExplorationCutoff_NoDeadline(t *testing.T) {
	if cutoff, reserve, ok := toolExplorationCutoff(context.Background(), time.Minute); ok {
		t.Fatalf("unexpected cutoff %v with reserve %v for a context without a deadline", cutoff, reserve)
	}
}

func TestToolExplorationCutoff_ReservesConfiguredTail(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	cutoff, reserve, ok := toolExplorationCutoff(ctx, 4*time.Minute)
	if !ok {
		t.Fatal("expected a cutoff")
	}
	deadline, _ := ctx.Deadline()
	if reserve != 4*time.Minute {
		t.Fatalf("reserve = %v, want 4m", reserve)
	}
	if got := deadline.Sub(cutoff); got != reserve {
		t.Fatalf("deadline - cutoff = %v, want %v", got, reserve)
	}
}

func TestToolExplorationCutoff_ShortTurnKeepsHalfForFinal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	_, reserve, ok := toolExplorationCutoff(ctx, 5*time.Minute)
	if !ok {
		t.Fatal("expected a cutoff")
	}
	if reserve < 90*time.Millisecond || reserve > 100*time.Millisecond {
		t.Fatalf("reserve = %v, want approximately half of the short turn", reserve)
	}
}

// deadlineToolLoopClient deliberately never concludes while exploration tools
// remain. Once the executor removes them for its reserved final call, it emits
// a verdict immediately. This reproduces the live `nerd review` failure without
// making a test wait 12 or 25 minutes.
type deadlineToolLoopClient struct {
	toolName            string
	ordinaryFollowups   atomic.Int32
	finalFollowups      atomic.Int32
	explorationDeadline time.Time
	explorationErr      error
	finalDeadline       time.Time
	finalStarted        time.Time
}

func (c *deadlineToolLoopClient) Complete(context.Context, string) (string, error) {
	return "", nil
}

func (c *deadlineToolLoopClient) CompleteWithSystem(context.Context, string, string) (string, error) {
	return "", nil
}

func (c *deadlineToolLoopClient) CompleteWithStreaming(
	context.Context, string, string, bool,
) (<-chan string, <-chan types.StreamResult) {
	w, out, done := types.NewStream()
	w.Finish(types.StreamResult{})
	return out, done
}

func (c *deadlineToolLoopClient) CompleteWithTools(
	context.Context, string, string, []types.ToolDefinition,
) (*types.LLMToolResponse, error) {
	return &types.LLMToolResponse{
		ToolCalls:  []types.ToolCall{{ID: "deadline-read-1", Name: c.toolName}},
		StopReason: "tool_use",
	}, nil
}

func (c *deadlineToolLoopClient) CompleteWithToolResults(
	ctx context.Context,
	_ string,
	history []types.Message,
	availableTools []types.ToolDefinition,
) (*types.LLMToolResponse, error) {
	// The initial generation arrives here too: a working loop is active on
	// every tool-loop turn, so the turn is sent as a working request rather
	// than through CompleteWithTools.
	if !historyCarriesToolResults(history) {
		return &types.LLMToolResponse{
			ToolCalls:  []types.ToolCall{{ID: "deadline-read-1", Name: c.toolName}},
			StopReason: "tool_use",
		}, nil
	}
	if len(availableTools) > 0 {
		c.ordinaryFollowups.Add(1)
		c.explorationDeadline, _ = ctx.Deadline()
		<-ctx.Done()
		c.explorationErr = ctx.Err()
		return nil, c.explorationErr
	}
	c.finalFollowups.Add(1)
	c.finalDeadline, _ = ctx.Deadline()
	c.finalStarted = time.Now()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &types.LLMToolResponse{Text: "deadline-safe verdict", StopReason: "end_turn"}, nil
}

const (
	deadlineProbeTool    = "deadline_reserve_probe"
	deadlineProbeReserve = time.Second
)

func registerDeadlineProbeTool(t testing.TB) *atomic.Int32 {
	t.Helper()
	executions := new(atomic.Int32)
	registerTestTool(t, &tools.Tool{
		Effect:   tools.EffectRead,
		Name:     deadlineProbeTool,
		Category: tools.CategoryGeneral,
		Execute: func(context.Context, map[string]any) (string, error) {
			executions.Add(1)
			return "probe evidence", nil
		},
	})
	return executions
}

func runDeadlineToolLoopProbe(t testing.TB, workspace string) (*deadlineToolLoopClient, time.Time) {
	t.Helper()
	client := &deadlineToolLoopClient{toolName: deadlineProbeTool}
	executor := NewExecutor(
		nil, &MockVirtualStore{}, client, &MockJITCompiler{}, &MockConfigFactory{}, &MockTransducer{})
	executor.config.EnableSafetyGate = false
	executor.config.WorkspaceRoot = workspace
	executor.config.ToolTimeout = time.Second
	executor.config.FinalAnswerReserve = deadlineProbeReserve

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	turnDeadline, _ := ctx.Deadline()
	result := &ExecutionResult{Intent: perception.Intent{Verb: "/review", Category: "/query"}}
	cfg := &config.EffectiveAgentRuntimeConfig{AllowedTools: []string{deadlineProbeTool}}

	response, _, err := executor.runToolLoop(ctx, "system", "review this", cfg, nil, result)
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	if response == nil || response.Text != "deadline-safe verdict" {
		t.Fatalf("response = %#v, want deadline-safe verdict", response)
	}
	if got := client.ordinaryFollowups.Load(); got != 1 {
		t.Fatalf("ordinary follow-ups = %d, want 1", got)
	}
	if got := client.finalFollowups.Load(); got != 1 {
		t.Fatalf("final follow-ups = %d, want 1", got)
	}
	return client, turnDeadline
}

func TestRunToolLoop_ReservesTimeForFinalVerdict(t *testing.T) {
	executions := registerDeadlineProbeTool(t)

	// The provider waits for the real exploration context timer. A virtual
	// clock makes the handoff independent of time spent preparing requests.
	synctest.Test(t, func(t *testing.T) {
		client, turnDeadline := runDeadlineToolLoopProbe(t, t.TempDir())
		explorationDeadline := turnDeadline.Add(-deadlineProbeReserve)
		if got := executions.Load(); got != 1 {
			t.Fatalf("tool executions = %d, want 1; deadline finalization must not replay side effects", got)
		}
		if !client.explorationDeadline.Equal(explorationDeadline) || !errors.Is(client.explorationErr, context.DeadlineExceeded) {
			t.Fatalf("exploration deadline/error = %v / %v, want %v / deadline exceeded", client.explorationDeadline, client.explorationErr, explorationDeadline)
		}
		if !client.finalDeadline.Equal(turnDeadline) {
			t.Fatalf("final deadline = %v, want original turn deadline %v", client.finalDeadline, turnDeadline)
		}
		if got := turnDeadline.Sub(client.finalStarted); got != deadlineProbeReserve {
			t.Fatalf("final call started with %v remaining on the test clock, want %v", got, deadlineProbeReserve)
		}
	})
}

// BenchmarkRunToolLoop_FinalVerdictHandoff measures the real time from the
// exploration deadline to provider entry, including timer wake-up and final
// request preparation. Use -benchtime=1x to sample one turn per run.
func BenchmarkRunToolLoop_FinalVerdictHandoff(b *testing.B) {
	executions := registerDeadlineProbeTool(b)
	workspace := b.TempDir()
	var handoff time.Duration
	for b.Loop() {
		client, _ := runDeadlineToolLoopProbe(b, workspace)
		if client.explorationDeadline.IsZero() || !errors.Is(client.explorationErr, context.DeadlineExceeded) {
			b.Fatalf("exploration did not reach a deadline: %v / %v", client.explorationDeadline, client.explorationErr)
		}
		handoff += client.finalStarted.Sub(client.explorationDeadline)
	}
	if got := int(executions.Load()); got != b.N {
		b.Fatalf("tool executions = %d, want %d", got, b.N)
	}
	b.ReportMetric(0, "ns/op")
	b.ReportMetric(float64(handoff.Nanoseconds())/float64(b.N), "cutoff-to-provider-ns/op")
}
