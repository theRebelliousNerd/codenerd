//go:build integration

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"codenerd/internal/articulation"
	"codenerd/internal/core"
	"codenerd/internal/perception"
	"codenerd/internal/prompt"
	"codenerd/internal/system"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

const catalogueInstructions = "Use this local catalogue:\n"

func newCataloguePromptCompiler(t *testing.T) *prompt.JITPromptCompiler {
	t.Helper()
	workspace := t.TempDir()
	kernel, err := core.NewRealKernelWithWorkspace(workspace)
	require.NoError(t, err)
	atom := prompt.NewPromptAtom("identity/llm_boundary", prompt.CategoryIdentity, catalogueInstructions+"{{available_specialists}}")
	atom.IsMandatory = true
	compiler, err := prompt.NewJITPromptCompiler(
		prompt.WithKernel(system.NewKernelAdapter(kernel)),
		prompt.WithEmbeddedCorpus(prompt.NewEmbeddedCorpus([]*prompt.PromptAtom{atom})),
		prompt.WithWorkspace(workspace),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, compiler.Close()) })
	return compiler
}

func compileCataloguePrompt(t *testing.T, compiler *prompt.JITPromptCompiler, catalogue string) string {
	t.Helper()
	cc := prompt.NewCompilationContext().WithIntent("/explain", "local catalogue").WithTokenBudget(4000, 100)
	cc.AvailableSpecialists = catalogue
	result, err := compiler.Compile(t.Context(), cc)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, catalogueInstructions+catalogue, result.Prompt)
	require.Equal(t, 1, result.AtomsIncluded)
	return result.Prompt
}

func newLoopbackResponsesClient(t *testing.T, window int, handler http.HandlerFunc) *perception.OpenAIClient {
	t.Helper()
	peer := httptest.NewServer(handler)
	t.Cleanup(peer.Close)
	client, err := perception.NewOpenAIClient(perception.OpenAIConfig{
		APIKey: "catalogue-fixture", BaseURL: peer.URL, Model: "gpt-4.1",
		Timeout: 5 * time.Second, MaxInputTokens: window,
	})
	require.NoError(t, err)
	return client
}

type catalogueResponsesRequest struct {
	Stream bool `json:"stream"`
	Input  []struct {
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"input"`
}

func checkCatalogueRequest(t *testing.T, w http.ResponseWriter, r *http.Request, system, user string, stream bool) bool {
	t.Helper()
	var request catalogueResponsesRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Errorf("decode Responses request: %v", err)
		http.Error(w, "invalid request", http.StatusBadRequest)
		return false
	}
	if r.Method != http.MethodPost || r.URL.Path != "/responses" || request.Stream != stream || len(request.Input) != 2 {
		t.Errorf("unexpected Responses request %s %s: stream=%t messages=%d", r.Method, r.URL.Path, request.Stream, len(request.Input))
		http.Error(w, "unexpected request", http.StatusBadRequest)
		return false
	}
	for i, want := range []struct{ role, text string }{{"developer", system}, {"user", user}} {
		msg := request.Input[i]
		if msg.Role != want.role || len(msg.Content) != 1 || msg.Content[0].Type != "input_text" || msg.Content[0].Text != want.text {
			t.Errorf("unexpected input message %d: %+v, want role=%q text=%q", i, msg, want.role, want.text)
			http.Error(w, "unexpected input", http.StatusBadRequest)
			return false
		}
	}
	return true
}

const catalogueReply = `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The catalogue is ready."}]}]}`

func receiveCatalogueValue[T any](t *testing.T, ch <-chan T, description string) (T, bool) {
	t.Helper()
	select {
	case value, ok := <-ch:
		return value, ok
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", description)
		var zero T
		return zero, false
	}
}

// TestE2E_PromptCompiler_Smoke_BasicCompilation verifies the happy path works.
func TestE2E_PromptCompiler_Smoke_BasicCompilation(t *testing.T) {
	t.Parallel()

	// Production-faithful wiring: embedded corpus plus a real policy kernel
	// for Mangle selection. A bare compiler has no selection executive.
	compiler := newE2EPromptCompiler(t)

	cc := &prompt.CompilationContext{
		UserIntent: "test intent",
		IntentVerb: "test",
		// 8000 fits the real mandatory skeleton (~4200 tokens) plus the
		// 500-token default headroom reserved for LLM output; a budget at
		// or below headroom correctly fails closed with nothing left for
		// the prompt.
		TokenBudget: 8000,
	}

	result, err := compiler.Compile(t.Context(), cc)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotEmpty(t, result.Prompt)
	require.Positive(t, result.AtomsIncluded)
}

// The budget fitter chooses a whole concise rendering when the standard one
// is too large. The assembler must emit the chosen rendering unchanged.
func TestE2E_PromptCompiler_ContractViolation_UTF8Truncation(t *testing.T) {
	t.Parallel()

	const concise = "Résumé du catalogue 🍄"
	atom := prompt.NewPromptAtom("utf8_test", prompt.CategoryCapability, strings.Repeat("🍄", 1000))
	atom.ContentConcise = concise
	atoms := []*prompt.OrderedAtom{{Atom: atom, RenderMode: "standard"}}
	cc := &prompt.CompilationContext{UserIntent: "test", TokenBudget: 100}
	assembly := prompt.NewFinalAssembler().NewRenderSession(cc)
	require.Greater(t, assembly.Tokens(atom, "standard"), cc.TokenBudget)
	fitted, err := prompt.NewTokenBudgetManager().Fit(atoms, cc.TokenBudget, assembly.Tokens)
	require.NoError(t, err)
	require.Len(t, fitted, 1)
	require.Equal(t, "concise", fitted[0].RenderMode)

	compiled, err := assembly.Assemble(fitted)
	require.NoError(t, err)
	require.True(t, utf8.ValidString(compiled), "assembled concise rendering must be valid UTF-8")
	require.Equal(t, concise, compiled)
}

func TestE2E_PromptCompiler_ContractViolation_StreamingLeak(t *testing.T) {
	t.Parallel()

	compiled := compileCataloguePrompt(t, newCataloguePromptCompiler(t), "Colour swatches")
	const user = "List the catalogue topics."
	const prefix = "The catalogue contains "
	peerCanceled := make(chan error, 1)
	client := newLoopbackResponsesClient(t, 0, func(w http.ResponseWriter, r *http.Request) {
		if !checkCatalogueRequest(t, w, r, compiled, user, true) {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", prefix)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			peerCanceled <- r.Context().Err()
		case <-t.Context().Done():
		}
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	content, terminal := client.CompleteWithStreaming(ctx, compiled, user, false)
	chunk, ok := receiveCatalogueValue(t, content, "visible SSE prefix")
	require.True(t, ok)
	require.Equal(t, prefix, chunk)
	cancel()

	_, ok = receiveCatalogueValue(t, content, "content channel closure")
	require.False(t, ok)
	result, ok := receiveCatalogueValue(t, terminal, "terminal cancellation")
	require.True(t, ok)
	require.ErrorIs(t, result.Err, context.Canceled)
	require.Equal(t, types.StreamCanceled, result.Outcome())
	require.True(t, result.Usage.Partial)
	_, ok = receiveCatalogueValue(t, terminal, "terminal channel closure")
	require.False(t, ok)
	err, ok := receiveCatalogueValue(t, peerCanceled, "request cancellation at the peer")
	require.True(t, ok)
	require.ErrorIs(t, err, context.Canceled)
}

// TestE2E_PromptCompiler_ContractViolation_PiggybackStarvation verifies the TokenBudgetManager reserves overhead for the protocol.
func TestE2E_PromptCompiler_ContractViolation_PiggybackStarvation(t *testing.T) {
	t.Parallel()

	// Contract: protocol overhead reservation + never-cut atoms. Fit must hold
	// back headroom for the LLM response (Piggyback JSON) and omit oversize
	// atoms whole — a cut atom is an instruction with its ending missing,
	// which is worse than no instruction.
	mgr := prompt.NewTokenBudgetManager()

	// Force the total budget to simulate a very constrained context window.
	totalBudget := 2000

	mkAtom := func(id string, content string) *prompt.OrderedAtom {
		return &prompt.OrderedAtom{
			Atom: &prompt.PromptAtom{
				ID:       id,
				Category: prompt.CategoryCapability,

				Content: content,
			},
			RenderMode: "standard",
		}
	}
	// ~7500 tokens: exceeds even the total budget, so no headroom setting
	// can save it. No concise/min rendering, so there is nothing smaller to
	// fall back to either.
	massive := mkAtom("massive_context", strings.Repeat("token ", 5000))
	// ~1701 tokens: fits the 2000 total but not the 1500 left after the 500
	// headroom. Its presence/absence across the two runs below is the
	// behavioral pin for the reservation itself.
	medium := mkAtom("medium_context", strings.Repeat("token ", 1134))
	small := mkAtom("small_context", "do the thing")

	// Run 1: headroom reserved. Only the small atom fits.
	mgr.SetReservedHeadroom(500)
	fitted, err := mgr.Fit([]*prompt.OrderedAtom{massive, medium, small}, totalBudget, pcbRenderCounter())
	if err != nil {
		t.Fatalf("Fit failed: %v", err)
	}
	ids := make(map[string]bool)
	for _, oa := range fitted {
		ids[oa.Atom.ID] = true
	}
	if len(fitted) != 1 || !ids["small_context"] {
		t.Fatalf("expected only small_context to fit with headroom, got %v", ids)
	}
	if fitted[0].Atom.Content != "do the thing" {
		t.Errorf("fitted atom content was cut or altered: %q", fitted[0].Atom.Content)
	}

	// Run 2 (counterfactual): no headroom. The medium atom must now fit,
	// proving the reservation — not the atom — excluded it above. The
	// massive atom stays out: it exceeds the total budget whole.
	mgr2 := prompt.NewTokenBudgetManager()
	mgr2.SetReservedHeadroom(0)
	fitted2, err := mgr2.Fit([]*prompt.OrderedAtom{massive, medium, small}, totalBudget, pcbRenderCounter())
	if err != nil {
		t.Fatalf("Fit without headroom failed: %v", err)
	}
	ids2 := make(map[string]bool)
	for _, oa := range fitted2 {
		ids2[oa.Atom.ID] = true
	}
	if !ids2["medium_context"] || !ids2["small_context"] {
		t.Errorf("expected medium+small to fit without headroom, got %v", ids2)
	}
	if ids2["massive_context"] {
		t.Errorf("massive atom must be omitted whole even without headroom")
	}
}

// TestE2E_PromptCompiler_ResourceExhaustion_MillionAtoms verifies Fit() survives 1,000,000 inputs without OOMing.
func TestE2E_PromptCompiler_ResourceExhaustion_MillionAtoms(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping resource exhaustion in short mode")
	}

	// 1. Contract Violated: Resource Exhaustion.

	mgr := prompt.NewTokenBudgetManager()

	// Create an adversarially large slice of atoms.
	count := 1000000
	atoms := make([]*prompt.OrderedAtom, count)
	for i := 0; i < count; i++ {
		atoms[i] = &prompt.OrderedAtom{
			Atom: &prompt.PromptAtom{
				ID:       fmt.Sprintf("atom_%d", i),
				Category: prompt.CategoryCapability,

				Content: "tiny",
			},
			RenderMode: "standard",
		}
	}

	// Run Fit. We expect it to truncate gracefully due to maxAtomsInput.

	start := time.Now()
	_, err := mgr.Fit(atoms, 10000, pcbRenderCounter()) // Budget 10k
	duration := time.Since(start)

	if err != nil {
		t.Fatalf("Fit failed on massive input: %v", err)
	}

	// It shouldn't take forever (e.g., O(N^2) sorting on 1M items would take minutes).
	if duration > 2*time.Second {
		t.Errorf("CRITICAL: Fit took %v on large input, likely missing defensive truncation cap.", duration)
	}
}

// Parallel callers of the same production compiler each get their own context.
func TestE2E_PromptCompiler_StateCorruption_ConcurrentCompilation(t *testing.T) {
	t.Parallel()

	compiler := newCataloguePromptCompiler(t)
	for _, catalogue := range []string{"Botanical drawings", "Colour swatches", "Maps of local trails", "Ceramic figures"} {
		t.Run(catalogue, func(t *testing.T) {
			t.Parallel()
			compileCataloguePrompt(t, compiler, catalogue)
		})
	}
}

// TestE2E_PromptCompiler_CascadingFailure_MalformedJSON verifies that malformed piggyback packets degrade gracefully.
func TestE2E_PromptCompiler_CascadingFailure_MalformedJSON(t *testing.T) {
	t.Parallel()

	// Contract Violated: Protocol Parsing. The envelope below is broken (an
	// unterminated string inside control_packet), so no control packet may be
	// trusted — but the intact surface_response is still salvaged for the
	// user instead of dumping the raw JSON blob.

	malformedJSON := `{"surface_response": "I tried", "control_packet": { "mangle_updates": [ "missing_quote(/bad) ]}}`

	// This should NOT panic.
	result := articulation.ProcessLLMResponseAllowPlain(malformedJSON)

	if result.Control != nil {
		t.Errorf("Expected nil control packet due to parse failure, got %+v", result.Control)
	}

	// The salvage path recovers surface_response from a partial envelope;
	// only when that fails does the user see a truncation notice.
	if result.Surface != "I tried" {
		t.Errorf("Expected salvaged surface, got %q", result.Surface)
	}
	if result.ParseMethod != "fallback" {
		t.Errorf("Expected fallback parse method for malformed envelope, got %q", result.ParseMethod)
	}
}

func TestE2E_PromptCompiler_Recovery_LLMTimeout(t *testing.T) {
	t.Parallel()

	compiler := newCataloguePromptCompiler(t)
	first := compileCataloguePrompt(t, compiler, "Botanical drawings")
	const slowUser = "List the drawings."
	const nextUser = "List the maps."
	const nextCatalogue = "Maps of local trails"
	peerCanceled := make(chan error, 1)
	var requests atomic.Int32
	client := newLoopbackResponsesClient(t, 0, func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			if !checkCatalogueRequest(t, w, r, first, slowUser, false) {
				return
			}
			// Stay before the response headers so the client's transport is
			// interrupted by the actual caller deadline.
			select {
			case <-r.Context().Done():
				peerCanceled <- r.Context().Err()
			case <-t.Context().Done():
			}
		case 2:
			if checkCatalogueRequest(t, w, r, catalogueInstructions+nextCatalogue, nextUser, false) {
				fmt.Fprint(w, catalogueReply)
			}
		default:
			t.Error("unexpected retry across the caller deadline")
			http.Error(w, "unexpected retry", http.StatusBadRequest)
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	text, err := client.CompleteWithSystem(ctx, first, slowUser)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, text)
	peerErr, ok := receiveCatalogueValue(t, peerCanceled, "timed-out request cancellation at the peer")
	require.True(t, ok)
	require.ErrorIs(t, peerErr, context.Canceled)
	require.EqualValues(t, 1, requests.Load())

	second := compileCataloguePrompt(t, compiler, nextCatalogue)
	text, err = client.CompleteWithSystem(t.Context(), second, nextUser)
	require.NoError(t, err)
	require.Equal(t, "The catalogue is ready.", text)
	require.EqualValues(t, 2, requests.Load())
}

// TestE2E_PromptCompiler_ContractViolation_MandatoryAtomsExceedBudget verifies that Fit() returns an error if mandatory atoms exceed the budget, instead of silently dropping them.
func TestE2E_PromptCompiler_ContractViolation_MandatoryAtomsExceedBudget(t *testing.T) {
	t.Parallel()

	mgr := prompt.NewTokenBudgetManager()

	// Create mandatory atoms that exceed the budget.
	atoms := []*prompt.OrderedAtom{
		{
			Atom: &prompt.PromptAtom{
				ID:          "mandatory_1",
				Category:    prompt.CategoryCapability,
				IsMandatory: true,
				Content:     strings.Repeat("token ", 800),
			},
			RenderMode: "standard",
		},
		{
			Atom: &prompt.PromptAtom{
				ID:          "mandatory_2",
				Category:    prompt.CategoryCapability,
				IsMandatory: true,
				Content:     strings.Repeat("token ", 800),
			},
			RenderMode: "standard",
		},
	}

	// Ensure reserved headroom doesn't mess with this specific test
	mgr.SetReservedHeadroom(0)

	fitted, err := mgr.Fit(atoms, 2000, pcbRenderCounter())
	require.Empty(t, fitted)
	require.ErrorContains(t, err, "prompt budget of 2000 tokens cannot hold the mandatory skeleton")
	require.ErrorContains(t, err, "atom mandatory_2")
}

// TestE2E_PromptCompiler_StateCorruption_EmptyAtoms verifies that providing a nil or empty list of atoms to Fit() doesn't panic.
func TestE2E_PromptCompiler_StateCorruption_EmptyAtoms(t *testing.T) {
	t.Parallel()

	mgr := prompt.NewTokenBudgetManager()

	fitted, err := mgr.Fit(nil, 1000, pcbRenderCounter())
	if err != nil {
		t.Fatalf("Fit failed with nil input: %v", err)
	}
	if len(fitted) != 0 {
		t.Errorf("Expected empty fitted list for nil input")
	}

	fitted, err = mgr.Fit([]*prompt.OrderedAtom{}, 1000, pcbRenderCounter())
	if err != nil {
		t.Fatalf("Fit failed with empty input: %v", err)
	}
	if len(fitted) != 0 {
		t.Errorf("Expected empty fitted list for empty input")
	}
}

// A compiled system prompt fits its own budget. The client also accounts
// for the user turn against its input cap before sending a request.
func TestE2E_PromptCompiler_ContractViolation_InputWindow(t *testing.T) {
	t.Parallel()

	compiled := compileCataloguePrompt(t, newCataloguePromptCompiler(t), "Colour swatches")
	const user = "List the catalogue topics."
	shortTokens, err := prompt.EstimateRequestTokens(compiled, []types.Message{{Role: "user", Text: user}}, nil)
	require.NoError(t, err)
	require.Positive(t, shortTokens)
	var requests atomic.Int32
	client := newLoopbackResponsesClient(t, shortTokens, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if checkCatalogueRequest(t, w, r, compiled, user, false) {
			fmt.Fprint(w, catalogueReply)
		}
	})

	text, err := client.CompleteWithSystem(t.Context(), compiled, strings.Repeat(user+" ", 100))
	require.ErrorIs(t, err, perception.ErrInputWindowExceeded)
	require.Empty(t, text)
	require.Zero(t, requests.Load())

	text, err = client.CompleteWithSystem(t.Context(), compiled, user)
	require.NoError(t, err)
	require.Equal(t, "The catalogue is ready.", text)
	require.EqualValues(t, 1, requests.Load())
}

// TestE2E_PromptCompiler_Boundary_NegativeHeadroom verifies that negative headroom is handled gracefully.
func TestE2E_PromptCompiler_Boundary_NegativeHeadroom(t *testing.T) {
	t.Parallel()

	mgr := prompt.NewTokenBudgetManager()
	mgr.SetReservedHeadroom(-5000)

	const budget = 1000
	atoms := []*prompt.OrderedAtom{
		{Atom: prompt.NewPromptAtom("over_budget", prompt.CategoryCapability, strings.Repeat("reference ", 600)), RenderMode: "standard"},
		{Atom: prompt.NewPromptAtom("fits_budget", prompt.CategoryCapability, "Catalogue note"), RenderMode: "standard"},
	}
	count := pcbRenderCounter()
	require.Greater(t, count(atoms[0].Atom, "standard"), budget)
	require.Less(t, count(atoms[0].Atom, "standard"), budget+5000)
	fitted, err := mgr.Fit(atoms, budget, count)
	require.NoError(t, err)
	require.Len(t, fitted, 1)
	require.Equal(t, "fits_budget", fitted[0].Atom.ID)
}

// TestE2E_PromptCompiler_ContractViolation_ZeroTokenBudget verifies that Fit() handles 0 budget correctly without panicking.
func TestE2E_PromptCompiler_ContractViolation_ZeroTokenBudget(t *testing.T) {
	t.Parallel()

	mgr := prompt.NewTokenBudgetManager()

	atoms := []*prompt.OrderedAtom{
		{
			Atom: &prompt.PromptAtom{
				ID:       "test_atom",
				Category: prompt.CategoryCapability,

				Content: "content",
			},
			RenderMode: "standard",
		},
	}

	_, err := mgr.Fit(atoms, 0, pcbRenderCounter())

	if err == nil {
		t.Fatalf("Expected error when total budget is 0, got nil")
	}

	if !strings.Contains(err.Error(), "less than reserved headroom") && !strings.Contains(err.Error(), "budget") {
		t.Errorf("Expected error mentioning budget or headroom, got: %v", err)
	}
}

// TestE2E_PromptCompiler_ContractViolation_HugeSingleAtom verifies that an atom much larger than the budget is skipped.
func TestE2E_PromptCompiler_ContractViolation_HugeSingleAtom(t *testing.T) {
	t.Parallel()

	mgr := prompt.NewTokenBudgetManager()

	atoms := []*prompt.OrderedAtom{
		{
			Atom: &prompt.PromptAtom{
				ID:       "huge_atom",
				Category: prompt.CategoryCapability,

				Content: strings.Repeat("token ", 10000),
			},
			RenderMode: "standard",
		},
		{
			Atom: &prompt.PromptAtom{
				ID:       "small_atom",
				Category: prompt.CategoryCapability,

				Content: "tiny",
			},
			RenderMode: "standard",
		},
	}

	fitted, err := mgr.Fit(atoms, 1000, pcbRenderCounter())
	if err != nil {
		t.Fatalf("Fit failed: %v", err)
	}

	// The small atom should fit, the huge one should be skipped (or fallback/minified if those exist).
	// Since we didn't provide Concise/Min content, it should just be skipped.
	foundSmall := false
	for _, a := range fitted {
		if a.Atom.ID == "small_atom" {
			foundSmall = true
		}
		if a.Atom.ID == "huge_atom" {
			t.Errorf("Huge atom was incorrectly fitted into a small budget")
		}
	}

	if !foundSmall {
		t.Errorf("Expected small atom to be fitted")
	}
}
