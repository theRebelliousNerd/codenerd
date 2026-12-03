package session

import (
	"context"
	"errors"
	"slices"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/core/kerneltest"
	"codenerd/internal/jit/config"
	"codenerd/internal/perception"
	"codenerd/internal/prompt"
	"codenerd/internal/types"
)

func TestCompilationContextUsesPermittedToolEnvelope(t *testing.T) {
	// The compile lists what the request can carry, so the granted tools
	// need their backends, as boot hydration registers them (tool_offer.go).
	registerProductionTools(t)
	k := kerneltest.New(t)
	for _, requestContext := range []bool{false, true} {
		suffix := map[bool]string{true: "/request-context", false: "/default-context"}[requestContext]
		ctx := t.Context()
		if requestContext {
			ctx = types.WithSessionContext(ctx, &types.SessionContext{})
		}
		t.Run("coder"+suffix, func(t *testing.T) {
			cc := turnCC((&Executor{kernel: k}), ctx, perception.Intent{Verb: "/fix"})
			if !slices.Contains(cc.AvailableTools, "read_file") {
				t.Fatalf("coder envelope = %v, want read_file", cc.AvailableTools)
			}
			if slices.Contains(cc.AvailableTools, "bash") || slices.Contains(cc.AvailableTools, "run_command") {
				t.Fatalf("coder envelope gained a free-form shell: %v", cc.AvailableTools)
			}
		})
		t.Run("general fallback"+suffix, func(t *testing.T) {
			cc := turnCC((&Executor{kernel: k}), ctx, perception.Intent{})
			if !slices.Contains(cc.AvailableTools, "read_file") || slices.Contains(cc.AvailableTools, "write_file") {
				t.Fatalf("empty verb envelope = %v, want the read-only floor", cc.AvailableTools)
			}
		})
		t.Run("query error"+suffix, func(t *testing.T) {
			e := &Executor{kernel: &MockKernel{QueryError: errors.New("unavailable")}}
			cc := turnCC(e, ctx, perception.Intent{Verb: "/fix"})
			if len(cc.AvailableTools) != 0 {
				t.Fatalf("query error supplied tools %v", cc.AvailableTools)
			}
		})
		t.Run("specialist"+suffix, func(t *testing.T) {
			precompiled := &config.EffectiveAgentRuntimeConfig{AllowedTools: []string{"write_file"}}
			e := &Executor{kernel: k, EffectiveAgentRuntimeConfig: precompiled}
			cc := turnCC(e, ctx, perception.Intent{Verb: "/fix"})
			if !slices.Equal(cc.AvailableTools, []string{"write_file"}) {
				t.Fatalf("prompt envelope=%v, want the precompiled allowlist", cc.AvailableTools)
			}
			cc.AvailableTools[0] = "changed"
			if !slices.Equal(precompiled.AllowedTools, []string{"write_file"}) {
				t.Fatal("compilation context aliases specialist permissions")
			}
		})
		t.Run("empty specialist"+suffix, func(t *testing.T) {
			precompiled := &config.EffectiveAgentRuntimeConfig{}
			e := &Executor{kernel: k, EffectiveAgentRuntimeConfig: precompiled}
			cc := turnCC(e, ctx, perception.Intent{Verb: "/fix"})
			if len(cc.AvailableTools) != 0 {
				t.Fatalf("empty specialist supplied %v", cc.AvailableTools)
			}
		})
	}
	if cc := turnCC((&Executor{}), t.Context(), perception.Intent{Verb: "/fix"}); len(cc.AvailableTools) != 0 {
		t.Fatal("nil kernel supplied ambient tools")
	}
}

func TestBuildCompilationContext_LanguageAndFrameworksFromKernel(t *testing.T) {
	k := &MockKernel{}
	if err := k.LoadFacts([]types.Fact{
		{Predicate: "project_language", Args: []any{types.MangleAtom("/go")}},
		{Predicate: "project_framework", Args: []any{types.MangleAtom("/bubbletea")}},
	}); err != nil {
		t.Fatalf("LoadFacts: %v", err)
	}
	cc := turnCC((&Executor{kernel: k}), t.Context(), perception.Intent{Verb: "/fix"})
	if cc.Language != "/go" {
		t.Fatalf("Language=%q, want %q", cc.Language, "/go")
	}
	if !slices.Equal(cc.Frameworks, []string{"/bubbletea"}) {
		t.Fatalf("Frameworks=%v, want %v", cc.Frameworks, []string{"/bubbletea"})
	}
	ccNil := turnCC((&Executor{}), t.Context(), perception.Intent{Verb: "/fix"})
	if ccNil.Language != "" {
		t.Fatalf("nil kernel Language=%q, want empty", ccNil.Language)
	}
	if len(ccNil.Frameworks) != 0 {
		t.Fatalf("nil kernel Frameworks=%v, want empty", ccNil.Frameworks)
	}
}

type orderedProjectKernel struct {
	*core.RealKernel
	languages, frameworks []types.Fact
}

func (k orderedProjectKernel) Query(predicate string) ([]types.Fact, error) {
	switch predicate {
	case "project_language":
		return k.languages, nil
	case "project_framework":
		return k.frameworks, nil
	default:
		return k.RealKernel.Query(predicate)
	}
}

func TestExecutorTurnUsesCanonicalProjectSelectors(t *testing.T) {
	goFact := types.Fact{Predicate: "project_language", Args: []any{types.MangleAtom("/go")}}
	pythonFact := types.Fact{Predicate: "project_language", Args: []any{"/python"}}
	pythonFirst := []types.Fact{pythonFact, goFact, goFact}
	goFirst := []types.Fact{goFact, pythonFact}
	cobra := types.Fact{Predicate: "project_framework", Args: []any{types.MangleAtom("/cobra")}}
	bubbletea := types.Fact{Predicate: "project_framework", Args: []any{"/bubbletea"}}
	frameworks := []types.Fact{cobra, bubbletea, {Predicate: "project_framework", Args: []any{" cobra "}}}
	wantFrameworks := []string{"/bubbletea", "/cobra"}

	for _, tc := range []struct {
		name, target, language string
		projectLanguages       []types.Fact
		projectFrameworks      []types.Fact
		wantFrameworks         []string
	}{
		{"python first", "", "/go", pythonFirst, frameworks, wantFrameworks},
		{"go first", "Makefile", "/go", goFirst, []types.Fact{bubbletea, cobra}, wantFrameworks},
		{"policy target with python first", "rules/project.mg", "/mangle", pythonFirst, frameworks, wantFrameworks},
		{"policy target with go first", "rules/project.mg", "/mangle", goFirst, frameworks, wantFrameworks},
		{"no project or target evidence", "", "", nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kernel := orderedProjectKernel{realKernel(t), tc.projectLanguages, tc.projectFrameworks}
			var compiled *prompt.CompilationContext
			compiler := &MockJITCompiler{CompileFunc: func(_ context.Context, cc *prompt.CompilationContext) (*prompt.CompilationResult, error) {
				compiled = cc.Clone()
				return &prompt.CompilationResult{Prompt: "Explain how the project is organized."}, nil
			}}
			executor := NewExecutor(kernel, &MockVirtualStore{}, &MockLLMClient{}, compiler, &MockConfigFactory{}, &MockTransducer{})
			intent := &perception.Intent{Verb: "/explain", Category: "/query", Target: tc.target}
			if _, err := executor.ProcessWithIntent(t.Context(), "Explain project organization", intent); err != nil {
				t.Fatal(err)
			}
			if compiled == nil {
				t.Fatal("turn did not compile a prompt")
			}
			if compiled.Language != tc.language {
				t.Errorf("compilation language = %q, want %q", compiled.Language, tc.language)
			}
			if !slices.Equal(compiled.Frameworks, tc.wantFrameworks) {
				t.Errorf("compilation frameworks = %v, want %v", compiled.Frameworks, tc.wantFrameworks)
			}
		})
	}
}

// The executor's stored session context reaches the layers that read it only
// from ctx; a caller's own attachment is left alone.
func TestExecutor_WithSessionContext(t *testing.T) {
	e := &Executor{}
	if got := types.GetSessionContext(e.withSessionContext(context.Background())); got != nil {
		t.Fatalf("an executor with no session context attached %+v", got)
	}
	stored := &types.SessionContext{DreamMode: true}
	e.SetSessionContext(stored)
	if got := types.GetSessionContext(e.withSessionContext(context.Background())); got != stored {
		t.Fatalf("the stored session context did not reach ctx: %+v", got)
	}
	caller := &types.SessionContext{}
	ctx := types.WithSessionContext(context.Background(), caller)
	if got := types.GetSessionContext(e.withSessionContext(ctx)); got != caller {
		t.Fatal("the caller's session context was replaced")
	}
}
