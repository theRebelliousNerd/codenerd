package main

import (
	"codenerd/internal/usage"
	"context"
	"strings"
	"sync"
	"testing"

	"codenerd/internal/types"
)

// The comparison harness caps LLM spend per mode at maxCalls. The bound must
// fail closed: once exhausted, no method may reach the inner client, and the
// streaming variant must surface the budget error on its error channel
// instead of hanging the consumer.

type stubLLMClient struct {
	calls int
}

func (s *stubLLMClient) Complete(ctx context.Context, prompt string) (string, error) {
	s.calls++
	return "ok", nil
}

func (s *stubLLMClient) CompleteWithSystem(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	s.calls++
	return "ok", nil
}

func (s *stubLLMClient) CompleteWithStreaming(ctx context.Context, systemPrompt, userPrompt string, enableThinking bool) (<-chan string, <-chan types.StreamResult) {
	s.calls++
	return types.StreamWhole(ctx, func(context.Context) (string, []string, error) {
		text, err := func() (string, error) { return "", nil }()
		return text, nil, err
	})
}

func (s *stubLLMClient) CompleteWithTools(ctx context.Context, systemPrompt, userPrompt string, tools []types.ToolDefinition) (*types.LLMToolResponse, error) {
	s.calls++
	return &types.LLMToolResponse{}, nil
}

func TestBoundedClient_BudgetExhausted_FailsClosed(t *testing.T) {
	inner := &stubLLMClient{}
	c := &boundedClient{LLMClient: inner}
	ctx := context.Background()

	for i := 0; i < maxCalls; i++ {
		if _, err := c.Complete(ctx, "p"); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	if inner.calls != maxCalls {
		t.Fatalf("inner calls = %d, want %d", inner.calls, maxCalls)
	}
	if _, err := c.Complete(ctx, "p"); err == nil || !strings.Contains(err.Error(), "budget exhausted") {
		t.Errorf("call %d err = %v, want budget exhaustion", maxCalls+1, err)
	}
	if _, err := c.CompleteWithSystem(ctx, "s", "p"); err == nil {
		t.Error("CompleteWithSystem after exhaustion must fail")
	}
	if _, err := c.CompleteWithTools(ctx, "s", "p", nil); err == nil {
		t.Error("CompleteWithTools after exhaustion must fail")
	}
	if inner.calls != maxCalls {
		t.Errorf("inner calls = %d after exhaustion, want %d (no passthrough)", inner.calls, maxCalls)
	}
}

func TestBoundedClient_StreamingExhausted_SurfacesError(t *testing.T) {
	inner := &stubLLMClient{}
	c := &boundedClient{LLMClient: inner}
	ctx := context.Background()
	for i := 0; i < maxCalls; i++ {
		chunks, done := c.CompleteWithStreaming(ctx, "s", "p", false)
		if _, res := types.CollectStream(ctx, chunks, done, nil); res.Err != nil {
			t.Fatalf("call %d: %v", i+1, res.Err)
		}
	}
	chunks, done := c.CompleteWithStreaming(ctx, "s", "p", false)
	text, res := types.CollectStream(ctx, chunks, done, nil)
	if text != "" {
		t.Error("exhausted stream must yield no chunks")
	}
	sawErr := res.Err != nil
	if sawErr && !strings.Contains(res.Err.Error(), "budget exhausted") {
		t.Errorf("stream err = %v, want budget exhaustion", res.Err)
	}
	if !sawErr {
		t.Error("exhausted stream must deliver an error, not hang callers on a silent channel")
	}
}

func TestBoundedClient_Unwrap_ReachesInner(t *testing.T) {
	inner := &stubLLMClient{}
	c := &boundedClient{LLMClient: inner}
	if c.Unwrap() != types.LLMClient(inner) {
		t.Error("Unwrap must expose the wrapped client for broker chain walks")
	}
}

func TestComparisonSpendCountsOnlyAdmittedCallsAndObservedRunUsage(t *testing.T) {
	c := &boundedClient{LLMClient: &stubLLMClient{}}
	if _, err := c.CompleteWithToolResults(context.Background(), "", nil, nil); err == nil || c.calls.Load() != 0 {
		t.Fatal("unsupported native operation was counted as a model call")
	}
	var wg sync.WaitGroup
	for range 4 * maxCalls {
		wg.Go(func() { _, _ = c.admit(context.Background()) })
	}
	wg.Wait()
	if c.calls.Load() != maxCalls {
		t.Fatalf("reported %d calls, budget %d", c.calls.Load(), maxCalls)
	}

	other := &boundedClient{}
	ctx, err := other.admit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	meter := &other.meter
	item := usage.Report{Usage: types.UsageMetadata{InputTokens: 4, OutputTokens: 2}}
	usage.RecordFromContext(context.Background(), item)
	usage.RecordFromContext(ctx, item)
	r := comparison{LLMCalls: 1}
	meter.snapshot(&r)
	if r.Tokens.Total != 6 || r.UsageReports != 1 || r.UsageIncomplete {
		t.Fatalf("isolated report: %+v", r)
	}
	// Two receipts from a retried call cannot account for a different call.
	if _, err := other.admit(context.Background()); err != nil {
		t.Fatal(err)
	}
	usage.RecordFromContext(ctx, item)
	r.LLMCalls = other.calls.Load()
	meter.snapshot(&r)
	if !r.UsageIncomplete || r.UsageReports != 2 || r.Tokens.Total != 12 {
		t.Fatalf("a call with missing usage was hidden: %+v", r)
	}
	r.LLMCalls = 1
	usage.NoteUnknownUsage(ctx)
	meter.snapshot(&r)
	if !r.UsageIncomplete || r.Tokens.Total != 12 {
		t.Fatalf("missing usage invalidated known counts: %+v", r)
	}
}
