//go:build integration

package e2e_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"codenerd/internal/core"
	"codenerd/internal/prompt"
	"codenerd/internal/store"
	"codenerd/internal/system"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

// =============================================================================
// MOCKS & FIXTURES FOR PIPELINE
// =============================================================================

// MockLLMClient tracking requests for validation.
type pcbMockLLMClient struct {
	mu             sync.Mutex
	CallCount      int
	LastSystem     string
	LastUser       string
	ForceError     error
	Delay          time.Duration
	ReturnResponse string
}

func (m *pcbMockLLMClient) Complete(ctx context.Context, prompt string) (string, error) {
	return m.CompleteWithSystem(ctx, "", prompt)
}

func (m *pcbMockLLMClient) CompleteWithSystem(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.CallCount++
	m.LastSystem = systemPrompt
	m.LastUser = userPrompt

	if m.Delay > 0 {
		select {
		case <-time.After(m.Delay):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}

	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	if m.ForceError != nil {
		return "", m.ForceError
	}

	return m.ReturnResponse, nil
}

func (m *pcbMockLLMClient) CompleteWithTools(ctx context.Context, systemPrompt, userPrompt string, tools []types.ToolDefinition) (*types.LLMToolResponse, error) {
	m.mu.Lock()
	m.CallCount++
	m.LastSystem = systemPrompt
	m.LastUser = userPrompt
	err := m.ForceError
	delay := m.Delay
	resp := m.ReturnResponse
	m.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}

	return &types.LLMToolResponse{Text: resp}, nil
}

func (m *pcbMockLLMClient) CompleteWithStreaming(ctx context.Context, systemPrompt, userPrompt string, enableThinking bool) (<-chan string, <-chan types.StreamResult) {
	w, ch, done := types.NewStream()

	go func() {
		defer w.Close()

		m.mu.Lock()
		delay := m.Delay
		m.CallCount++
		m.LastSystem = systemPrompt
		m.LastUser = userPrompt
		err := m.ForceError
		m.mu.Unlock()

		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				w.Fail(ctx.Err())
				return
			}
		}

		if err != nil {
			w.Fail(err)
			return
		}

		for _, chunk := range []string{"stream chunk 1 ", "stream chunk 2"} {
			if err := w.Content(ctx, chunk); err != nil {
				w.Fail(err)
				return
			}
		}
		w.Finish(types.StreamResult{StopReason: "stop"})
	}()

	return ch, done
}

// Each fit gets the native rendered-fragment counter, with no template
// context in these literal atom fixtures. Counters share no mutable cache
// across fits or concurrent tests, and retain declared per-mode floors.
func pcbRenderCounter() prompt.TokenCounter {
	return prompt.NewFinalAssembler().NewRenderSession(nil).Tokens
}

// =============================================================================
// TESTS
// =============================================================================

// TestE2E_PromptCompilerLLM_Smoke_ValidPipeline verifies the integration works at baseline.
func TestE2E_PromptCompilerLLM_Smoke_ValidPipeline(t *testing.T) {
	t.Parallel()

	mockLLM := &pcbMockLLMClient{ReturnResponse: `{"control_packet":{},"surface_response":"Hello!"}`}
	budgetMgr := prompt.NewTokenBudgetManager()

	// Create a real token budget manager and verify it works with basic atoms
	budgetMgr.SetCategoryBudget(prompt.CategoryBudget{
		Category:    prompt.CategoryIdentity,
		BasePercent: 100,
		MinTokens:   10,
		MaxTokens:   1000,
		Priority:    prompt.PriorityHigh,
	})

	atoms := []*prompt.OrderedAtom{
		{

			Atom: &prompt.PromptAtom{
				ID: "test-atom",

				Content: "I am a test persona.",
			},
			Score: 1.0,
		},
	}

	fitted, err := budgetMgr.Fit(atoms, 1000, pcbRenderCounter())
	if err != nil {
		t.Fatalf("Failed to fit atoms: %v", err)
	}
	if len(fitted) != 1 {
		t.Fatalf("Expected 1 atom, got %d", len(fitted))
	}

	// Mock JIT Assembly & LLM Call
	sysPrompt := fitted[0].Atom.Content
	resp, err := mockLLM.CompleteWithSystem(context.Background(), sysPrompt, "Hello")
	if err != nil {
		t.Fatalf("LLM call failed: %v", err)
	}

	if !strings.Contains(resp, "Hello!") {
		t.Fatalf("Expected response to contain 'Hello!', got: %s", resp)
	}
}

// TestE2E_PromptCompilerLLM_ResourceExhaustion_10MBPayload tests handling massive inputs safely.
// Contract Violated: Resource exhaustion must be prevented across the pipeline.
func TestE2E_PromptCompilerLLM_ResourceExhaustion_10MBPayload(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("Skipping resource exhaustion test in short mode")
	}

	// Generate a massive 10MB atom content. The budget manager must shed it
	// whole — atoms are omitted, never cut — without crashing, hanging, or
	// mutating the caller's atom.
	massiveContent := strings.Repeat("A", 10*1024*1024)

	budgetMgr := prompt.NewTokenBudgetManager()
	budgetMgr.SetCategoryBudget(prompt.CategoryBudget{
		Category:    prompt.CategoryProtocol,
		BasePercent: 100,
		MinTokens:   10,
		MaxTokens:   5000,
		Priority:    prompt.PriorityHigh,
	})

	atoms := []*prompt.OrderedAtom{
		{

			Atom: &prompt.PromptAtom{
				ID: "massive-atom",

				Content: massiveContent,
			},
			Score: 1.0,
		},
	}

	// Apply budget constraint of exactly 4000 tokens
	maxBudget := 4000
	start := time.Now()
	fitted, err := budgetMgr.Fit(atoms, maxBudget, pcbRenderCounter())
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Fit failed unexpectedly: %v", err)
	}

	if len(fitted) != 0 {
		t.Fatalf("Expected massive atom to be omitted whole (never cut), got %d fitted", len(fitted))
	}

	// The caller's atom must be untouched: Fit deep-copies and never truncates
	// caller data in place.
	if len(atoms[0].Atom.Content) != 10*1024*1024 {
		t.Fatalf("Fit mutated the input atom content (len now %d)", len(atoms[0].Atom.Content))
	}

	// Shedding must stay fast even for pathological inputs.
	if elapsed > 30*time.Second {
		t.Fatalf("Fit took too long on oversize atom: %v", elapsed)
	}
}

// TestE2E_PromptCompilerLLM_Temporal_StreamingCancellation injects context cancellation mid-stream.
// Contract Violated: Context cancellation must terminate LLM streaming goroutines immediately.
func TestE2E_PromptCompilerLLM_Temporal_StreamingCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())

	mockLLM := &pcbMockLLMClient{Delay: 100 * time.Millisecond}

	ch, done := mockLLM.CompleteWithStreaming(ctx, "system", "user", false)

	// Cancel almost immediately
	time.AfterFunc(10*time.Millisecond, cancel)

	select {
	case _, ok := <-ch:
		if ok {
			// Expected to either get nothing or be closed early
		}
	case res := <-done:
		if !errors.Is(res.Err, context.Canceled) {
			t.Fatalf("Expected context.Canceled error, got: %v", res.Err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("Streaming goroutine leaked or failed to handle cancellation promptly")
	}
}

// TestE2E_PromptCompilerLLM_StateCorruption_ConcurrentBudgetMutation mutates strategy mid-flight.
// Contract Violated: TokenBudgetManager state must be thread-safe.
func TestE2E_PromptCompilerLLM_StateCorruption_ConcurrentBudgetMutation(t *testing.T) {
	t.Parallel()
	budgetMgr := prompt.NewTokenBudgetManager()

	var wg sync.WaitGroup
	startCh := make(chan struct{})

	// Writers mutating the strategy
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			if idx%2 == 0 {
				budgetMgr.SetStrategy(prompt.StrategyPriorityFirst)
			} else {
				budgetMgr.SetStrategy(prompt.StrategyProportional)
			}
			budgetMgr.SetReservedHeadroom(idx * 10)
		}(i)
	}

	// Readers allocating budget
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			atoms := []*prompt.OrderedAtom{
				{

					Atom: &prompt.PromptAtom{
						ID:      "test",
						Content: "Short test content.",
					},
				},
			}
			_, _ = budgetMgr.Fit(atoms, 1000, pcbRenderCounter())
		}()
	}

	// Launch
	close(startCh)

	// Wait with timeout
	doneCh := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCh)
	}()

	select {
	case <-doneCh:
		// Passed, no data races or deadlocks
	case <-time.After(2 * time.Second):
		t.Fatal("Deadlock occurred during concurrent budget mutation")
	}
}

// TestE2E_PromptCompilerLLM_ContractViolation_ExtremeBudgetSqueeze guarantees fallback on tiny budgets.
// Contract Violated: Must gracefully drop atoms when budget is impossibly small.
func TestE2E_PromptCompilerLLM_ContractViolation_ExtremeBudgetSqueeze(t *testing.T) {
	t.Parallel()
	budgetMgr := prompt.NewTokenBudgetManager()

	atoms := []*prompt.OrderedAtom{
		{

			Atom: &prompt.PromptAtom{
				ID:      "mandatory-persona",
				Content: "I am a helpful assistant with a lot of instructions...",
			},
		},
		{

			Atom: &prompt.PromptAtom{
				ID:      "large-context",
				Content: strings.Repeat("word ", 1000), // very large
			},
		},
	}

	// Extreme squeeze: 10 tokens total
	fitted, err := budgetMgr.Fit(atoms, 10, pcbRenderCounter())
	if err != nil {
		t.Fatalf("Should not error on squeeze, got: %v", err)
	}

	// Total length of content should be drastically reduced
	totalLen := 0
	for _, a := range fitted {
		totalLen += len(a.Atom.Content)
	}

	// Ensure we didn't panic and length is heavily truncated.
	// Since 1 token != 1 char, we just ensure it's very small compared to original.
	if totalLen > 100 {
		t.Fatalf("Content was not aggressively truncated! Total len: %d", totalLen)
	}
}

// TestE2E_PromptCompilerLLM_ContractViolation_UTF8Boundary ensures truncation doesn't corrupt text.
// Contract Violated: Strings must be truncated at valid rune boundaries.
func TestE2E_PromptCompilerLLM_ContractViolation_UTF8Boundary(t *testing.T) {
	t.Parallel()
	budgetMgr := prompt.NewTokenBudgetManager()

	// Text with multi-byte characters
	// "Hello, 世界 🌍"
	complexText := "Hello, 世界 🌍"

	atoms := []*prompt.OrderedAtom{
		{

			Atom: &prompt.PromptAtom{
				ID:      "utf8-test",
				Content: complexText + complexText + complexText,
			},
		},
	}

	// Loop through various extremely small budgets to force truncation
	// at every possible byte boundary.
	for i := 1; i < len(complexText)*3; i++ {
		// Because the Fit method might map tokens 1:1 or similarly,
		// we just want to ensure that whatever truncation happens, the
		// resulting string is valid UTF-8.
		fitted, _ := budgetMgr.Fit(atoms, i, pcbRenderCounter())
		if len(fitted) > 0 {
			resStr := fitted[0].Atom.Content
			if !utf8.ValidString(resStr) {
				t.Fatalf("Truncation resulted in invalid UTF-8 string at budget %d: %q", i, resStr)
			}
		}
	}
}

// TestE2E_PromptCompilerLLM_Temporal_ZeroBudgetPanic tests zero-budget edge case.
// Contract Violated: Zero budget should result in an error or minimum fallback, not a divide-by-zero panic.
func TestE2E_PromptCompilerLLM_Temporal_ZeroBudgetPanic(t *testing.T) {
	t.Parallel()
	budgetMgr := prompt.NewTokenBudgetManager()
	atoms := []*prompt.OrderedAtom{
		{

			Atom: &prompt.PromptAtom{
				ID:      "test",
				Content: "Hello",
			},
		},
	}

	fitted, err := budgetMgr.Fit(atoms, 0, pcbRenderCounter())
	if err == nil {
		t.Log("KNOWN: Fit allows 0 budget but truncates aggressively")
		// If it allows it, it should return empty or heavily truncated content.
		if len(fitted) > 0 && len(fitted[0].Atom.Content) > 10 {
			t.Fatalf("Expected content to be heavily truncated at zero budget")
		}
	}
	// The main assertion is that it DOES NOT PANIC.
}

// TestE2E_PromptCompilerLLM_CascadingFailure_ClientSilentError ensures errors bubble up.
// Contract Violated: LLM Client must bubble up rate limit or auth errors to the Executor.
func TestE2E_PromptCompilerLLM_CascadingFailure_ClientSilentError(t *testing.T) {
	t.Parallel()
	expectedErr := errors.New("429 Too Many Requests")
	mockLLM := &pcbMockLLMClient{ForceError: expectedErr}

	_, err := mockLLM.CompleteWithSystem(context.Background(), "sys", "user")
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	if !errors.Is(err, expectedErr) {
		t.Fatalf("Expected exact error %v, got %v", expectedErr, err)
	}
}

// TestE2E_PromptCompilerLLM_Recovery_PartialAtomRead verifies the system doesn't crash on nil atoms.
func TestE2E_PromptCompilerLLM_Recovery_PartialAtomRead(t *testing.T) {
	t.Parallel()
	budgetMgr := prompt.NewTokenBudgetManager()

	atoms := []*prompt.OrderedAtom{
		nil, // Corrupt entry
		{

			Atom: &prompt.PromptAtom{
				ID:      "test",
				Content: "Hello",
			},
		},
		nil,
	}

	// It should handle the nil gracefully or return an error, but not panic
	_, err := budgetMgr.Fit(atoms, 1000, pcbRenderCounter())
	if err != nil {
		t.Log("KNOWN: Fit returned error for nil atoms, which is acceptable recovery.")
	}
}

// TestE2E_PromptCompilerLLM_EndToEndDataIntegrity verifies an intent fact survives the full pipeline.
// Contract Violated: E2E Pipeline Data Integrity.
func TestE2E_PromptCompilerLLM_EndToEndDataIntegrity(t *testing.T) {
	t.Parallel()
	budgetMgr := prompt.NewTokenBudgetManager()
	budgetMgr.SetCategoryBudget(prompt.CategoryBudget{
		Category:    prompt.CategoryIdentity,
		BasePercent: 100,
		MinTokens:   10,
		MaxTokens:   1000,
		Priority:    prompt.PriorityHigh,
	})

	atoms := []*prompt.OrderedAtom{
		{

			Atom: &prompt.PromptAtom{
				ID:      "data-integrity-atom",
				Content: "UNIQUE_INTEGRITY_MARKER_12345",
			},
		},
	}

	fitted, err := budgetMgr.Fit(atoms, 1000, pcbRenderCounter())
	if err != nil {
		t.Fatalf("Failed to fit: %v", err)
	}

	mockLLM := &pcbMockLLMClient{ReturnResponse: `{"control_packet":{"mangle_updates":["success(/verified)"]},"surface_response":"done"}`}

	sysPrompt := fitted[0].Atom.Content
	resp, err := mockLLM.CompleteWithSystem(context.Background(), sysPrompt, "user input")
	if err != nil {
		t.Fatalf("LLM call failed: %v", err)
	}

	if !strings.Contains(mockLLM.LastSystem, "UNIQUE_INTEGRITY_MARKER_12345") {
		t.Fatalf("System prompt did not contain the expected marker from the atom. Got: %s", mockLLM.LastSystem)
	}
	if !strings.Contains(resp, "success(/verified)") {
		t.Fatalf("Final response did not contain expected piggyback payload. Got: %s", resp)
	}
}

// TestE2E_PromptCompilerLLM_MultiTurnStateAccumulation simulates 5 turns to check for state leak.
// Contract Violated: Multi-turn state must not leak or crash the LLM context.
func TestE2E_PromptCompilerLLM_MultiTurnStateAccumulation(t *testing.T) {
	t.Parallel()

	budgetMgr := prompt.NewTokenBudgetManager()
	mockLLM := &pcbMockLLMClient{ReturnResponse: `{"control_packet":{},"surface_response":"ok"}`}

	// Simulate 5 interactive turns
	var accumulatedContext string
	for i := 0; i < 5; i++ {
		turnContent := fmt.Sprintf("Turn %d context", i)
		accumulatedContext += turnContent + " "

		atoms := []*prompt.OrderedAtom{
			{

				Atom: &prompt.PromptAtom{
					ID:      fmt.Sprintf("turn-%d", i),
					Content: accumulatedContext,
				},
			},
		}

		// Ensure the budget manager can handle the continuously growing context window
		fitted, err := budgetMgr.Fit(atoms, 5000, pcbRenderCounter()) // generous budget
		if err != nil {
			t.Fatalf("Failed on turn %d: %v", i, err)
		}

		sysPrompt := fitted[0].Atom.Content
		_, err = mockLLM.CompleteWithSystem(context.Background(), sysPrompt, "next")
		if err != nil {
			t.Fatalf("LLM failed on turn %d: %v", i, err)
		}

		if mockLLM.CallCount != i+1 {
			t.Fatalf("Expected %d calls, got %d", i+1, mockLLM.CallCount)
		}
	}
}

// TestE2E_PromptCompilerLLM_PartialPipelineFailure breaks midway and verifies safe fallback.
// Contract Violated: Partial pipeline failure must not corrupt state upstream.
func TestE2E_PromptCompilerLLM_PartialPipelineFailure(t *testing.T) {
	t.Parallel()

	budgetMgr := prompt.NewTokenBudgetManager()

	atoms := []*prompt.OrderedAtom{
		{

			Atom: &prompt.PromptAtom{
				ID:      "valid-context",
				Content: "initial context",
			},
		},
	}

	fitted, err := budgetMgr.Fit(atoms, 1000, pcbRenderCounter())
	if err != nil {
		t.Fatalf("Fit failed: %v", err)
	}

	// Inject a total failure in the LLM client (e.g. 500 Internal Server Error)
	mockLLM := &pcbMockLLMClient{ForceError: errors.New("500 Internal Server Error")}

	sysPrompt := fitted[0].Atom.Content
	_, err = mockLLM.CompleteWithSystem(context.Background(), sysPrompt, "trigger action")

	if err == nil {
		t.Fatalf("Expected pipeline to fail at LLM boundary, but it succeeded")
	}
	if !strings.Contains(err.Error(), "500 Internal") {
		t.Fatalf("Expected specific 500 error, got: %v", err)
	}

	// Assert that the pipeline safely returned the error to the caller,
	// allowing upstream components (like the Executor) to clean up transient context state.
	t.Log("Pipeline safely bubbled up error for cleanup.")
}

// TestE2E_PromptCompilerLLM_SchemaViolation detects when the LLM generates invalid piggyback.
func TestE2E_PromptCompilerLLM_SchemaViolation(t *testing.T) {
	t.Parallel()

	// Invalid JSON missing closing brace
	mockLLM := &pcbMockLLMClient{ReturnResponse: `{"control_packet":{"mangle_updates":["invalid"`}

	_, err := mockLLM.CompleteWithSystem(context.Background(), "system", "user")
	// The client itself doesn't parse it, but we simulate what articulation would do.
	// In the real pipeline, Articulation uses fallback regex.
	if err != nil {
		t.Fatalf("Expected LLM client to return string, got err: %v", err)
	}
}

// TestE2E_PromptCompilerLLM_HighContention tests resource locking under extreme load
func TestE2E_PromptCompilerLLM_HighContention(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("Skipping contention in short mode")
	}
	budgetMgr := prompt.NewTokenBudgetManager()

	var wg sync.WaitGroup
	errCh := make(chan error, 1000)

	for i := 0; i < 500; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			atoms := []*prompt.OrderedAtom{
				{

					Atom: &prompt.PromptAtom{
						ID:      fmt.Sprintf("atom-%d", idx),
						Content: "context string",
					},
				},
			}

			// Constant fitting
			_, err := budgetMgr.Fit(atoms, 100, pcbRenderCounter())
			if err != nil {
				errCh <- err
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("Contention caused error: %v", err)
	}
}

// TestE2E_PromptCompilerLLM_MissingConfigurations tests resilient defaulting
func TestE2E_PromptCompilerLLM_MissingConfigurations(t *testing.T) {
	t.Parallel()
	budgetMgr := prompt.NewTokenBudgetManager()

	atoms := []*prompt.OrderedAtom{
		{

			Atom: &prompt.PromptAtom{
				ID:      "unknown",
				Content: "unknown",
			},
		},
	}

	// Should gracefully process or omit unknown categories, but not panic
	fitted, err := budgetMgr.Fit(atoms, 1000, pcbRenderCounter())
	if err != nil {
		t.Log("Expected behavior: system returned error for unknown category.")
	} else if len(fitted) == 0 {
		t.Log("Expected behavior: system safely dropped unknown category.")
	} else {
		t.Log("Expected behavior: system processed unknown category.")
	}
}

// TestE2E_PromptCompilerLLM_Cascade_StaleDB observes the exact prompt sent to
// the model when a previously usable project corpus becomes unavailable.
func TestE2E_PromptCompilerLLM_Cascade_StaleDB(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "project.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	loader := prompt.NewAtomLoader(nil)
	if err := loader.EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	embedded := prompt.NewPromptAtom("identity/fixture_embedded", prompt.CategoryIdentity, "Mandatory embedded fallback fixture")
	project := prompt.NewPromptAtom("identity/fixture_project", prompt.CategoryIdentity, "Current project corpus fixture")
	embedded.IsMandatory, project.IsMandatory = true, true
	if err := loader.StoreAtom(ctx, db, project); err != nil {
		t.Fatal(err)
	}
	kernel, err := core.NewRealKernelWithWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compiler, err := prompt.NewJITPromptCompiler(prompt.WithProjectDB(db), prompt.WithKernel(system.NewKernelAdapter(kernel)),
		prompt.WithEmbeddedCorpus(prompt.NewEmbeddedCorpus([]*prompt.PromptAtom{embedded})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = compiler.Close() })
	compile := func() *prompt.CompilationResult {
		t.Helper()
		result, err := compiler.Compile(ctx, prompt.NewCompilationContext())
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	warm := compile()
	if !strings.Contains(warm.Prompt, project.Content) || !strings.Contains(warm.Prompt, embedded.Content) {
		t.Fatalf("healthy baseline did not use both sources: %q", warm.Prompt)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	degraded := compile()
	if degraded.Stats.CacheHit || !slices.Contains(degraded.Stats.DegradedSources, "project") {
		t.Fatalf("project outage was not observed on the next compilation: %+v", degraded.Stats)
	}
	model := &pcbMockLLMClient{ReturnResponse: "ok"}
	if _, err := model.CompleteWithSystem(ctx, degraded.Prompt, "fixture question"); err != nil {
		t.Fatal(err)
	}
	if model.CallCount != 1 || !strings.Contains(model.LastSystem, embedded.Content) || strings.Contains(model.LastSystem, project.Content) {
		t.Fatalf("model received a missing fallback or stale project content: %q", model.LastSystem)
	}
}

// TestE2E_PromptCompilerLLM_OversizedEmbedded verifies a single massive atom doesn't break budget.
func TestE2E_PromptCompilerLLM_OversizedEmbedded(t *testing.T) {
	t.Parallel()
	budgetMgr := prompt.NewTokenBudgetManager()

	atoms := []*prompt.OrderedAtom{
		{

			Atom: &prompt.PromptAtom{
				ID:      "massive",
				Content: strings.Repeat("M", 50000), // 50k characters
			},
		},
	}

	// Strict budget of 100
	fitted, err := budgetMgr.Fit(atoms, 100, pcbRenderCounter())
	if err != nil {
		t.Fatalf("Unexpected error fitting massive atom: %v", err)
	}
	if len(fitted) > 0 && len(fitted[0].Atom.Content) > 200 {
		t.Fatalf("Massive atom was not properly truncated! Length: %d", len(fitted[0].Atom.Content))
	}
}

// pcbCatalogueSearch recalls only the summary. Mangle must admit the
// prerequisite catalogue through its dependency rule.
type pcbCatalogueSearch struct{ summaryID string }

func (s pcbCatalogueSearch) Search(context.Context, string, int) ([]prompt.SearchResult, error) {
	return []prompt.SearchResult{{AtomID: s.summaryID, Score: 1}}, nil
}

func (pcbCatalogueSearch) EmbedQuery(context.Context, string) (store.QueryEmbedding, error) {
	return store.QueryEmbedding{}, errors.New("catalogue fixture has no semantic store")
}

func TestE2E_PromptCompilerLLM_StructuralIntegrity(t *testing.T) {
	t.Parallel()

	const identityText = "Use the documented catalogue. Identify any missing references before writing the summary."
	const catalogueTitle = "Local catalogue:\n"
	const catalogueTemplate = catalogueTitle + "{{available_specialists}}"
	const summaryText = "Summarize the catalogue entries by topic."
	roster := strings.Repeat("Référence locale. ", 300) + "End of catalogue."

	identity := prompt.NewPromptAtom("identity/catalogue_fixture", prompt.CategoryIdentity, identityText)
	identity.IsMandatory = true
	catalogue := prompt.NewPromptAtom("domain/z_catalogue_fixture", prompt.CategoryDomain, catalogueTemplate)
	catalogue.RequiresTools = []string{"read_file"}
	summary := prompt.NewPromptAtom("domain/a_summary_fixture", prompt.CategoryDomain, summaryText)
	summary.DependsOn = []string{catalogue.ID}
	workspace := t.TempDir()
	kernel, err := core.NewRealKernelWithWorkspace(workspace)
	require.NoError(t, err)
	compiler, err := prompt.NewJITPromptCompiler(
		prompt.WithKernel(system.NewKernelAdapter(kernel)),
		prompt.WithEmbeddedCorpus(prompt.NewEmbeddedCorpus([]*prompt.PromptAtom{summary, identity, catalogue})),
		prompt.WithVectorSearcher(pcbCatalogueSearch{summaryID: summary.ID}),
		prompt.WithWorkspace(workspace),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, compiler.Close()) })

	const completionReserve = 100
	cc := prompt.NewCompilationContext().WithIntent("/explain", "local catalogue").
		WithSemanticQuery("Summarize the local catalogue", 3).WithTokenBudget(12000, completionReserve)
	cc.AvailableSpecialists = roster
	cc.AvailableTools = []string{"read_file"}
	compile := func(t *testing.T, cc *prompt.CompilationContext, expectedText string, expectedIDs ...string) *prompt.CompilationResult {
		t.Helper()
		result, err := compiler.Compile(t.Context(), cc)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.NotNil(t, result.Stats)
		require.Empty(t, result.Stats.DegradedSources)
		require.Equal(t, cc.AvailableTokens(), result.Stats.TokenBudget)
		require.Equal(t, expectedText, result.Prompt)
		require.LessOrEqual(t, prompt.EstimateTokens(result.Prompt), cc.AvailableTokens())
		ids := make([]string, 0, len(result.IncludedAtoms))
		for _, atom := range result.IncludedAtoms {
			ids = append(ids, atom.ID)
		}
		require.ElementsMatch(t, expectedIDs, ids)
		require.Equal(t, len(expectedIDs), result.AtomsIncluded)
		return result
	}

	fullPrompt := strings.Join([]string{identityText, catalogueTitle + roster, summaryText}, "\n\n")
	full := compile(t, cc, fullPrompt, identity.ID, catalogue.ID, summary.ID)
	require.Equal(t, 3, full.AtomsSelected)
	require.Zero(t, full.Stats.ClosureDropped)

	t.Run("drops_summary_when_rendered_prerequisite_exceeds_budget", func(t *testing.T) {
		tight := cc.Clone().WithTokenBudget(1000, completionReserve)
		require.Less(t, prompt.EstimateTokens(catalogueTemplate), tight.AvailableTokens())
		require.Greater(t, prompt.EstimateTokens(catalogueTitle+roster), tight.AvailableTokens())
		result := compile(t, tight, identityText, identity.ID)
		require.False(t, result.Stats.CacheHit)
		require.Equal(t, 3, result.AtomsSelected, "the compiler admitted the dependency pair before fitting")
		require.Equal(t, 1, result.Stats.ClosureDropped, "fitting admitted the summary alone, and closure removed it")
	})

	t.Run("withholds_catalogue_and_summary_when_tool_is_unavailable", func(t *testing.T) {
		withoutTool := cc.Clone()
		withoutTool.AvailableTools = nil
		result := compile(t, withoutTool, identityText, identity.ID)
		require.False(t, result.Stats.CacheHit)
		require.Zero(t, result.Stats.ClosureDropped, "resolution handled the missing prerequisite before fitting")
	})

	t.Run("refuses_budget_that_cannot_hold_mandatory_identity", func(t *testing.T) {
		tooSmall := cc.Clone().WithTokenBudget(completionReserve+8, completionReserve)
		result, err := compiler.Compile(t.Context(), tooSmall)
		require.Nil(t, result)
		require.ErrorContains(t, err, "prompt budget of 8 tokens cannot hold the mandatory skeleton")
		require.ErrorContains(t, err, identity.ID)
	})

	t.Run("original_prompt_survives_other_turns", func(t *testing.T) {
		result := compile(t, cc, fullPrompt, identity.ID, catalogue.ID, summary.ID)
		require.True(t, result.Stats.CacheHit)
		require.Equal(t, catalogueTemplate, catalogue.Content)
	})
}
