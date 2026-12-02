package chat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/core/kerneltest"
	"codenerd/internal/mangle"
)

type whyTraceKernel struct {
	chatKernel
	queries []string
	err     error
}

func (k *whyTraceKernel) TraceQuery(ctx context.Context, query string) (*mangle.DerivationTrace, error) {
	k.queries = append(k.queries, query)
	if k.err != nil {
		return nil, k.err
	}
	if k.chatKernel == nil {
		return &mangle.DerivationTrace{Query: query}, nil
	}
	return k.chatKernel.TraceQuery(ctx, query)
}

func runWhyCommand(t *testing.T, m Model, input string) (Model, traceUpdateMsg) {
	t.Helper()
	next, cmd := m.handleCommand(input)
	loading := next.(Model)
	if !loading.isLoading || loading.statusMessage != whyTraceStatus {
		t.Fatalf("%s did not enter the tracing state", input)
	}
	result := runBatchFor[traceUpdateMsg](t, cmd)
	next, _ = loading.Update(result)
	done := next.(Model)
	if done.isLoading || done.statusMessage != "" {
		t.Fatalf("%s left tracing active after completion: %v, %q", input, done.isLoading, done.statusMessage)
	}
	return done, result
}

func TestWhyCommandPreservesExactPatternAndCompletes(t *testing.T) {
	k := kerneltest.WithWorkspace(t, t.TempDir())
	k.AppendPolicy(`
Decl why_probe_input(Text) bound [/string].
Decl why_probe_result(Text) bound [/string].
why_probe_result(Text) :- why_probe_input(Text).
`)
	if err := k.Evaluate(); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"two  words", "two words"} {
		if err := k.Assert(core.Fact{Predicate: "why_probe_input", Args: []any{value}}); err != nil {
			t.Fatal(err)
		}
	}
	backend := &whyTraceKernel{chatKernel: k}
	m := NewTestModel(func(m *Model) { m.kernel = backend })
	t.Cleanup(m.shutdownCancel)

	const exact = `why_probe_result("two  words")`
	m, result := runWhyCommand(t, m, `/why `+exact)
	if result.Err != nil || result.Trace == nil || len(result.Trace.RootNodes) != 1 {
		t.Fatalf("expected one real derivation: %+v", result)
	}
	root := result.Trace.RootNodes[0]
	if root.FactText != exact+"." || root.Source != mangle.SourceIDB || len(root.Children) != 1 || root.Children[0].Source != mangle.SourceEDB {
		t.Fatalf("trace did not record the exact rule and premise: %+v", root)
	}
	if got := lastAssistant(m); !strings.Contains(got, `why_probe_input("two  words").`) || strings.Contains(got, `why_probe_input("two words").`) {
		t.Fatalf("chat did not display the exact support:\n%s", got)
	}

	const empty = `why_probe_result("missing")`
	m, _ = runWhyCommand(t, m, `/why `+empty)
	if got := lastAssistant(m); !strings.Contains(got, "No derivation found") {
		t.Fatalf("successful empty trace: %q", got)
	}
	for _, malformed := range []string{`why_probe_result(?a)`, `why_probe_result("two words") trailing`} {
		m, _ = runWhyCommand(t, m, `/why `+malformed)
		if got := lastAssistant(m); !strings.Contains(got, "invalid query pattern") {
			t.Fatalf("malformed pattern %q: %q", malformed, got)
		}
	}
	if want := []string{exact, empty}; !slices.Equal(backend.queries, want) {
		t.Fatalf("backend queries = %q, want %q", backend.queries, want)
	}
}

func TestWhyCommandReportsKernelFailureWithoutRetry(t *testing.T) {
	backend := &whyTraceKernel{err: errors.New("trace backend unavailable")}
	m := NewTestModel(func(m *Model) { m.kernel = backend })
	t.Cleanup(m.shutdownCancel)
	m, _ = runWhyCommand(t, m, "/why next_action")
	if got := lastAssistant(m); !strings.Contains(got, "trace backend unavailable") {
		t.Fatalf("backend failure: %q", got)
	}
	if !slices.Equal(backend.queries, []string{"next_action"}) {
		t.Fatalf("backend queries: %q", backend.queries)
	}
	m.kernel = nil
	m, _ = runWhyCommand(t, m, "/why next_action")
	if got := lastAssistant(m); !strings.Contains(got, "kernel not available") {
		t.Fatalf("absent backend failure: %q", got)
	}
}

func TestPaneTraceFallbackDoesNotRepeatQueriesOrFinishChatWork(t *testing.T) {
	backend := &whyTraceKernel{}
	m := NewTestModel(func(m *Model) { m.kernel = backend })
	t.Cleanup(m.shutdownCancel)
	m.isLoading = true
	m.statusMessage = "Working"
	result := runBatchFor[traceUpdateMsg](t, m.fetchTrace(""))
	if result.Err != nil || result.Trace == nil || result.Trace.Query != "user_intent" {
		t.Fatalf("pane should retain the first empty trace: %+v", result)
	}
	want := []string{"user_intent", "next_action", "file_topology", "context_atom", "activation"}
	if !slices.Equal(backend.queries, want) {
		t.Fatalf("pane queries = %q, want %q", backend.queries, want)
	}
	next, _ := m.Update(result)
	if state := next.(Model); !state.isLoading || state.statusMessage != "Working" {
		t.Fatalf("pane completion interrupted chat work: %v, %q", state.isLoading, state.statusMessage)
	}
}
