//go:build integration

package e2e_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"codenerd/internal/core/shards"
	"codenerd/internal/session"
	"codenerd/internal/types"
)

// delegatedExecutor mirrors the boot adapter from ShardManager to a typed task request.
type delegatedExecutor struct{ session.TaskExecutor }

func (d delegatedExecutor) Execute(ctx context.Context, intent, task string) (string, error) {
	return d.TaskExecutor.Execute(ctx, session.TaskRequest{IntentVerb: intent, Task: task})
}

// The real manager delegates through the JIT executor to the local read tool.
func TestE2E_ShardManager_JITExecutor_DelegatedResultBoundary(t *testing.T) {
	t.Run("missing delegation backend", func(t *testing.T) {
		sm := shards.NewShardManager()
		t.Cleanup(sm.StopAll)
		id, err := sm.SpawnAsyncWithContext(t.Context(), "researcher", "Read the fixture", nil)
		if id != "" || err == nil || !strings.Contains(err.Error(), "no task delegator wired") || sm.GetActiveShardCount() != 0 {
			t.Fatalf("unwired delegation admitted a worker: id=%q err=%v active=%d", id, err, sm.GetActiveShardCount())
		}
	})
	t.Run("malformed intent and hollow completion are propagated", func(t *testing.T) {
		env, sm := newDelegatedShardFixture(t, "Claimed completion without a write")
		invalid, err := sm.SpawnWithContext(t.Context(), "not a persona", "Read the fixture", nil)
		if invalid != "" || err == nil || !strings.Contains(err.Error(), "invalid intent verb") {
			t.Fatalf("invalid input reached successful delegation: output=%q err=%v", invalid, err)
		}
		out, err := sm.SpawnWithContext(t.Context(), "coder", "Correct the fixture", nil)
		if out != "" || err == nil || !strings.Contains(err.Error(), "hollow success blocked") ||
			sm.GetActiveShardCount() != 0 || env.MockLLM.idx == 0 {
			t.Fatalf("hollow report did not reach the real caller: output=%q err=%v active=%d", out, err, sm.GetActiveShardCount())
		}
	})
	t.Run("local read receipt and result are correlated", func(t *testing.T) {
		env, sm := newDelegatedShardFixture(t)
		observed := make(chan string, 1)
		env.MockLLM.observeResults = func(history []types.Message) {
			for _, msg := range history {
				for _, result := range msg.ToolResults {
					if result.ToolUseID == "shard-fixture-read" && !result.IsError {
						select {
						case observed <- result.Content:
						default:
						}
					}
				}
			}
		}
		env.MockLLM.scriptToolTurns(&types.LLMToolResponse{ToolCalls: []types.ToolCall{{
			ID: "shard-fixture-read", Name: "read_file", Input: map[string]any{"path": "notes.txt"},
		}}}, &types.LLMToolResponse{Text: "Fixture read completed."})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		id, err := sm.SpawnAsyncWithContext(ctx, "researcher", "Read notes.txt", nil)
		if err != nil {
			t.Fatal(err)
		}
		result := waitDelegatedShardResult(t, ctx, sm, id)
		if result.Error != nil || result.ShardID != id || result.Outcome != "/unverified" || !strings.Contains(result.Result, "Fixture read completed.") {
			t.Fatalf("unexpected delegated read result: %+v", result)
		}
		select {
		case content := <-observed:
			if !strings.Contains(content, "fixture for notes.txt") {
				t.Fatalf("model received unexpected file contents: %q", content)
			}
		default:
			t.Fatal("model never received the actual local read")
		}
		if _, again := sm.GetResult(id); again || sm.GetActiveShardCount() != 0 {
			t.Fatal("completed worker or consumed result stayed active")
		}
	})
	t.Run("cancel admitted worker and observe its terminal error", func(t *testing.T) {
		env, sm := newDelegatedShardFixture(t)
		env.MockLLM.blockCh = make(chan struct{})
		env.MockLLM.enteredModel = make(chan struct{}, 1)
		env.MockLLM.modelStopped = make(chan error, 1)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		owned, cancelOwned := context.WithCancel(ctx)
		defer cancelOwned()
		id, err := sm.SpawnAsyncWithContext(owned, "researcher", "Read the fixture", nil)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-env.MockLLM.enteredModel:
		case <-ctx.Done():
			t.Fatal("worker did not enter the model")
		}
		cancelOwned()
		result := waitDelegatedShardResult(t, ctx, sm, id)
		if result.Outcome != "/failed" || !errors.Is(result.Error, context.Canceled) || sm.GetActiveShardCount() != 0 {
			t.Fatalf("canceled worker has the wrong terminal state: %+v active=%d", result, sm.GetActiveShardCount())
		}
		select {
		case err := <-env.MockLLM.modelStopped:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("model stopped with %v", err)
			}
		case <-ctx.Done():
			t.Fatal("model did not observe cancellation")
		}
	})
}

func newDelegatedShardFixture(t *testing.T, responses ...string) (*realTestEnv, *shards.ShardManager) {
	t.Helper()
	env := setupRealIntegrationEnv(t, responses...)
	sm := shards.NewShardManager()
	sm.SetTaskDelegator(delegatedExecutor{env.Executor})
	t.Cleanup(sm.StopAll)
	return env, sm
}

func waitDelegatedShardResult(t *testing.T, ctx context.Context, sm *shards.ShardManager, id string) types.ShardResult {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if result, ok := sm.GetResult(id); ok {
			return result
		}
		select {
		case <-ctx.Done():
			t.Fatalf("shard %q did not reach a terminal result: %v", id, ctx.Err())
		case <-tick.C:
		}
	}
}

func TestE2E_ShardManager_JITExecutor_TemporalFailure_SlowLLM(t *testing.T) {
	t.Parallel()
	env := setupRealIntegrationEnv(t)
	env.MockLLM.blockCh = make(chan struct{})
	env.MockLLM.enteredModel = make(chan struct{}, 1)
	env.MockLLM.modelStopped = make(chan error, 1)
	sm := shards.NewShardManager()
	sm.SetTaskDelegator(delegatedExecutor{env.Executor})
	t.Cleanup(sm.StopAll)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := sm.SpawnWithContext(ctx, "coder", "Inspect the fixture", nil)
		done <- err
	}()
	select {
	case <-env.MockLLM.enteredModel:
	case err := <-done:
		t.Fatalf("delegation returned before the model was called: %v", err)
	case <-ctx.Done():
		t.Fatal("the delegated executor never reached the model")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("manager returned %v after the deadline", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("slow delegation did not return")
	}
	select {
	case err := <-env.MockLLM.modelStopped:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("model stopped with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("model did not observe the deadline")
	}
}

// A real read receipt reaches each isolated child before either can finish.
// Canceling one caller must release that child while its peer remains live.
func TestE2E_ShardManager_JITExecutor_PartialPipelineFailure_Extended(t *testing.T) {
	t.Parallel()
	env, sm := newDelegatedShardFixture(t)
	sm.SetParentKernel(env.kernel)
	t.Cleanup(env.Spawner.StopAll)

	const (
		firstTask        = "Read notes.txt for the alpha witness"
		secondTask       = "Read docs.md for the beta witness"
		recoveryTask     = "Read store.go for the recovery witness"
		firstID          = "delegated-read-alpha"
		secondID         = "delegated-read-beta"
		recoveryID       = "delegated-read-recovery"
		secondResponse   = "Beta fixture read completed."
		recoveryResponse = "Recovery fixture read completed."
	)
	type readKey struct{}
	firstEntered := make(chan delegatedToolHistory, 1)
	secondEntered := make(chan delegatedToolHistory, 1)
	recoveryEntered := make(chan delegatedToolHistory, 1)
	firstStopped := make(chan error, 1)
	finishSecond := make(chan struct{})
	entered := map[string]chan delegatedToolHistory{firstID: firstEntered, secondID: secondEntered, recoveryID: recoveryEntered}
	env.MockLLM.beforeToolResults = func(ctx context.Context, history []types.Message) error {
		var current delegatedToolHistory
		for _, message := range history {
			current.prompt += message.Text
			current.receipts = append(current.receipts, message.ToolResults...)
		}
		if len(current.receipts) == 0 {
			return nil
		}
		id, _ := ctx.Value(readKey{}).(string)
		ch := entered[id]
		if ch == nil {
			return errors.New("fixture lost its caller correlation")
		}
		select {
		case ch <- current:
		case <-ctx.Done():
			return ctx.Err()
		}
		switch id {
		case firstID:
			<-ctx.Done()
			firstStopped <- ctx.Err()
			return ctx.Err()
		case secondID:
			select {
			case <-finishSecond:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	read := func(id, path string) *types.LLMToolResponse {
		return &types.LLMToolResponse{ToolCalls: []types.ToolCall{{
			ID: id, Name: "read_file", Input: map[string]any{"path": path},
		}}}
	}
	env.MockLLM.scriptToolTurns(
		read(firstID, "notes.txt"),
		read(secondID, "docs.md"), &types.LLMToolResponse{Text: secondResponse},
		read(recoveryID, "store.go"), &types.LLMToolResponse{Text: recoveryResponse},
	)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first, cancelFirst := context.WithCancel(context.WithValue(ctx, readKey{}, firstID))
	defer cancelFirst()
	alpha, err := sm.SpawnAsyncWithContext(first, "researcher", firstTask, nil)
	require.NoError(t, err)
	requireDelegatedRead(t, waitForDelegatedValue(t, ctx, firstEntered, "alpha read receipt"), firstID, firstTask, "notes.txt", secondTask)
	active := env.Spawner.ListActive()
	require.Len(t, active, 1)
	alphaChild := active[0]
	requireActiveDelegations(t, env, sm, alpha)

	beta, err := sm.SpawnAsyncWithContext(context.WithValue(ctx, readKey{}, secondID), "researcher", secondTask, nil)
	require.NoError(t, err)
	requireDelegatedRead(t, waitForDelegatedValue(t, ctx, secondEntered, "beta read receipt"), secondID, secondTask, "docs.md", firstTask)
	require.NotEqual(t, alpha, beta)
	requireActiveDelegations(t, env, sm, alpha, beta)
	active = env.Spawner.ListActive()
	require.Len(t, active, 2)
	betaChild := active[0]
	if betaChild == alphaChild {
		betaChild = active[1]
	}
	require.NotEqual(t, alphaChild.GetID(), betaChild.GetID())

	cancelFirst()
	stopped := waitForDelegatedValue(t, ctx, firstStopped, "alpha provider cancellation")
	require.ErrorIs(t, stopped, context.Canceled)
	cancelled := waitDelegatedShardResult(t, ctx, sm, alpha)
	require.Equal(t, alpha, cancelled.ShardID)
	require.Equal(t, types.MangleAtom("/failed"), cancelled.Outcome)
	require.ErrorIs(t, cancelled.Error, context.Canceled)
	require.Empty(t, cancelled.Result)
	cancelWaitForRemoval(t, env.Spawner, alphaChild.GetID())
	require.Equal(t, []*session.SubAgent{betaChild}, env.Spawner.ListActive())
	require.Equal(t, 1, sm.GetActiveShardCount())
	_, early := sm.GetResult(beta)
	require.False(t, early, "the peer must remain active until its own release")

	close(finishSecond)
	succeeded := waitDelegatedShardResult(t, ctx, sm, beta)
	require.Equal(t, beta, succeeded.ShardID)
	require.NoError(t, succeeded.Error)
	require.Equal(t, types.MangleAtom("/unverified"), succeeded.Outcome)
	require.Contains(t, succeeded.Result, secondResponse)
	cancelWaitForRemoval(t, env.Spawner, betaChild.GetID())
	require.Empty(t, env.Spawner.ListActive())
	require.Zero(t, sm.GetActiveShardCount())

	recovery, err := sm.SpawnAsyncWithContext(context.WithValue(ctx, readKey{}, recoveryID), "researcher", recoveryTask, nil)
	require.NoError(t, err)
	require.NotContains(t, []string{alpha, beta}, recovery)
	requireDelegatedRead(t, waitForDelegatedValue(t, ctx, recoveryEntered, "recovery read receipt"), recoveryID, recoveryTask, "store.go", firstTask, secondTask)
	recovered := waitDelegatedShardResult(t, ctx, sm, recovery)
	require.Equal(t, recovery, recovered.ShardID)
	require.NoError(t, recovered.Error)
	require.Equal(t, types.MangleAtom("/unverified"), recovered.Outcome)
	require.Contains(t, recovered.Result, recoveryResponse)
	require.Empty(t, env.Spawner.GetMetrics())
	for _, id := range []string{alpha, beta, recovery} {
		_, exists := sm.GetResult(id)
		require.False(t, exists, "result %s was already consumed", id)
	}
	// Normal completion records results before it retracts the active facts.
	sm.StopAll()
	requireActiveDelegations(t, env, sm)
}

type delegatedToolHistory struct {
	prompt   string
	receipts []types.ToolResult
}

func requireDelegatedRead(t *testing.T, history delegatedToolHistory, id, task, file string, peerTasks ...string) {
	t.Helper()
	require.Contains(t, history.prompt, task)
	for _, peerTask := range peerTasks {
		require.NotContains(t, history.prompt, peerTask)
	}
	require.Len(t, history.receipts, 1)
	receipt := history.receipts[0]
	require.Equal(t, id, receipt.ToolUseID)
	require.False(t, receipt.IsError, receipt.Content)
	require.Contains(t, receipt.Content, "fixture for "+file)
}

func requireActiveDelegations(t *testing.T, env *realTestEnv, sm *shards.ShardManager, ids ...string) {
	t.Helper()
	facts, err := env.kernel.Query("active_shard")
	require.NoError(t, err)
	var factIDs []string
	for _, fact := range facts {
		require.Len(t, fact.Args, 2)
		require.Equal(t, "/researcher", types.ExtractString(fact.Args[1]))
		factIDs = append(factIDs, types.ExtractString(fact.Args[0]))
	}
	require.ElementsMatch(t, ids, factIDs)
	require.Equal(t, len(ids), sm.GetActiveShardCount())
}

func waitForDelegatedValue[T any](t *testing.T, ctx context.Context, ch <-chan T, description string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-ctx.Done():
		t.Fatalf("did not observe %s: %v", description, ctx.Err())
		var zero T
		return zero
	}
}

type delegationFault func(context.Context, string, string) (string, error)

func (f delegationFault) Execute(ctx context.Context, intent, task string) (string, error) {
	return f(ctx, intent, task)
}

func TestE2E_ShardManager_DelegatorPanicRetractsActiveFact(t *testing.T) {
	t.Parallel()
	env, sm := newDelegatedShardFixture(t)
	sm.SetParentKernel(env.kernel)
	entered, fail := make(chan struct{}), make(chan struct{})
	const failure = "injected read-only delegation panic"
	sm.SetTaskDelegator(delegationFault(func(ctx context.Context, _, _ string) (string, error) {
		close(entered)
		select {
		case <-fail:
			panic(failure)
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	id, err := sm.SpawnAsyncWithContext(ctx, "researcher", "Read the fixture", nil)
	require.NoError(t, err)
	waitForDelegatedValue(t, ctx, entered, "fault injection boundary")
	requireActiveDelegations(t, env, sm, id)

	close(fail)
	result := waitDelegatedShardResult(t, ctx, sm, id)
	require.Equal(t, id, result.ShardID)
	require.Equal(t, types.MangleAtom("/failed"), result.Outcome)
	require.ErrorContains(t, result.Error, failure)
	require.Empty(t, result.Result)
	sm.StopAll()
	requireActiveDelegations(t, env, sm)
	_, retained := sm.GetResult(id)
	require.False(t, retained)
}
