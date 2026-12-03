package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"codenerd/internal/articulation"
	"codenerd/internal/core"
	"codenerd/internal/perception"
	"codenerd/internal/prompt"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
)

const (
	routingContractInput = "Explain the architecture of the project"
	routingStreamBudget  = 1500 * time.Millisecond
)

// TestE2E_RoutingPerformanceContract enforces the lane budgets for the codeNERD architecture.
// - Spreading Activation < 50ms
// - Transduction < 800ms
// - Total Turnaround to Stream Start < 1500ms
func TestE2E_RoutingPerformanceContract(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping performance contract test in short mode")
	}

	workspace := SetupLiveWorkspace(t)
	kernel, err := core.NewRealKernelWithWorkspace(workspace)
	if err != nil {
		t.Fatalf("Failed to create real kernel: %v", err)
	}

	// 1. Measure Spreading Activation Budget (< 50ms)
	const relatedImporter = "cmd/inventory/main.go"
	const unrelatedImporter = "cmd/stock/main.go"
	// Only the changed unit should spread activation to its importer.
	if err := kernel.AssertBatch([]core.Fact{
		{Predicate: "modified", Args: []any{"inventory/items.go"}},
		{Predicate: "file_unit", Args: []any{"inventory/items.go", "example.com/routing/inventory"}},
		{Predicate: "import_unit", Args: []any{relatedImporter, "example.com/routing/inventory"}},
		{Predicate: "file_unit", Args: []any{"stock/locations.go", "example.com/routing/stock"}},
		{Predicate: "import_unit", Args: []any{unrelatedImporter, "example.com/routing/stock"}},
	}); err != nil {
		t.Fatalf("Seed spreading activation: %v", err)
	}
	// The first read evaluates the pending input facts through the production policy.
	startActivation := time.Now()
	results, err := kernel.Query("context_atom")
	activationDuration := time.Since(startActivation)
	if err != nil {
		t.Fatalf("Query context_atom failed: %v", err)
	}
	t.Logf("Spreading Activation took: %v (derived %d context atoms)", activationDuration, len(results))
	if activationDuration > 50*time.Millisecond {
		t.Errorf("PERFORMANCE CONTRACT VIOLATION: Spreading Activation took %v (Budget: < 50ms)", activationDuration)
	}
	if !hasRoutingContextAtom(results, relatedImporter) {
		t.Errorf("Missing context atom for %q, which imports the modified unit", relatedImporter)
	}
	if hasRoutingContextAtom(results, unrelatedImporter) {
		t.Errorf("Unexpected context atom for %q, whose imported unit was unmodified", unrelatedImporter)
	}

	// 2. Measure Transduction Budget (< 800ms)
	mockClient := NewMockLLMClient()
	// The classification envelope perception reads today. The retired
	// control_packet shape this fixture carried was never a classification: it
	// only appeared to work because an answer with no routing fields decoded as
	// a default /explain.
	mockClient.SetDefaultResponse(`{
		"understanding": {
			"primary_intent": "explain",
			"semantic_type": "definition",
			"action_type": "explain",
			"domain": "architecture",
			"scope": {"level": "codebase", "target": "architecture"},
			"confidence": 0.95,
			"signals": {"is_question": true}
		},
		"surface_response": "I will explain the code structure."
	}`)

	tr, compiler := newRoutingContractTransducer(t, mockClient)

	startTransduction := time.Now()
	ctx := context.Background()
	intent, err := tr.ParseIntent(ctx, routingContractInput)
	transductionDuration := time.Since(startTransduction)
	if err != nil {
		t.Fatalf("Transduction parsing intent failed: %v", err)
	}
	if !isAdmittedExplain(intent) {
		t.Fatalf("Transduction returned verb=%q disposition=%q, want admitted /explain", intent.Verb, intent.Outcome.Disposition)
	}
	assertColdRoutingPrompt(t, compiler, mockClient)
	t.Logf("Transduction took: %v (verb parsed: %s, disposition: %s)", transductionDuration, intent.Verb, intent.Outcome.Disposition)
	if transductionDuration > 800*time.Millisecond {
		t.Errorf("PERFORMANCE CONTRACT VIOLATION: Transduction took %v (Budget: < 800ms)", transductionDuration)
	}

	// 3. Measure Total Turnaround to Stream Start Budget (< 1500ms)
	m := NewTestModel(WithSize(100, 50))
	m.kernel = kernel
	m.workspace = workspace
	m.client = mockClient
	m.transducer = tr
	m.virtualStore = core.NewVirtualStore(nil)
	defer m.shutdownCancel()

	startTurnaround := time.Now()
	streamCtx, cancel := context.WithDeadline(m.shutdownCtx, startTurnaround.Add(routingStreamBudget))
	defer cancel()
	m.shutdownCtx = streamCtx
	m.textarea.SetValue("Explain the architecture")
	_, cmd := m.handleSubmit()
	err = collectRoutingStreamStart(streamCtx, routingCommandMessages(streamCtx, cmd))
	turnaroundDuration := time.Since(startTurnaround)
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PERFORMANCE CONTRACT VIOLATION: No stream start within %v", routingStreamBudget)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Total turnaround to stream start took: %v", turnaroundDuration)
	if turnaroundDuration > routingStreamBudget {
		t.Errorf("PERFORMANCE CONTRACT VIOLATION: Total turnaround took %v (Budget: < %v)", turnaroundDuration, routingStreamBudget)
	}
}

func hasRoutingContextAtom(rows []core.Fact, file string) bool {
	return slices.ContainsFunc(rows, func(row core.Fact) bool {
		return len(row.Args) == 1 && row.Args[0] == file
	})
}

// routingCommandMessages runs submitted commands in the same concurrent batch
// order Bubble Tea uses. Each command publishes at most one non-batch result.
func routingCommandMessages(ctx context.Context, cmd tea.Cmd) <-chan tea.Msg {
	messages := make(chan tea.Msg)
	var pending sync.WaitGroup
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil || ctx.Err() != nil {
			return
		}
		pending.Go(func() {
			switch msg := cmd().(type) {
			case tea.BatchMsg:
				for _, subCommand := range msg {
					run(subCommand)
				}
			case nil:
			default:
				select {
				case messages <- msg:
				case <-ctx.Done():
				}
			}
		})
	}
	run(cmd)
	go func() {
		pending.Wait()
		close(messages)
	}()
	return messages
}

func collectRoutingStreamStart(ctx context.Context, messages <-chan tea.Msg) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg, ok := <-messages:
			if err := ctx.Err(); err != nil {
				return err
			}
			if !ok {
				return errors.New("submission commands finished without a stream start")
			}
			answer, terminal := msg.(answerMsg)
			if terminal {
				msg = answer.Msg
			}
			switch event := msg.(type) {
			case streamStartMsg:
				return nil
			case error:
				return fmt.Errorf("turn failed before stream start: %w", event)
			case assistantMsg:
				terminal = true
			}
			if terminal {
				return fmt.Errorf("turn ended before stream start with %T", msg)
			}
		}
	}
}

func TestRoutingPerformanceContract_StreamStartCollector(t *testing.T) {
	t.Run("waits through unrelated messages", func(t *testing.T) {
		messages := make(chan tea.Msg, 3)
		messages <- spinner.TickMsg{}
		messages <- tea.WindowSizeMsg{Width: 100, Height: 50}
		messages <- streamStartMsg{}
		close(messages)
		if err := collectRoutingStreamStart(t.Context(), messages); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("reports an error from the turn", func(t *testing.T) {
		cause := errors.New("classification failed")
		messages := make(chan tea.Msg, 1)
		messages <- answerTo(1, errorMsg(cause))
		close(messages)
		if err := collectRoutingStreamStart(t.Context(), messages); !errors.Is(err, cause) {
			t.Fatalf("Want the turn's failure, got %v", err)
		}
	})

	t.Run("requires a stream before commands finish", func(t *testing.T) {
		messages := make(chan tea.Msg, 1)
		messages <- tea.WindowSizeMsg{Width: 100, Height: 50}
		close(messages)
		if err := collectRoutingStreamStart(t.Context(), messages); err == nil {
			t.Fatal("An unrelated message satisfied the stream-start contract")
		}
	})

	t.Run("reports a missed deadline", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		if err := collectRoutingStreamStart(ctx, make(chan tea.Msg)); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Want a stream-start deadline error, got %v", err)
		}
	})
}

func TestRoutingPerformanceContract_RejectsDegradedExplain(t *testing.T) {
	client := NewMockLLMClient()
	client.SetDefaultResponse(`{
		"control_packet": {"intent_classification": {"category": "/query", "verb": "/explain"}},
		"surface_response": "I will explain the code structure."
	}`)
	tr, compiler := newRoutingContractTransducer(t, client)

	intent, err := tr.ParseIntent(context.Background(), routingContractInput)
	if err != nil || intent.Verb != "/explain" || intent.Outcome.Disposition != perception.ClassificationInvalidResponse {
		t.Fatalf("Expected the invalid reply to degrade to /explain with a nil error, got verb=%q disposition=%q error=%v",
			intent.Verb, intent.Outcome.Disposition, err)
	}
	if isAdmittedExplain(intent) {
		t.Fatal("Degraded /explain satisfied the performance contract")
	}
	assertColdRoutingPrompt(t, compiler, client)
}

func isAdmittedExplain(intent perception.Intent) bool {
	return intent.Verb == "/explain" && intent.Outcome.Disposition == perception.ClassificationAdmitted
}

func newRoutingContractTransducer(t *testing.T, client *MockLLMClient) (perception.Transducer, *prompt.JITPromptCompiler) {
	t.Helper()
	// Compile from the shipped perception atoms using the JIT assembler that
	// a booted session wires in factory.go.
	compiler, kernel := newChatTestCompiler(t)
	assembler, err := articulation.NewPromptAssemblerWithJIT(kernel, compiler)
	if err != nil {
		t.Fatalf("NewPromptAssemblerWithJIT: %v", err)
	}
	tr := perception.NewUnderstandingTransducer(client)
	tr.SetPromptAssembler(articulation.NewPromptAssemblerAdapter(assembler))
	return tr, compiler
}

func assertColdRoutingPrompt(t *testing.T, compiler *prompt.JITPromptCompiler, client *MockLLMClient) {
	t.Helper()
	stats := compiler.GetStats()
	if stats.TotalCompilations != 1 || stats.CacheHits != 0 || stats.PreflightReuses != 0 {
		t.Fatalf("Want one cold JIT compilation, got compiles=%d cache hits=%d preflight reuses=%d",
			stats.TotalCompilations, stats.CacheHits, stats.PreflightReuses)
	}
	result := compiler.GetLastResult()
	if result == nil || result.Prompt == "" {
		t.Fatal("JIT compiler did not produce a classification prompt")
	}
	if !slices.ContainsFunc(result.IncludedAtoms, func(atom *prompt.PromptAtom) bool {
		return atom.ID == "system/perception/output_format"
	}) {
		t.Fatal("Compiled prompt is missing the perception output format atom")
	}
	systemPrompts := client.GetSystemPrompts()
	if calls := client.GetCallCount(); calls != 1 || len(systemPrompts) != 1 {
		t.Fatalf("Want one model request with a system prompt, got calls=%d system prompts=%d", calls, len(systemPrompts))
	}
	if systemPrompts[0] != result.Prompt {
		t.Fatal("Model request did not carry the compiled classification prompt")
	}
}
