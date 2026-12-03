package core

import (
	"context"
	"math"
	"strings"
	"testing"

	"codenerd/internal/observation"
	"codenerd/internal/tools"
)

// A model holding a subagent handle reaches for the one recall verb, and it is
// answered with the transcript. It used to be told "no archived observation
// has id obs:sa:..." (campaign 7b853890, 2026-09-22), with no working-context
// recall even consulted for the handle's kind.
func TestRecallContext_RedeemsASubagentHandle(t *testing.T) {
	handle, buried := seedRetainedReturn(t)

	// No working-context recall in the context: a retained handle does not
	// need one.
	out, err := RecallContextTool().Execute(context.Background(), map[string]any{"id": handle})
	if err != nil {
		t.Fatalf("recall_context(%s): %v", handle, err)
	}
	if !strings.Contains(out, buried) {
		t.Fatalf("recall_context did not return the retained transcript; got:\n%s", out)
	}
}

// An observation id still needs the working context, and says so when it is
// absent: the handle routing takes only the handle kinds.
func TestRecallContext_AnObservationIDStillNeedsTheWorkingContext(t *testing.T) {
	_, err := RecallContextTool().Execute(context.Background(), map[string]any{"id": "obs-123"})
	if err == nil || !strings.Contains(err.Error(), "working context recall unavailable") {
		t.Fatalf("err = %v, want the working-context error", err)
	}
}

func TestRecallContext_RedeemsAWithheldKnowledgeHandle(t *testing.T) {
	const text = "the withheld row"
	handle := observation.SharedKnowledge().Retain(text)
	if !strings.HasPrefix(handle, "obs:kn:") {
		t.Fatalf("withheld knowledge handle = %q", handle)
	}
	out, err := RecallContextTool().Execute(t.Context(), map[string]any{"id": handle})
	if err != nil || out != text {
		t.Fatalf("recall_context(%q) = %q, %v", handle, out, err)
	}
}

func TestRegisteredRetainedPagesRejectInvalidBounds(t *testing.T) {
	registry := tools.NewRegistry()
	if err := RegisterAll(registry); err != nil {
		t.Fatal(err)
	}
	root, _ := seedCodeWorkspace(t)
	ctx := wsCtx(root)
	found, err := registry.Execute(ctx, "search_code", map[string]any{"pattern": "Encode"})
	if err != nil {
		t.Fatal(err)
	}
	searchHandle := handleFrom(t, found.Result)
	knowledgeHandle := observation.SharedKnowledge().Retain("first retained line\nsecond retained line")
	if knowledgeHandle == "" {
		t.Fatal("withheld knowledge was not retained")
	}

	subagentHandle, firstSubagentLine := seedRetainedReturn(t)

	for _, route := range []struct {
		name, verb, idKey, handle, limitKey, retainedText string
	}{
		{"search expand", "search_expand", "handle", searchHandle, "max_lines", "total := Encode(1)"},
		{"recall search", "recall_context", "id", searchHandle, "limit", "total := Encode(1)"},
		{"recall knowledge", "recall_context", "id", knowledgeHandle, "limit", "second retained line"},
		{"subagent expand", "subagent_expand", "handle", subagentHandle, "max_lines", "nothing to report here"},
		{"recall subagent", "recall_context", "id", subagentHandle, "limit", "nothing to report here"},
	} {
		t.Run(route.name, func(t *testing.T) {
			out, err := registry.Execute(ctx, route.verb, map[string]any{route.idKey: route.handle})
			if err != nil || out == nil || !strings.Contains(out.Result, route.retainedText) ||
				(route.handle == subagentHandle && !strings.Contains(out.Result, firstSubagentLine)) {
				t.Fatalf("omitted bounds = %#v, %v", out, err)
			}
			out, err = registry.Execute(ctx, route.verb, map[string]any{
				route.idKey: route.handle, "offset": int64(1), route.limitKey: int64(math.MaxInt),
			})
			if err != nil || out == nil || !strings.Contains(out.Result, route.retainedText) {
				t.Fatalf("valid offset and maximum limit = %#v, %v", out, err)
			}
			if route.handle == subagentHandle && strings.Contains(out.Result, firstSubagentLine) {
				t.Fatalf("offset 1 returned the first transcript line: %q", out.Result)
			}
			out, err = registry.Execute(ctx, route.verb, map[string]any{
				route.idKey: route.handle, "offset": int64(math.MaxInt),
			})
			if out != nil && strings.Contains(out.Result, route.retainedText) {
				t.Fatalf("maximum offset returned earlier evidence: %q", out.Result)
			}
			for _, field := range []string{"offset", route.limitKey} {
				for _, invalid := range []any{uint64(math.MaxUint64), 1.5} {
					args := map[string]any{route.idKey: route.handle, field: invalid}
					out, err = registry.Execute(ctx, route.verb, args)
					if err == nil || (out != nil && out.Result != "") {
						t.Errorf("invalid %s=%v fell back to a page: %#v, %v", field, invalid, out, err)
					}
					// Exercise the handler too: the registry rejects fractions
					// before execution, but direct tool calls must also refuse them.
					body, err := registry.Get(route.verb).Execute(ctx, args)
					if err == nil || body != "" {
						t.Errorf("handler invalid %s=%v = %q, %v", field, invalid, body, err)
					}
				}
			}
		})
	}
}
