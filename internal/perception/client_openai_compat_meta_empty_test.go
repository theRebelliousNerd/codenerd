package perception

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"codenerd/internal/types"
)

// Check the provider-facing body for both attempts, including the model and
// effort selected by a shard override.
func TestMetaEmptyRetryPreservesEffectiveMax(t *testing.T) {
	for _, surface := range []string{"/chat/completions", "/responses"} {
		for _, source := range []string{"slot", "shard"} {
			t.Run(surface+"/"+source, func(t *testing.T) {
				const model = "muse-ember-1.1"
				var calls atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body struct {
						Model     string
						Effort    string `json:"reasoning_effort"`
						Reasoning struct{ Effort string }
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					effort := body.Effort
					if surface == "/responses" {
						effort = body.Reasoning.Effort
					}
					if r.URL.Path != surface || body.Model != model || effort != "max" {
						t.Errorf("received %s model=%q effort=%q", r.URL.Path, body.Model, effort)
					}
					n := calls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					if surface == "/responses" {
						if n == 1 {
							io.WriteString(w, `{"status":"completed","output":[],"usage":{"output_tokens":10}}`)
						} else {
							io.WriteString(w, metaResponsesOK)
						}
					} else if n == 1 {
						io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"stop"}],"usage":{"completion_tokens":10}}`)
					} else {
						io.WriteString(w, metaChatOK)
					}
				}))
				defer srv.Close()
				cfg := DefaultOpenAICompatConfig(ProviderMeta, "test")
				cfg.BaseURL, cfg.Model, cfg.ReasoningEffort = srv.URL, model, "max"
				ctx := context.Background()
				if source == "shard" {
					cfg.Model, cfg.ReasoningEffort = metaContributorModel, "high"
					ctx = types.WithReasoningEffort(types.WithModelName(ctx, model), "max")
				}
				c, err := NewOpenAICompatClient(cfg)
				if err != nil {
					t.Fatal(err)
				}
				c.SetEnableWebSearch(surface == "/responses")
				out, err := c.Complete(ctx, "recover")
				if err != nil || out == "" || calls.Load() != 2 {
					t.Fatalf("received %q after %d calls: %v", out, calls.Load(), err)
				}
			})
		}
	}
}

// Meta returns no reasoning text on the chat surface, so a turn spent on
// thinking looks like: content empty, finish_reason "stop", reasoning absent,
// completion tokens billed. Measured 2026-09-17 21:20 on the coder step
// planner: output_tokens 2177 and then 2668, both empty, ~40 s, no recovery.
// The client must retry once asking for minimal reasoning.
func TestCompleteWithSystem_Meta_RetriesWithMinimalReasoningWhenTokensBoughtNothing(t *testing.T) {
	var calls int32
	var secondEffort string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		var body OpenAIRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"stop"}],"usage":{"completion_tokens":2177}}`))
			return
		}
		secondEffort = body.ReasoningEffort
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"STEP a.go :: do it"},"finish_reason":"stop"}],"usage":{"completion_tokens":12}}`))
	}))
	defer srv.Close()

	c := newCompatClientAt(t, ProviderMeta, srv.URL)
	got, err := c.CompleteWithSystem(context.Background(), "sys", "user")
	if err != nil {
		t.Fatalf("CompleteWithSystem returned an error instead of recovering: %v", err)
	}
	if got != "STEP a.go :: do it" {
		t.Errorf("got %q; want the recovered answer", got)
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Errorf("expected exactly 2 calls (original + one retry), got %d", n)
	}
	if secondEffort != "minimal" {
		t.Errorf("the retry asked for reasoning_effort %q; want minimal, otherwise it replays the request that produced nothing", secondEffort)
	}
}

// The retry is bounded: a Meta reply that is empty twice yields the original
// diagnostic after exactly two calls.
func TestCompleteWithSystem_Meta_EmptyRetryIsBounded(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"stop"}],"usage":{"completion_tokens":2668}}`))
	}))
	defer srv.Close()

	c := newCompatClientAt(t, ProviderMeta, srv.URL)
	if _, err := c.CompleteWithSystem(context.Background(), "sys", "user"); err == nil {
		t.Fatal("expected an error when both attempts come back empty")
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Errorf("expected exactly 2 calls, got %d", n)
	}
}
