//go:build integration

package e2e_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/prompt"
	"codenerd/internal/system"

	"github.com/stretchr/testify/require"
)

const (
	jitCleanupIdentity = "Summarize only the examples present in the local catalogue."
	jitCleanupGo       = "Go examples use package names."
	jitCleanupPython   = "Python examples use module names."
	jitCleanupNote     = "Existing live catalogue note."
)

type jitRealScope interface {
	prompt.KernelCompilationScope
	prompt.KernelScopeIdentity
	prompt.KernelContentFingerprinter
}

type jitScopeEvidence struct {
	scope jitRealScope
	facts []prompt.Fact
}

// jitObservedKernel delegates all work to the production adapter. Its only
// hook reads the private facts after the compiler has asserted its context.
type jitObservedKernel struct {
	*system.KernelAdapter
	observed chan<- jitScopeEvidence
	gate     <-chan struct{}
}

func (k *jitObservedKernel) NewCompilationScope() (prompt.KernelCompilationScope, error) {
	scope, err := k.KernelAdapter.NewCompilationScope()
	if err != nil {
		return nil, err
	}
	production, ok := scope.(jitRealScope)
	if !ok {
		_ = scope.Close()
		return nil, fmt.Errorf("production JIT scope %T does not expose its snapshot", scope)
	}
	return &jitObservedScope{jitRealScope: production, kernel: k}, nil
}

type jitObservedScope struct {
	jitRealScope
	kernel *jitObservedKernel
}

func (s *jitObservedScope) ContentFingerprint() (string, error) {
	fingerprint, err := s.jitRealScope.ContentFingerprint()
	if err != nil {
		return "", err
	}
	facts, err := s.Query("compile_context")
	if err != nil {
		return "", err
	}
	s.kernel.observed <- jitScopeEvidence{scope: s.jitRealScope, facts: facts}
	if s.kernel.gate != nil {
		<-s.kernel.gate
	}
	return fingerprint, nil
}

type jitCleanupFixture struct {
	compiler    *prompt.JITPromptCompiler
	live        *core.RealKernel
	fingerprint string
	observed    <-chan jitScopeEvidence
}

func newJITCleanupFixture(t *testing.T, gate <-chan struct{}) jitCleanupFixture {
	t.Helper()
	root := t.TempDir()
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	require.NoError(t, kernel.Assert(core.Fact{
		Predicate: "compile_context", Args: []any{core.MangleAtom("/fixture_note"), jitCleanupNote},
	}))
	fingerprint, err := kernel.ContentFingerprint()
	require.NoError(t, err)
	identity := prompt.NewPromptAtom("identity/jit_cleanup", prompt.CategoryIdentity, jitCleanupIdentity)
	goAtom := prompt.NewPromptAtom("language/jit_cleanup_go", prompt.CategoryLanguage, jitCleanupGo)
	pythonAtom := prompt.NewPromptAtom("language/jit_cleanup_python", prompt.CategoryLanguage, jitCleanupPython)
	identity.IsMandatory, goAtom.IsMandatory, pythonAtom.IsMandatory = true, true, true
	goAtom.Languages, pythonAtom.Languages = []string{"go"}, []string{"python"}
	observed := make(chan jitScopeEvidence, 2)
	compiler, err := prompt.NewJITPromptCompiler(
		prompt.WithWorkspace(root),
		prompt.WithKernel(&jitObservedKernel{KernelAdapter: system.NewKernelAdapter(kernel), observed: observed, gate: gate}),
		prompt.WithEmbeddedCorpus(prompt.NewEmbeddedCorpus([]*prompt.PromptAtom{identity, goAtom, pythonAtom})),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, compiler.Close()) })
	return jitCleanupFixture{compiler: compiler, live: kernel, fingerprint: fingerprint, observed: observed}
}

func (f jitCleanupFixture) requireLiveUnchanged(t *testing.T) {
	t.Helper()
	facts, err := f.live.Query("compile_context")
	require.NoError(t, err)
	require.Equal(t, []core.Fact{{Predicate: "compile_context", Args: []any{"/fixture_note", jitCleanupNote}}}, facts)
	fingerprint, err := f.live.ContentFingerprint()
	require.NoError(t, err)
	require.Equal(t, f.fingerprint, fingerprint, "compilation changed the live kernel's facts")
}

func (e jitScopeEvidence) language(t *testing.T) []string {
	t.Helper()
	require.Contains(t, e.facts, prompt.Fact{Predicate: "compile_context", Args: []any{"/fixture_note", jitCleanupNote}})
	var languages []string
	for _, fact := range e.facts {
		require.Len(t, fact.Args, 2)
		if fact.Args[0] == "/language" {
			value, ok := fact.Args[1].(string)
			require.True(t, ok, "language fact has unexpected value %v", fact.Args[1])
			languages = append(languages, value)
		}
	}
	return languages
}

func (e jitScopeEvidence) requireClosed(t *testing.T) {
	t.Helper()
	_, err := e.scope.ContentFingerprint()
	require.Error(t, err, "compiler returned while its private scope was still usable")
}

func awaitJITCleanup[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for the JIT compiler")
		var zero T
		return zero
	}
}

type jitCleanupResult struct {
	language string
	result   *prompt.CompilationResult
	err      error
}

func startJITCleanupCompile(ctx context.Context, compiler *prompt.JITPromptCompiler, cc *prompt.CompilationContext, done chan<- jitCleanupResult) {
	go func() {
		result, err := compiler.Compile(ctx, cc)
		done <- jitCleanupResult{language: cc.Language, result: result, err: err}
	}()
}

func TestE2E_JIT_ContextFacts_CleanedAfterSuccess(t *testing.T) {
	f := newJITCleanupFixture(t, nil)
	result, err := f.compiler.Compile(t.Context(), prompt.NewCompilationContext().WithLanguage("go"))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, jitCleanupIdentity+"\n\n"+jitCleanupGo, result.Prompt)
	evidence := awaitJITCleanup(t, f.observed)
	require.Equal(t, []string{"go"}, evidence.language(t))
	evidence.requireClosed(t)
	f.requireLiveUnchanged(t)
}

func TestE2E_JIT_ContextFacts_CleanedAfterFailure(t *testing.T) {
	t.Run("mandatory_prompt_refusal", func(t *testing.T) {
		f := newJITCleanupFixture(t, nil)
		cc := prompt.NewCompilationContext().WithLanguage("go").WithTokenBudget(8, 0)
		result, err := f.compiler.Compile(t.Context(), cc)
		require.Nil(t, result)
		require.ErrorContains(t, err, "mandatory skeleton")
		evidence := awaitJITCleanup(t, f.observed)
		require.Equal(t, []string{"go"}, evidence.language(t))
		evidence.requireClosed(t)
		f.requireLiveUnchanged(t)
	})

	t.Run("caller_canceled_after_context_assertion", func(t *testing.T) {
		gate := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(gate) }) }
		f := newJITCleanupFixture(t, gate)
		defer release()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan jitCleanupResult, 1)
		startJITCleanupCompile(ctx, f.compiler, prompt.NewCompilationContext().WithLanguage("go"), done)
		evidence := awaitJITCleanup(t, f.observed)
		require.Equal(t, []string{"go"}, evidence.language(t))
		f.requireLiveUnchanged(t)
		cancel()
		release()
		out := awaitJITCleanup(t, done)
		require.Nil(t, out.result)
		require.ErrorIs(t, out.err, context.Canceled)
		evidence.requireClosed(t)
		f.requireLiveUnchanged(t)
	})
}

func TestE2E_JIT_ConcurrentCompiles_NoContextLeak(t *testing.T) {
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	f := newJITCleanupFixture(t, gate)
	defer release()
	done := make(chan jitCleanupResult, 2)
	for _, language := range []string{"go", "python"} {
		startJITCleanupCompile(t.Context(), f.compiler, prompt.NewCompilationContext().WithLanguage(language), done)
	}
	a, b := awaitJITCleanup(t, f.observed), awaitJITCleanup(t, f.observed)
	require.ElementsMatch(t, [][]string{{"go"}, {"python"}}, [][]string{a.language(t), b.language(t)})
	f.requireLiveUnchanged(t)
	release()

	want := map[string]string{"go": jitCleanupGo, "python": jitCleanupPython}
	for range 2 {
		out := awaitJITCleanup(t, done)
		require.NoError(t, out.err)
		require.NotNil(t, out.result)
		require.Equal(t, jitCleanupIdentity+"\n\n"+want[out.language], out.result.Prompt)
	}
	a.requireClosed(t)
	b.requireClosed(t)
	f.requireLiveUnchanged(t)
}

func TestE2E_JIT_CompilationContext_Validation(t *testing.T) {
	f := newJITCleanupFixture(t, nil)
	result, err := f.compiler.Compile(t.Context(), nil)
	require.Nil(t, result)
	require.ErrorContains(t, err, "compilation context is required")
	require.Empty(t, f.observed, "invalid input should be rejected before reading private context")

	result, err = f.compiler.Compile(t.Context(), &prompt.CompilationContext{ShardID: "test", TokenBudget: 1000})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Contains(t, result.Prompt, jitCleanupIdentity)
	evidence := awaitJITCleanup(t, f.observed)
	require.Empty(t, evidence.language(t))
	evidence.requireClosed(t)
	f.requireLiveUnchanged(t)
}
