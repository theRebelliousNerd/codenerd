package chat

import (
	"context"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/prompt"
	"codenerd/internal/system"
)

// The prompt corpus gates 326 of its 918 atom entries on a language -- 113
// Mangle, 72 Go, and every TDD, debugging and refactoring methodology file.
// matchSelector fails closed on purpose: an atom that declares a constraint the
// context has no value for does not match, so a Go atom never leaks into a
// Python session.
//
// Fail-closed is right, and it is also why the missing half of the wire cost so
// much. CompilationContext.Language was set in exactly one place in the whole
// repository -- the `nerd init` scan -- and the interactive turn built its
// context from SessionContext.ExtraContext, which nothing ever gave a language
// to. So a third of the corpus could not be selected in a normal turn, and the
// symptom is not an error: it is a prompt that is quietly missing the Go advice
// while the agent works on Go.
//
// The workspace already knew. The world scan derives a project_language fact
// and asserts it into the kernel as a whole-snapshot property. Nothing
// downstream had ever read it back.
func TestSessionContextCarriesTheProjectLanguage(t *testing.T) {
	t.Parallel()
	m, _ := SetupLiveModel(t)
	if err := m.kernel.Assert(core.Fact{
		Predicate: "project_language",
		Args:      []any{core.MangleAtom("/go")},
	}); err != nil {
		t.Fatalf("assert project_language: %v", err)
	}

	sessionCtx := m.buildSessionContext(context.Background())
	if sessionCtx == nil {
		t.Fatal("buildSessionContext returned nil")
	}

	got := sessionCtx.ExtraContext["language"]
	if got != "/go" {
		t.Errorf("ExtraContext[\"language\"] = %q, want \"/go\".\n"+
			"Without it CompilationContext.Language stays empty and matchSelector "+
			"excludes every atom that declares a language -- a third of the corpus, "+
			"including the Go and Mangle methodology this session would be using.", got)
	}
	if cc := m.buildChatCompilationContext(); cc == nil || cc.Language != "/go" {
		t.Fatalf("chat compilation context = %v, want project language /go", cc)
	}
}

// A kernel with no scan yet must not invent a language. Guessing one is worse
// than having none: it would select another language's atoms and spend budget
// on advice for the wrong ecosystem, and unlike the empty case nothing about
// the prompt would look wrong.
func TestSessionContextOmitsLanguageWhenTheKernelHasNone(t *testing.T) {
	t.Parallel()
	m, _ := SetupLiveModel(t)
	sessionCtx := m.buildSessionContext(context.Background())
	if sessionCtx == nil {
		t.Fatal("buildSessionContext returned nil")
	}
	if got, ok := sessionCtx.ExtraContext["language"]; ok && got != "" {
		t.Errorf("ExtraContext[\"language\"] = %q with no project_language fact asserted; "+
			"an invented language selects the wrong ecosystem's atoms", got)
	}
	if cc := m.buildChatCompilationContext(); cc == nil || cc.Language != "" {
		t.Fatalf("chat compilation context = %v, want an unset project language", cc)
	}
}

// Frameworks are the language dimension's mirror image. matchSelector skips the
// framework check entirely when the context names none, so all 42
// framework-gated atoms stay eligible in every session regardless of project --
// and, more to the point, a project that IS built on bubbletea gets nothing
// favouring the bubbletea atoms over django's. The dimension contributes
// nothing in either direction until something fills it.
//
// `nerd init` writes project_framework into .nerd/profile.mg and chat loads that
// file at boot, so the fact was already there to be read.
func TestSessionContextCarriesProjectFrameworks(t *testing.T) {
	t.Parallel()
	m, _ := SetupLiveModel(t)

	for _, fw := range []string{"/cobra", "/bubbletea"} {
		if err := m.kernel.Assert(core.Fact{
			Predicate: "project_framework",
			Args:      []any{core.MangleAtom(fw)},
		}); err != nil {
			t.Fatalf("assert project_framework(%s): %v", fw, err)
		}
	}

	sessionCtx := m.buildSessionContext(context.Background())
	if sessionCtx == nil {
		t.Fatal("buildSessionContext returned nil")
	}

	// Sorted, so the prompt -- and the compilation cache key built from it --
	// is the same on every run rather than following kernel iteration order.
	got := sessionCtx.ExtraContext["frameworks"]
	if got != "/bubbletea,/cobra" {
		t.Errorf("ExtraContext[\"frameworks\"] = %q, want \"/bubbletea,/cobra\"", got)
	}
}

// project_framework facts reach ExtraContext["frameworks"] as a comma-joined list
// with no empty element, because prompt_assembler splits that value on commas.
func TestProjectFrameworksReachTheSessionContext(t *testing.T) {
	t.Parallel()
	m, _ := SetupLiveModel(t)

	if err := m.kernel.Assert(core.Fact{
		Predicate: "project_framework",
		Args:      []any{core.MangleAtom("/cobra")},
	}); err != nil {
		t.Fatalf("assert project_framework: %v", err)
	}

	sessionCtx := m.buildSessionContext(context.Background())
	if sessionCtx == nil {
		t.Fatal("buildSessionContext returned nil")
	}
	if got := sessionCtx.ExtraContext["frameworks"]; got != "/cobra" {
		t.Fatalf("frameworks = %q, want \"/cobra\"", got)
	}

	// prompt_assembler splits this value on commas, so a single value must not be wrapped in anything the split would not undo.
	if strings.Contains(sessionCtx.ExtraContext["frameworks"], ",,") {
		t.Error("frameworks value has an empty element; prompt_assembler would produce an empty tag")
	}
}

// projectContextKernel lets a test control the order and Go representation of
// the project facts while both model paths use the production query API.
type projectContextKernel struct {
	chatKernel
	rows map[string][]core.Fact
}

func (k projectContextKernel) Query(predicate string) ([]core.Fact, error) {
	if rows, ok := k.rows[predicate]; ok {
		return rows, nil
	}
	return k.chatKernel.Query(predicate)
}

func TestChatProjectLanguageUsesCanonicalFactsInThePrompt(t *testing.T) {
	m, _ := SetupLiveModel(t)
	goAtom := prompt.NewPromptAtom("test/project-go", prompt.CategoryMethodology, "Project language witness for Go.")
	goAtom.Languages, goAtom.IsMandatory = []string{"go"}, true
	pythonAtom := prompt.NewPromptAtom("test/project-python", prompt.CategoryMethodology, "Project language witness for Python.")
	pythonAtom.Languages, pythonAtom.IsMandatory = []string{"python"}, true
	corpus, err := prompt.LoadEmbeddedCorpus()
	if err != nil {
		t.Fatal(err)
	}
	compiler, err := prompt.NewJITPromptCompiler(
		prompt.WithKernel(system.NewKernelAdapter(m.kernel)),
		prompt.WithEmbeddedCorpus(prompt.NewEmbeddedCorpus(corpus.AppendAll([]*prompt.PromptAtom{goAtom, pythonAtom}))),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = compiler.Close() })
	m.jitCompiler = compiler

	projectKernel := projectContextKernel{chatKernel: m.kernel, rows: map[string][]core.Fact{}}
	m.kernel = projectKernel
	goFact := core.Fact{Predicate: "project_language", Args: []any{core.MangleAtom("/go")}}
	pythonFact := core.Fact{Predicate: "project_language", Args: []any{"/python"}}
	const projectLanguage = "project_language"
	for _, tc := range []struct {
		name           string
		facts          []core.Fact
		language       string
		want, excluded *prompt.PromptAtom
	}{
		{"python-first conflict", []core.Fact{pythonFact, goFact, goFact}, "/go", goAtom, pythonAtom},
		{"go-first conflict", []core.Fact{goFact, pythonFact, goFact}, "/go", goAtom, pythonAtom},
		{"single plain name", []core.Fact{{Predicate: projectLanguage, Args: []any{"python"}}}, "/python", pythonAtom, goAtom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projectKernel.rows[projectLanguage] = tc.facts
			sessionCtx := m.buildSessionContext(t.Context())
			if got := sessionCtx.ExtraContext["language"]; got != tc.language {
				t.Errorf("session project language = %q, want %q", got, tc.language)
			}
			cc := m.buildChatCompilationContext()
			if cc == nil {
				t.Fatal("chat compilation context is unavailable")
			}
			if cc.Language != tc.language {
				t.Errorf("chat project language = %q, want %q", cc.Language, tc.language)
			}
			compiled := m.articulationSystemPrompt()
			if !strings.Contains(compiled, tc.want.Content) || strings.Contains(compiled, tc.excluded.Content) {
				t.Errorf("chat prompt did not select only the %s language witness", tc.language)
			}
		})
	}
}

func TestChatProjectFrameworkOrderDoesNotChangeThePromptCache(t *testing.T) {
	m := newChatModelWithCompiler(t, "Explain the CLI and terminal UI", "/explain")
	const projectFramework = "project_framework"
	cobra := core.Fact{Predicate: projectFramework, Args: []any{core.MangleAtom("/cobra")}}
	bubbletea := core.Fact{Predicate: projectFramework, Args: []any{"/bubbletea"}}
	projectKernel := projectContextKernel{
		chatKernel: m.kernel,
		rows:       map[string][]core.Fact{projectFramework: {cobra, bubbletea, cobra}},
	}
	m.kernel = projectKernel
	want := []string{"/bubbletea", "/cobra"}
	ctx := m.buildChatCompilationContext()
	if ctx == nil {
		t.Fatal("chat compilation context is unavailable")
	}
	if !slices.Equal(ctx.Frameworks, want) {
		t.Errorf("chat frameworks in original order = %v, want %v", ctx.Frameworks, want)
	}
	if got := m.buildSessionContext(t.Context()).ExtraContext["frameworks"]; got != strings.Join(want, ",") {
		t.Errorf("session frameworks in original order = %q, want %v", got, want)
	}
	firstPrompt := m.articulationSystemPrompt()
	firstStats := m.jitCompiler.GetStats()
	if firstStats.TotalCompilations != 1 || firstPrompt == personaAlone() {
		t.Fatal("expected a JIT prompt compiled on the first call")
	}

	projectKernel.rows[projectFramework] = []core.Fact{bubbletea, cobra}
	if reordered := m.buildChatCompilationContext(); reordered == nil || reordered.Hash() != ctx.Hash() {
		t.Fatal("framework order changed the compilation context hash")
	}
	secondPrompt := m.articulationSystemPrompt()
	secondStats := m.jitCompiler.GetStats()
	if secondPrompt != firstPrompt || secondStats.CacheHits != firstStats.CacheHits+1 || secondStats.TotalCompilations != firstStats.TotalCompilations {
		t.Fatal("framework order prevented reuse of the compiled prompt")
	}
	t.Logf("both framework orders used the same compiled prompt (%d bytes)", len(firstPrompt))
}
