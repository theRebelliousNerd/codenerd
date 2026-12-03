// Package session implements the clean execution loop for codeNERD.
//
// This package replaces the shard-based architecture with a unified executor
// that relies entirely on JIT-compiled prompts and configs for specialization.
// The LLM is treated as the creative center; the executor just provides context,
// tools, and safety guardrails.
//
// Architecture:
//
//	User Input → Transducer → JIT Prompt → LLM → VirtualStore → Response
//
// No shards. No spawn. No factories. Clean.
package session

import (
	"codenerd/internal/approval"
	"codenerd/internal/experts"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"codenerd/internal/articulation"
	"codenerd/internal/broker"
	nerdconfig "codenerd/internal/config"
	working "codenerd/internal/context"
	"codenerd/internal/core"
	"codenerd/internal/evidence"
	"codenerd/internal/jit/config"
	"codenerd/internal/logging"
	"codenerd/internal/perception"
	"codenerd/internal/projectdoc"
	"codenerd/internal/prompt"
	"codenerd/internal/sessionlog"
	"codenerd/internal/tools"
	"codenerd/internal/turntime"
	"codenerd/internal/types"
	"codenerd/internal/usage"
)

// JITCompiler compiles prompt atoms for the current context.
type JITCompiler interface {
	Compile(ctx context.Context, compilationCtx *prompt.CompilationContext) (*prompt.CompilationResult, error)
}

// ConfigFactory creates EffectiveAgentRuntimeConfig from compilation results.
// The tool envelope is not part of that contract: compileConfig overlays
// turnDerivedTools, and a factory that listed tools would be a second catalog.
type ConfigFactory interface {
	Generate(ctx context.Context, result *prompt.CompilationResult, intents ...string) (*config.EffectiveAgentRuntimeConfig, error)
}

// SessionPersister stores session turn data for cross-session continuity.
type SessionPersister interface {
	StoreSessionTurn(sessionID string, turnNumber int, userInput, intentJSON, response, atomsJSON string) error
	StoreCompressedState(sessionID string, turnNumber int, stateJSON string, ratio float64) error
}

// InteractiveExecutiveGate is the mandatory capability for effectful tools a VirtualStore can expose
// to bring the Dreamer destructive-action gate and the post-action validator
// registry onto the interactive tool-execution path. The clean executor runs
// modular tools directly from its registry (modularTools), bypassing RouteAction, so without
// this seam those executive layers never fire on a live coding turn.
//
// The executor type-asserts e.virtualStore against this interface. When the
// store does not implement it (a nil store, a stub adapter), read-effect tools
// still run and every other effect is refused before execution
// ("mandatory executive gate unavailable", executeToolCall): the gate is
// mandatory, not a graceful fallback.
//
// Implemented by *core.VirtualStore (see virtual_store_interactive_gate.go).
type InteractiveExecutiveGate interface {
	// PreflightDestructiveToolCall runs the Dreamer safety simulation BEFORE a
	// destructive tool executes. A non-nil error means the action is unsafe and
	// must be blocked.
	PreflightDestructiveToolCall(ctx context.Context, actionID, toolName string, args map[string]any) error
	// ValidateInteractiveToolResult runs post-action validators AFTER the tool
	// executes, asserts validation facts to the kernel, and returns what the
	// pass established: verified, rejected, incomplete or unvalidated. A
	// rejection says the result is wrong, not that nothing changed.
	ValidateInteractiveToolResult(ctx context.Context, actionID, toolName string, args map[string]any, output string, success bool) types.ToolValidation
}

// warnInteractiveGateUnavailable logs the missing gate exactly once per
// executor lifetime. The flag gates the log, not the behavior: every
// non-read effect is refused without the gate (fail-closed, executeToolCall),
// and the single warning says why. Returns true when this call emitted the
// warning.
func (e *Executor) warnInteractiveGateUnavailable() bool {
	if e == nil {
		return false
	}
	if e.gateUnavailableWarned.CompareAndSwap(false, true) {
		logging.Get(logging.CategorySession).Warn("interactive executive gate unavailable: adapter %T does not implement it; effectful calls will be blocked", e.virtualStore)
		return true
	}
	return false
}

// interactiveGate returns the VirtualStore's executive gate when available.
// With no gate (store nil or adapter without the interface) it
// logs the one-time warning and reports unavailable. Both the pre-execution
// Dreamer preflight and the post-execution validation seams go through here
// so the warning fires once no matter which seam is hit first.
func (e *Executor) interactiveGate() (InteractiveExecutiveGate, bool) {
	if e == nil || e.virtualStore == nil {
		e.warnInteractiveGateUnavailable()
		return nil, false
	}
	if gate, ok := e.virtualStore.(InteractiveExecutiveGate); ok && gate != nil {
		return gate, true
	}
	e.warnInteractiveGateUnavailable()
	return nil, false
}

// Executor implements the clean execution loop.
// It replaces all hardcoded shard logic with JIT-driven behavior.
type Executor struct {
	mu                       sync.RWMutex
	generatedAuthorizationMu sync.Mutex
	generatedAuthorizations  map[string]*generatedAuthorizationLease
	generatedLiveScope       string
	generatedScopeSession    string
	// unlearnedExchanges counts the turns finished since the taxonomy critic
	// last read a window (learningWindowDue). Guarded by mu.
	unlearnedExchanges int

	// Core dependencies
	kernel       types.Kernel
	virtualStore types.VirtualStore
	llmClient    types.LLMClient

	// plannerClient serves turns the kernel derives as reasoning-intensive
	// (intent_requires_reasoning_model/1). Nil means every turn stays on
	// llmClient, which is the behaviour when no planner slot is configured.
	plannerClient types.LLMClient

	// reasoningVerbCache memoizes the kernel's reasoning-model verdict per
	// intent verb. The verb set is tiny and the policy is static for the life
	// of the process, so this turns a per-turn Mangle query into one query per
	// distinct verb. map[string]bool.
	reasoningVerbCache sync.Map

	// JIT components
	jitCompiler   JITCompiler
	configFactory ConfigFactory
	// rolePrompts compiles the system prompt of the model calls a turn makes
	// that are not the persona's own, such as the build critic
	// (role_prompts.go). Nil means those calls report
	// types.ErrRolePromptUnavailable.
	rolePrompts types.RolePromptCompiler

	// Perception
	transducer perception.Transducer

	// Tool registries (dual-registry Piggyback++ architecture)
	// ouroborosRegistry holds Ouroboros-generated compiled binary tools
	ouroborosRegistry *core.ToolRegistry
	// modular is the registry of Go-handler tools this executor offers and
	// dispatches; nil means tools.Global() (modularTools). It
	// used to be read as tools.Global() at every site, so the only way to
	// run an executor over another tool set was to swap the process-wide
	// registry, and every test that did so had to run alone.
	modular atomic.Pointer[tools.Registry]

	// Context management
	conversationHistory []perception.ConversationTurn
	sessionContext      *types.SessionContext

	// Session persistence
	sessionPersister SessionPersister
	sessionID        string

	// usageTracker is the process-wide usage meter (shared handle over
	// usage.json). SnapshotTurnUsage reads per-session spend through the
	// context, so ProcessWithIntent tags its ctx with this tracker via
	// meteredContext; without it every turn_cost delta reads zero.
	usageTracker *usage.Tracker

	// toolMeter receives every tool offer and call (tool_meter.go). Nil
	// records nothing.
	toolMeter types.ToolMeter

	// Configuration
	config ExecutorConfig

	// Precompiled EffectiveAgentRuntimeConfig (injected by SubAgent)
	EffectiveAgentRuntimeConfig *config.EffectiveAgentRuntimeConfig

	// projectDoc is the workspace's parsed nerd.md, or nil. Used only to render
	// instructions into the prompt; enforcement reads the kernel.
	projectDoc *projectdoc.Document
	// projectModules are the workspace's module nerd.md documents (every
	// nerd.md below the root). Their bodies are a directory's contributor
	// guidance, rendered for a turn whose target lies under the directory
	// (module_guidance.go); their frontmatter is in the kernel like the root's.
	projectModules []*projectdoc.Document

	// issueRetriever runs the kernel-gated retrieval pass for a turn, or nil.
	// See issue_retrieval.go.
	issueRetriever IssueRetriever

	// fileContext is the holographic per-file context provider, or nil. Used only
	// to render file-targeted context into the prompt. Narrow interface so no
	// import of internal/world is needed and no import cycle is possible.
	fileContext  FileContextProvider
	workingScope string
	// workingScopes are the working scopes this executor opened an archive
	// for (one per shard it ran a loop as): what RetireWorkingScopes hands
	// back to the retention policy when the executor's task is over.
	workingScopes map[string]struct{}

	// codeElements parses the file a turn is looking at into the CodeDOM fact
	// layer, and codedom is what this run has put there. Narrow interface for
	// the same reason fileContext is one. See codedom_scope.go.
	codeElements CodeElementSource
	codedom      *codedomScope

	// turnCreatedSources and turnCreatedTests are the Go files this turn
	// created, as recordGoFileCreations saw them: a source, and a test with
	// the source it pairs with. They are this executor's own record; nothing
	// reaches the shared kernel until the turn's verdict is asked, when
	// assertTurnEvidence asserts them keyed by the turn. Managed under mu and
	// cleared by checkHollowSuccess, which runs on every path including an
	// errored turn (TestErroredTurnStillClosesAndRetractsItsFacts).
	turnCreatedSources []string
	turnCreatedTests   [][2]string

	// turnFacts is every kernel fact this turn's verdict asserted -- the
	// turn-keyed evidence and the session-global build_state/test_state the
	// same gates write -- and cleanupTurnFacts retracts exactly these on every
	// path. Nothing else is ever retracted: the kernel is shared with every
	// executor CloneForTask made and with the world scanner, and their facts
	// are not this turn's to clear (external audit F1, 2026-09-19).
	turnFacts []types.Fact

	// gateUnavailableWarned ensures the "interactive executive gate
	// unavailable" warning is logged exactly once per executor lifetime, no
	// matter how many turns hit the fail-open fallback. The flag gates the
	// log, not the behavior: ungated calls still proceed unsimulated.
	gateUnavailableWarned atomic.Bool

	// learningsOnce ensures HydrateLearnings runs exactly once per executor
	// lifetime (first Process call); per-turn session context hydrates on
	// every turn via hydrateMemory.
	learningsOnce sync.Once

	// turnRecorder is the optional learning sink every finished turn is
	// reported to (see executor_learning.go). Nil by default, so an executor
	// with nothing wired in behaves as it did before the seam existed.
	turnRecorder TurnRecorder
	// learningPolicy, when set, decides per shard type whether a turn is
	// handed to turnRecorder at all (the shard profile's enable_learning).
	// Nil records every turn.
	learningPolicy func(shardType string) bool
	// shardLearnings is the persona learning store a finished turn records
	// what it taught into (executor_shard_learning.go); nil records nothing.
	shardLearnings ShardLearningSaver
	// shardProfileContext, when set, attaches the persona's configured profile
	// (model, provider, sampling) to the turn's context.
	shardProfileContext ShardProfileContext

	// contextFeedbackRecorder receives the model's rating of the context it
	// was given; pendingContextFeedback holds that rating between the
	// piggyback parse and persistTurn, where the turn number and manifest are
	// available. Both under mu.
	contextFeedbackRecorder ContextFeedbackRecorder
	pendingContextFeedback  *articulation.ContextFeedback

	// approvals is the process's human-approval broker (human_approval.go).
	// Nil, or a broker with no host attached, leaves every approvable denial
	// a refusal.
	approvals *approval.Broker
	// reportJudge reads a turn's final report with Jev for the /finish round
	// and the closure audit (finish_round.go). Nil: no /finish push-back, and
	// the closure audit asks the main model.
	reportJudge *ReportJudge
	// stepReader reads a planned step's change for the technologies it will
	// write (Jev, typesafe.step_technologies) before the step's experts are
	// selected (expert_step_reading). Nil: the file's imports decide.
	stepReader experts.StepReader
	// pinJudge reads whether a change the turn's tests do not notice would be
	// observable at all (typesafe.pin_equivalence, pin_classify.go). Nil: no
	// change is classified not pinnable.
	pinJudge PinEffectJudge
	// expertConsultant runs the shard-agent consultations the kernel derives
	// for a turn (expert_spawn, policy/shard_experts.mg): the JITExecutor's
	// SpawnConsultation, the machinery chat consultations use. Nil: the turn
	// runs on the pushed knowledge alone and says which consultations it
	// could not run (expert_spawn.go).
	expertConsultant ExpertConsultant
	// consultAttempts retains outcomes and file measurements for failure
	// escalation (consult_route.go). Shared with task clones; no answer bodies.
	consultAttempts *consultHistory
	// consultEscalation applies the stronger consultation profile; nil when
	// the configuration names none (SetConsultEscalation).
	consultEscalation func(context.Context) context.Context
}

// Generated duplicates retain one exact pending authorization until the last
// admitted caller leaves, even if another caller disconnects while it runs.
type generatedAuthorizationLease struct {
	identity   string
	references int
	cleanup    []func()
}

func (e *Executor) generatedScope() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.generatedLiveScope == "" || e.generatedScopeSession != e.sessionID {
		e.generatedScopeSession = e.sessionID
		e.generatedLiveScope = fmt.Sprintf("%s/live-%d-%p", e.sessionID, time.Now().UnixNano(), e)
	}
	return e.generatedLiveScope
}

// ExecutorConfig holds configuration for the executor.
//
// It carries no count of tool calls or tool-loop rounds. Until 2026-09-18 it
// held MaxToolCalls, MaxToolIterations, ProgressDrivenTools,
// AdaptiveToolBudget, ToolIterationExtensionSize, MaxToolIterationExtensions
// and ToolLoopRepeatThreshold. The tool loop now continues while the working
// policy derives no stop, so the only time bounds left here are a single
// tool execution's (ToolTimeout) and the tail kept for a final answer when the
// user gave the turn a deadline (FinalAnswerReserve) — a count of calls was
// never a fact about whether the task was done, and neither is a wall clock
// on a repair episode (RepairWallClock, removed 2026-09-19).
type ExecutorConfig struct {
	// ToolTimeout is the maximum time for a single tool execution.
	ToolTimeout time.Duration

	// LSPTimeout bounds one language-server diagnostic request
	// (session.lsp_timeout). Zero takes the section's default.
	LSPTimeout time.Duration
	// TestSelectionTimeout bounds the importer gate's test-selection
	// analysis (session.test_selection_timeout).
	TestSelectionTimeout time.Duration

	// Working is the working section of .nerd/config.json: the spans the
	// working policy decides a tool loop's regime, steering, stop and finalize
	// with. Zero fields take the section's defaults.
	Working nerdconfig.WorkingConfig

	// RepairMaxAttempts bounds one build/test repair episode
	// (session.repair_max_attempts). Zero takes the section's default;
	// repair is always bounded.
	RepairMaxAttempts int

	// RepairDiffFileBytes and RepairDiffTurnBytes bound the turn diff a
	// repair round is shown, per file and in all
	// (session.repair_diff_file_bytes / repair_diff_turn_bytes). Zero takes
	// the section's default.
	RepairDiffFileBytes int
	RepairDiffTurnBytes int

	// PinRepairMaxAttempts and PinGateSharePercent bound the pinning gate's
	// repair rounds and its wall-clock share of what the turn had left when
	// the gate began (session.pin_repair_max_attempts,
	// session.pin_gate_share_percent; repair_episode.mg). Zero takes the
	// section's default.
	PinRepairMaxAttempts int
	PinGateSharePercent  int

	// StepPlanMinSites is how many edit sites a write-oriented brief must
	// name before the executive spends a planning call on it; the policy
	// reads it as config_param(/session_step_plan_min_sites)
	// (turn_needs_step_plan). StepPlanMaxSteps bounds a plan, and
	// StepPlanTimeout one planning request. Zero takes the section's default.
	StepPlanMinSites int
	StepPlanMaxSteps int
	StepPlanTimeout  time.Duration

	// FinalAnswerReserve keeps the tail of a deadline-bound turn available for
	// one tool-free completion. Ordinary tool exploration is cancelled at the
	// deadline minus this reserve so a progressing review cannot consume its
	// entire operation budget and exit without a verdict. When the remaining
	// turn budget is shorter than twice this value, half of the remainder is
	// reserved instead. Zero falls back to the default.
	FinalAnswerReserve time.Duration

	// EnableSafetyGate enables constitutional safety checks.
	EnableSafetyGate bool

	// TokenBudget is the JIT prompt compilation budget passed via
	// CompilationContext. The old hardcoded 8192 was choking spawned
	// shards: when the user's context_window.max_tokens was 1M, the
	// compiler had to drop mandatory atoms (defensive_patterns,
	// behavior_changes, etc.) just to fit prompts into a tiny 8K window.
	// Zero falls back to DefaultTokenBudget at use time, which is set
	// generously for modern long-context models. Callers that load a
	// UserConfig should derive this from
	// ContextWindow.MaxTokens / appropriate fraction.
	TokenBudget int

	// VerifyBuildAfterEdits compiles the workspace after a turn that wrote Go
	// files, and gives the model one round to fix the build with the compiler's
	// output if it broke. See internal/session/build_verify.go.
	//
	// Default ON. codeNERD shipped four compile errors and reported
	// task_status(/manual_instruction, /complete) with exit 0 before this
	// existed; an agent that cannot be trusted to compile its own edits cannot
	// be left unattended.
	VerifyBuildAfterEdits bool

	// VerifyTestsAfterEdits runs `go test` on the packages a turn touched and
	// gives the model one round to fix them if they fail. See
	// internal/session/test_verify.go.
	//
	// Default ON, and deliberately separate from VerifyBuildAfterEdits: they
	// answer different questions. Compiling proves the code parses and type-
	// checks; it proves nothing about whether the code does what it is supposed
	// to. A turn can ship a green build and a broken program.
	VerifyTestsAfterEdits bool

	// CriticReviewAfterEdits runs one adversarial review of the code a turn
	// wrote and, on a high or medium finding, one advisory round to respond.
	// See verifyAndUpliftWithCritic.
	//
	// Default ON, but unlike the other two this gate can never fail a turn. The
	// build and test gates are backed by a compiler and a test runner, which
	// have no opinions. This one is a model reviewing a model, and it will
	// sometimes be confidently wrong — a critic that can fail a turn on a
	// hallucinated defect costs more than it saves.
	CriticReviewAfterEdits bool

	// AuditFinalReport reads the final report of a turn that wrote for an
	// admission that the work is unfinished (auditFinalReport). Like the
	// critic it is a model's reading, and it can only withhold /done, never
	// grant it.
	AuditFinalReport bool

	// WorkspaceRoot is the directory the verification build runs in. When empty
	// the Executor resolves the workspace itself rather than silently skipping
	// verification — see workspaceForVerification.
	WorkspaceRoot string

	// HistoryTurnWindow caps how many prior conversation messages reach the
	// generating model. 6 messages = 3 user/assistant exchanges. 0 disables
	// multi-turn memory (prior turns reach perception only, the pre-fix
	// behaviour). Negative is treated as disabled.
	HistoryTurnWindow int

	// HistoryCharBudget caps the total characters of prior-turn text sent to
	// the generating model. Oldest turns are dropped first, never splitting a
	// pair, so a trimmed window always ends on a complete exchange. Zero or
	// negative takes the section's default (session.history_char_budget).
	HistoryCharBudget int
}

// DefaultTokenBudget is the prompt-compilation budget used when no
// ExecutorConfig/SpawnerConfig override is set. 65,536 tokens is a
// safe sub-agent default that survives on Claude/Gemini/GPT context
// windows ≥128K and still leaves headroom for response + tool I/O.
const defaultTokenBudgetFallback = 65536

// DefaultTokenBudget is the prompt-compilation allowance for a session turn.
//
// It was a bare const at 65536 — a number chosen conservatively because nothing
// in the codebase could tell what the real window was or who else was spending
// it. It now derives from the one ledger, taking half the enforced window and
// leaving the rest for the context block, the history, and the tool schemas
// that share it.
func DefaultTokenBudget() int {
	return broker.Default().PromptBudget(0.5, defaultTokenBudgetFallback)
}

// defaultSemanticTopK matches the value NewCompilationContext applies. This
// path builds the CompilationContext as a literal, so it gets no defaults from
// that constructor and must supply its own — a zero here reaches
// VectorSearcher.Search as topK=0.
const defaultSemanticTopK = 20

// DefaultExecutorConfig is the executor's config for the `session`
// section's defaults (config.DefaultSessionConfig). A boot builds it from the
// user's file instead (ExecutorConfigFrom).
func DefaultExecutorConfig() ExecutorConfig {
	return ExecutorConfigFrom(defaultSessionPolicy, nerdconfig.DefaultWorkingConfig())
}

// NewExecutor creates a new executor with the given dependencies.
func NewExecutor(
	kernel types.Kernel,
	virtualStore types.VirtualStore,
	llmClient types.LLMClient,
	jitCompiler JITCompiler,
	configFactory ConfigFactory,
	transducer perception.Transducer,
) *Executor {
	logging.Session("Creating new Executor")

	return &Executor{
		kernel:              kernel,
		virtualStore:        virtualStore,
		llmClient:           llmClient,
		jitCompiler:         jitCompiler,
		configFactory:       configFactory,
		transducer:          transducer,
		conversationHistory: make([]perception.ConversationTurn, 0),
		config:              DefaultExecutorConfig(),
		consultAttempts:     newConsultHistory(),
	}
}

// SetModularTools makes reg the registry of Go-handler tools this executor
// offers and dispatches, in place of tools.Global(). A nil reg is refused:
// an executor with no modular registry has no defined tool set.
func (e *Executor) SetModularTools(reg *tools.Registry) {
	if reg == nil {
		panic("session: SetModularTools(nil)")
	}
	e.modular.Store(reg)
}

// modularTools is the registry SetModularTools installed. An executor that
// was given none -- the zero value included -- uses tools.Global(), the
// registry production boot fills.
func (e *Executor) modularTools() *tools.Registry {
	if reg := e.modular.Load(); reg != nil {
		return reg
	}
	return tools.Global()
}

// SetPlannerClient installs the high-reasoning client used for turns the
// kernel derives as reasoning-intensive. Passing nil (or the same client as
// llmClient) leaves every turn on the default client.
func (e *Executor) SetPlannerClient(c types.LLMClient) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c == e.llmClient {
		c = nil
	}
	e.plannerClient = c
}

// llmForVerb resolves which client serves this turn. Callers must resolve ONCE
// per turn and thread the result through the whole tool loop: the initial
// generation and its tool-result follow-ups share a conversation history, so
// splitting them across two models would feed one vendor's tool_use IDs to
// another.
func (e *Executor) llmForVerb(verb string) types.LLMClient {
	e.mu.RLock()
	base, planner := e.llmClient, e.plannerClient
	e.mu.RUnlock()

	if planner == nil || !e.intentRequiresReasoningModel(verb) {
		return base
	}
	logging.SessionDebug("Routing %q to the planner LLM slot", verb)
	return planner
}

// servingIdentity reports the provider and model that will serve this verb's
// turn, for prompt-atom pinning.
//
// It routes through llmForVerb rather than reading the main client directly,
// because a verb the kernel derives as reasoning-intensive is served by the
// planner slot -- frequently a different vendor entirely. Compiling the prompt
// against the main client's identity would pin-match atoms for a model that
// never sees them, and block the ones the planner actually needs.
//
// A client that does not implement types.ModelIdentifier yields empty strings,
// which leaves every pinned atom blocked (the dimensions are fail-closed) while
// unpinned atoms are unaffected. That is logged, because the symptom otherwise
// is a quietly smaller prompt.
func (e *Executor) servingIdentity(ctx context.Context, verb string) (provider, model string) {
	return clientIdentity(e.servingClient(ctx, verb))
}

// servingClient is the client this verb's calls under ctx are sent to: the
// tier llmForVerb picks, resolved through its scheduler for ctx (a shard
// profile's provider or model routes the call to another client). Prompt
// pinning, the input budget and the turn record read it, so they name the
// model dispatch uses rather than the slot's.
func (e *Executor) servingClient(ctx context.Context, verb string) types.LLMClient {
	return resolveServing(ctx, e.llmForVerb(verb))
}

// resolveServing is client as a call under ctx resolves it
// (types.ClientResolver anywhere in its decorator chain). A client that does
// not reroute, or a route that cannot be built, leaves client: the call itself
// then fails by name at dispatch.
func resolveServing(ctx context.Context, client types.LLMClient) types.LLMClient {
	if client == nil {
		return nil
	}
	var resolver types.ClientResolver
	broker.Walk(client, func(layer types.LLMClient) bool {
		if r, ok := layer.(types.ClientResolver); ok {
			resolver = r
			return false
		}
		return true
	})
	if resolver == nil {
		return client
	}
	routed, ok, err := resolver.ClientFor(ctx)
	if err != nil {
		logging.Get(logging.CategorySession).Warn("the turn's serving client cannot be resolved; preparing against the slot's client, and its calls will fail: %v", err)
		return client
	}
	if !ok || routed == nil {
		return client
	}
	return routed
}

// applyServing points cc at the client serving verb under ctx: its identity
// pins the atoms and its input cap bounds the prompt's budget.
func (e *Executor) applyServing(ctx context.Context, verb string, cc *prompt.CompilationContext) {
	client := e.servingClient(ctx, verb)
	cc.TokenBudget = e.inputBudgetFor(broker.InputWindow(client)).tokens
	// Both dimensions are fail-closed regime dimensions in jit_compiler.mg:
	// a context that leaves them empty blocks every pinned atom rather than
	// admitting them all.
	cc.Provider, cc.Model = clientIdentity(client)
}

// clientIdentity is the provider and model client reports through
// types.ModelIdentifier anywhere in its decorator chain (servingIdentity).
func clientIdentity(client types.LLMClient) (provider, model string) {
	if client == nil {
		return "", ""
	}

	var identifier types.ModelIdentifier
	broker.Walk(client, func(layer types.LLMClient) bool {
		if id, ok := layer.(types.ModelIdentifier); ok {
			identifier = id
			return false
		}
		return true
	})
	if identifier == nil {
		logging.SessionDebug(
			"LLM client %T does not report a model identity; provider/model-pinned prompt atoms will be skipped this turn",
			client)
		return "", ""
	}

	provider, model = identifier.ModelIdentity()
	logging.SessionDebug("Compiling prompt for provider=%q model=%q", provider, model)
	return provider, model
}

// intentRequiresReasoningModel asks the kernel whether this verb's turn should
// be served by the reasoning tier. The decision lives in the policy corpus
// (delegation.mg → intent_requires_reasoning_model/1); this helper only asks.
//
// A missing kernel or a failed query answers false, which routes the turn to
// the cheap client. That is the safe direction for cost but the wrong one for
// quality, so a query failure is logged at Warn rather than swallowed —
// otherwise a broken policy corpus would silently demote every planning turn.
func (e *Executor) intentRequiresReasoningModel(verb string) bool {
	verb = strings.TrimSpace(verb)
	if verb == "" {
		return false
	}
	if cached, ok := e.reasoningVerbCache.Load(verb); ok {
		return cached.(bool)
	}
	if isConsultIntentVerb(verb) {
		e.reasoningVerbCache.Store(verb, false)
		return false
	}
	if e.kernel == nil {
		return false
	}

	// Intent verbs arrive as Mangle atoms already ("/review", "/campaign"), so
	// they need no quoting — but an invalid atom would become query source, so
	// reject anything unexpected rather than interpolate it.
	if !validMangleVerb(verb) {
		logging.SessionDebug("intentRequiresReasoningModel: %q is not an atom, defaulting to false", verb)
		e.reasoningVerbCache.Store(verb, false)
		return false
	}

	facts, err := e.kernel.Query(fmt.Sprintf("intent_requires_reasoning_model(%s)", verb))
	if err != nil {
		logging.Get(logging.CategorySession).Warn(
			"intentRequiresReasoningModel(%s) query failed: %v — turn stays on the default LLM slot", verb, err)
		return false
	}
	requires := len(facts) > 0
	e.reasoningVerbCache.Store(verb, requires)
	return requires
}

// SetSessionContext sets the session context for dream mode and shared state.
func (e *Executor) SetSessionContext(ctx *types.SessionContext) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sessionContext = ctx
}

// CloneForTask returns a fresh executor sharing this executor's dependencies
// (kernel, store, clients, compilers) but with ISOLATED per-run state: empty
// conversation history, no session context, no turn persistence.
//
// Inline task execution used to run directly on the shared session executor,
// which (a) was not thread-safe (SetSessionContext races) and (b) appended
// every delegated task and its output to the session's conversation history,
// contaminating perception and articulation context for unrelated later
// turns. Cloning costs one struct allocation and removes both failure modes.
func (e *Executor) CloneForTask() *Executor {
	e.mu.RLock()
	defer e.mu.RUnlock()

	clone := NewExecutor(e.kernel, e.virtualStore, e.llmClient, e.jitCompiler, e.configFactory, e.transducer)
	clone.config = e.config
	clone.ouroborosRegistry = e.ouroborosRegistry
	clone.modular.Store(e.modular.Load())
	clone.sessionID = e.sessionID
	clone.usageTracker = e.usageTracker
	clone.toolMeter = e.toolMeter
	clone.plannerClient = e.plannerClient
	clone.rolePrompts = e.rolePrompts
	clone.projectDoc = e.projectDoc
	clone.projectModules = e.projectModules
	clone.fileContext = e.fileContext
	// A delegated task is exactly the turn a retrieval brief is for: the
	// clone is what a `nerd fix` runs on.
	clone.issueRetriever = e.issueRetriever
	// turnRecorder IS inherited, and it is the one place where inheriting
	// differs from sessionPersister on purpose. Persistence is session
	// bookkeeping, which a delegated task has no business writing into. The
	// learning sink is the opposite: delegated tasks ARE the work — a campaign
	// is thousands of them and a chat turn is a handful — so an executor clone
	// that dropped the recorder would leave the system learning only from the
	// paths a human happens to be watching.
	clone.turnRecorder = e.turnRecorder
	clone.learningPolicy = e.learningPolicy
	clone.shardLearnings = e.shardLearnings
	clone.shardProfileContext = e.shardProfileContext
	// Same reasoning for the context rating: a delegated task compiles its own
	// prompt, so its verdict on that prompt is exactly as informative as a
	// chat turn's.
	clone.contextFeedbackRecorder = e.contextFeedbackRecorder
	// Same workspace, same CodeDOM fact layer. This clone is the executor a
	// `nerd fix` turn actually runs on (task_executor.go: executeObserved
	// calls CloneForTask), so a provider missing here is missing from every
	// delegated task -- which is what happened: the layer was wired onto the
	// session executor and the spawner, measured dark on the next run because
	// neither is what does the work.
	clone.codeElements = e.codeElements
	// A delegated task's approvable denial reaches the same person through
	// the same broker; a clone without it would refuse what the session
	// would ask about.
	clone.approvals = e.approvals
	// A delegated task's report is read the same way, so its unfinished
	// work is pushed back too (finish_round.go).
	clone.reportJudge = e.reportJudge
	clone.stepReader = e.stepReader
	clone.pinJudge = e.pinJudge
	// A delegated task is where a fix runs: the shard agents the kernel
	// routes to it are consulted from the clone.
	clone.expertConsultant = e.expertConsultant
	// Failure history follows delegated tasks for escalation. Completed
	// answers have no evidence receipts and are not reused across results.
	clone.consultAttempts = e.consultAttempts
	clone.consultEscalation = e.consultEscalation
	// Deliberately NOT copied: conversationHistory, sessionContext,
	// sessionPersister (task runs must not be recorded as session turns),
	// EffectiveAgentRuntimeConfig (set per task by the caller).
	// sessionID IS inherited so audit boundaries correlate the task with its
	// parent session; without a persister the clone still records nothing.
	// Per-workspace context (projectDoc, fileContext) IS inherited because a
	// delegated task acts on the same workspace as the session that spawned it.
	return clone
}

// SetConfig updates the executor configuration.
func (e *Executor) SetConfig(cfg ExecutorConfig) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.config = cfg
}

// configSnapshot returns one coherent executor configuration. SetConfig is
// legal after construction and is used by campaign/e2e surfaces; every runtime
// read must therefore go through the same lock rather than racing a multi-field
// struct assignment.
func (e *Executor) configSnapshot() ExecutorConfig {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.config
}

// SetAgentConfig injects a pre-compiled agent config, bypassing JIT config compilation.
func (e *Executor) SetAgentConfig(cfg *config.EffectiveAgentRuntimeConfig) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.EffectiveAgentRuntimeConfig = cfg
}

// SetHistory sets the conversation history.
func (e *Executor) SetHistory(history []perception.ConversationTurn) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.conversationHistory = make([]perception.ConversationTurn, len(history))
	copy(e.conversationHistory, history)
}

// SetOuroborosRegistry sets the Ouroboros tool registry for generated tools.
// This enables Piggyback++ to include Ouroboros-generated tools in the catalog.
// A nil registry clears the slot instead of panicking so non-TUI boot paths
// that have no generated tools yet can still call this unconditionally.
func (e *Executor) SetOuroborosRegistry(registry *core.ToolRegistry) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ouroborosRegistry = registry
	if registry == nil {
		return
	}
	logging.Session("Ouroboros registry configured with %d tools", len(registry.ListTools()))
}

// OuroborosRegistry returns the configured Ouroboros tool registry, or nil
// when no generated-tool registry has been wired (e.g. before boot).
func (e *Executor) OuroborosRegistry() *core.ToolRegistry {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.ouroborosRegistry
}

// SetSessionPersister sets the store for persisting session turns.
// When set, each Process() call records the turn for cross-session continuity.
func (e *Executor) SetSessionPersister(persister SessionPersister) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sessionPersister = persister
}

// memoryStore is where a promoted preference and a stored vector land: the
// session's persister when it is the knowledge store (production passes the
// LocalStore), else nothing, and ApplyMemoryOperation reports the operation
// it could not persist.
func (e *Executor) memoryStore() working.MemoryStore {
	e.mu.RLock()
	persister := e.sessionPersister
	e.mu.RUnlock()
	if store, ok := persister.(working.MemoryStore); ok && store != nil {
		return store
	}
	return nil
}

// SetSessionID sets the session identifier for turn persistence.
func (e *Executor) SetSessionID(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sessionID = id
}

// SessionID returns the session identifier used for turn persistence and
// audit boundaries. Empty means the executor falls back to "default".
func (e *Executor) SessionID() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.sessionID
}

// SetUsageTracker installs the process-wide usage meter this executor's turns
// read through meteredContext. Nil-safe: a nil tracker clears the slot so
// boot paths without metering keep the previous zero-cost behaviour instead
// of panicking.
func (e *Executor) SetUsageTracker(t *usage.Tracker) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.usageTracker = t
}

// meteredContext returns ctx carrying this executor's usage tracker so
// snapshotTurnUsage can read the session's spend. A tracker already present
// on ctx wins (callers that tag their own context keep it); a nil executor
// or a nil owned tracker leaves ctx unchanged.
func (e *Executor) meteredContext(ctx context.Context) context.Context {
	if usage.FromContext(ctx) != nil {
		return ctx
	}
	if e == nil {
		return ctx
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.usageTracker == nil {
		return ctx
	}
	return usage.NewContext(ctx, e.usageTracker)
}

// shardUsageScopeKey marks an explicitly named task boundary. Perception may
// classify its work, but must not rename the worker or consult that owns it.
type shardUsageScopeKey struct{}

// withShardUsage establishes the active persona's accounting scope, independently
// of model selection and lifecycle type (ephemeral/persistent). Nested work must
// replace the parent's identity; a turn inside a named worker keeps that name.
func withShardUsage(ctx context.Context, verb, name string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if name == "" {
		if scoped, _ := ctx.Value(shardUsageScopeKey{}).(bool); scoped {
			return ctx
		}
	} else {
		ctx = context.WithValue(ctx, shardUsageScopeKey{}, true)
	}
	shardType := strings.TrimPrefix(perception.GetShardTypeForVerb(verb), "/")
	if shardType == "" || shardType == "none" {
		shardType = turnUserAgent(verb)
	}
	if shardType == "" {
		if name == "" {
			return ctx
		}
		shardType = name
	}
	if name == "" {
		previousName, previousType := usage.ShardFromContext(ctx)
		if previousType == shardType && previousName != "" {
			name = previousName
		} else {
			name = shardType
		}
	}
	return usage.WithShardContext(ctx, name, shardType, usage.SessionIDFromContext(ctx))
}

// ExecutionResult holds the result of processing user input.
type ExecutionResult struct {
	// Acceptance is populated only by caller-authorized, revision-bound checks.
	Acceptance *evidence.Report
	// lastWriteTool is the write tool whose edit the turn has not yet had
	// verified: a build or test call is charged to it as the verification it
	// made necessary (tool_meter.go).
	lastWriteTool string
	BuildCheck    BuildVerification
	// BuildForeignPackages are the packages a failing build named whose
	// failure this turn cannot have caused (turn_build_failure_foreign).
	// Empty when the build passed, was attributed, or was not measured.
	// Captured from the kernel before cleanupTurnFacts retracts the rows,
	// because the turn text names them after the facts are gone.
	BuildForeignPackages []string
	TestCheck            TestVerification
	// FinalTestCheck is the fix closure's whole-suite measurement. Nil before
	// closure; an unavailable or withheld final check is not a narrow pass.
	// Keep it separate so coverage and repair records retain their own scope.
	FinalTestCheck *TestVerification
	// ImporterCheck is the test run of the packages that import what this
	// turn wrote. It is that run's measurement, not a merged verdict: the
	// /test rule reads it beside TestCheck. The zero value means this turn
	// did not run that check.
	ImporterCheck TestVerification
	// VetCheck is `go vet` over the packages the turn wrote, judged on the
	// turn's own files: a finding in a file the turn did not touch is not
	// this turn's evidence.
	VetCheck BuildVerification
	// PinCheck is the pinning gate (pin_gate.go): whether each function the
	// turn changed, taken out on its own, makes a test the turn wrote fail.
	// Measured only for a turn the policy says owes it (/pinned).
	PinCheck BuildVerification
	// PinAdvisory names the decisions inside the change that no test the turn
	// wrote distinguishes (condition_units.go). Recorded and handed to the
	// model, never charged: a forced guard can be unanswerable.
	PinAdvisory []string
	// PinNotPinnable names the changes and decisions the kernel classified
	// not pinnable (turn_pin_not_pinnable), each with its evidence; they are
	// dropped from what the pin gate and the survivors round ask for.
	PinNotPinnable []string
	// pinUnpinned and pinSurvived are the units behind the pin gate's
	// unpinned list and PinAdvisory, for classification (pin_classify.go).
	pinUnpinned, pinSurvived []pinUnit
	// ElementUncovered names the changed elements (turn_changed_element refs)
	// whose statement blocks the coverage run shows and never executed
	// (turn_element_coverage.go). Set by narrowToChangedLines; nil when no
	// coverage run measured the turn.
	ElementUncovered []string
	// ElementMeasured names the changed elements whose span holds at least
	// one statement block in the same profile, executed or not. An element
	// with no statements, or a file the profile does not mention, is absent.
	// Set beside ElementUncovered from the one profile walk; nil when that
	// walk did not run.
	ElementMeasured       []string
	ChecksSnapshot        string
	ChangeStage           string
	acceptanceTransaction *evidence.Transaction
	// Response is the text response to show the user.
	Response string

	// Intent is the parsed user intent.
	Intent perception.Intent

	// ToolCallsExecuted is the number of tool calls made.
	ToolCallsExecuted int

	// SuccessfulToolCalls counts tool calls that completed without an execution,
	// safety, validation, or budget error. Hollow-success checks use this rather
	// than ToolCallsExecuted so a failed command cannot satisfy a side-effecting
	// intent merely because it was attempted.
	SuccessfulToolCalls int

	// WriteToolEffects counts the write_file/edit_file (and peer) calls the
	// turn must account for: every one that completed, and every one that
	// failed -- in its handler or its post-action validation -- after
	// observably changing a file (tool_effects.go). It is what "this turn
	// wrote" means to the gates, the hollow-success check and the verdict.
	//
	// It was SuccessfulWriteTools until 2026-10-27 and counted completed
	// calls only, so a write whose validator rejected the bytes it had
	// already left on disk was invisible to the write set, the gates and
	// the test-witness invalidation (a failed postcondition is not proof of
	// no mutation). ToolReceipts says which calls failed.
	WriteToolEffects int
	// ToolReceipts is each effectful call's receipt: what it changed and
	// what its validation established, in call order.
	ToolReceipts []ToolEffectReceipt
	// Raw generated-bridge outcomes are caller-visible through an explicit
	// accessor, separate from recognized-write receipts and acceptance.
	generatedToolReceipts []types.GeneratedToolReceipt
	// SelfReportedIncomplete is set when the turn's own final report says
	// part of the requested work was not done (auditFinalReport). A model's
	// claim of success is not evidence; its admission of failure is.
	SelfReportedIncomplete bool
	// survivorsAsserted records that turn_pin_survivors was asserted for the
	// round schedule, so it is asserted once.
	survivorsAsserted bool

	// TestRunCalls counts tool calls that started a test process, as the tool
	// layer recorded it (tools.TestRun) -- whether its tests passed or failed.
	// It exists so a claimed test result can be checked against a real run
	// rather than taken on trust; a tool's name, a dry run or an empty
	// selection is not a run.
	TestRunCalls int

	// TestRunSinceLastWrite is the last test process the tool layer recorded
	// after this turn's last successful write, or nil when none has run since
	// it; every successful write resets it. The /test_run rule does not read
	// it. The shortfall prompt and the choice to run the workspace's own
	// gates do: both need the last process, not the derived verdict
	// (coder_safety.mg turn_owes_gate, external audit N01).
	TestRunSinceLastWrite *tools.TestRun

	// gateSeq numbers successful writes, test runs and run_check on one
	// clock. turn_write_seq, turn_test_run and turn_check_run carry it, and
	// the /check and /test_run rules take the last run whose seq is after
	// the last write.
	gateSeq int
	// writeSequenced is set once this turn's writes are on that clock, so
	// the closure does not invent a write after runs the tool loop already
	// recorded.
	writeSequenced bool
	// testRunSequenced is set once a test run is on that clock, so a run the
	// tool loop recorded is not asserted again from the pointer.
	testRunSequenced bool
	// lastWriteSeq is the clock value of this turn's latest successful
	// write. A test process counts toward an obligation only with a later seq.
	lastWriteSeq int
	// testReceipts are the test processes the tool layer recorded this turn,
	// each with its clock value and argv (the kernel keeps only seq and exit).
	// A planned workspace check an identical process already satisfied is not
	// run a second time (workspace_test_plan.go).
	testReceipts []sequencedTestRun
	// testPlan is the latest outcome of each obligation of the workspace's
	// test plan, in plan order; the host's record behind the turn_test_obligation
	// facts, kept to word the shortfall the model is sent back with.
	testPlan []obligationRun
	// checkDeclared is set once turn_declared_check is asserted for this turn.
	checkDeclared bool

	// turn is this turn's key in the kernel (turnAtom), minted on first use:
	// a forcing round asks the policy what the turn's writes owe before the
	// closure asserts its verdict, and both ask about the same turn.
	turn types.MangleAtom

	// writtenAsserted holds each written path whose turn_written fact is
	// asserted for this turn (assertTurnWrites).
	writtenAsserted map[string]bool

	// docs is the workspace's nerd.md docs: list, read once per turn
	// (docPaths) and set when docsLoaded is.
	docs       []string
	docsLoaded bool

	// verbAsserted is set once turn_verb is asserted for this turn
	// (assertTurnVerb).
	verbAsserted     bool
	verbAssertedTurn types.MangleAtom

	// writeToolsAsserted is set once turn_write_tools is asserted for this
	// turn, and roundsRan holds the post-edit rounds that ran
	// (verifyCompletedToolTurn).
	writeToolsAsserted bool
	roundsRan          map[string]bool
	// reportReading is the turn_report_reading asserted last for this turn,
	// replaced by each new reading (finish_round.go).
	reportReading *types.Fact
	// expertCards are the consultations this turn bought, typed
	// (expert_cards.go): the kernel deals each planned step the ones that
	// apply to its file. consultedExperts holds, per agent key, the files
	// its consultations covered, so a step consults an agent only about
	// files its cards do not cover.
	expertCards      []expertCard
	consultedExperts map[string]map[string]bool
	// consultProviderFailed holds, per agent key, the provider failure that
	// ended one of its consultations this turn (consult_provider_failed,
	// policy/shard_experts.mg): its later steps do not ask it again under
	// the profile that failed.
	consultProviderFailed map[string]consultProviderFailure
	// promptCards is how many of expertCards the turn's own system prompt
	// carries; those after it were bought by planned steps (repairCards).
	// repairs numbers the repairs that asked for their cards.
	promptCards int
	repairs     int
	// expertDomainFiles are, per critiquing agent key, the task files its
	// domain covers (experts.Need.Files): its review shows them first.
	expertDomainFiles map[string][]string

	// gateRuns are the test-gate measurements this turn has made, keyed by
	// what was measured and the content of every file the turn wrote
	// (gate_memo.go).
	gateRuns map[string]gateRun
	// pinRuns are the pinning gate's finished verdicts, one per change taken
	// out, keyed like gateRuns and by the change (pin_gate.go).
	pinRuns map[string]pinVerdict

	// WrittenPaths records the target of every successful write mutation, so
	// post-edit build verification can tell a turn that touched Go source from
	// one that only wrote markdown and skip the compile it does not need.
	WrittenPaths []string

	// PreWriteContents holds each written path's preimage, keyed by the same
	// workspace-relative slash path as WrittenPaths: what it held before this
	// turn's first successful or attempted write to it. Post-edit signals are
	// narrowed to the lines the turn changed, and an undone round puts it
	// back -- an absent file, an empty one and an unreadable one are three
	// different preimages (see PreImage).
	PreWriteContents map[string]PreImage

	// UntestedPaths records production Go files this turn wrote with no test
	// file alongside them. A warning, not a failure — a turn may legitimately
	// edit a file whose tests were written long ago — but it is the signal that
	// makes "always ship a test" auditable rather than aspirational.
	UntestedPaths []string

	// UncoveredBlocks records blocks in this turn's own files that no test
	// executed. This is the signal `go test` cannot give: a turn can add a
	// function, add a test file that never calls it, and go green.
	UncoveredBlocks []UncoveredBlock

	// CriticFindings records what the adversarial review reported, including
	// low-severity items that did not trigger an uplift round. Advisory only —
	// nothing here fails a turn.
	CriticFindings []CriticFinding
	// CriticVerdict is what the critic's reply said apart from its findings:
	// sound, findings, contradictory, or unparseable (a missing opinion).
	CriticVerdict criticVerdict
	// ExpertFindings are the shard agents' review of this turn's change (the
	// /expert_critique round): every on-change finding, by agent.
	ExpertFindings []ExpertFinding

	// StaticDiagnostics is gopls output for this turn's files, when gopls is
	// installed. It reports a class of defect the compiler is deliberately
	// silent about; advisory, and empty on machines without gopls.
	StaticDiagnostics string

	// StepReport is the executive's ledger of a planned task: every step,
	// whether it edited, and the model's closing word on it. Empty for a
	// single-pass turn. It is appended to the response so the user reads the
	// truth about a task that was run in steps, whatever the model's last
	// sentence claimed.
	StepReport string

	// safetyNotices are the constitutional-override notices put on the
	// surface of a round that was not the turn's last (a Piggyback round that
	// blocked an unsafe mangle_update and went on to call tools). That
	// round's surface is never shown, so the notice is carried to the
	// response rather than lost with it (withSafetyNotices).
	safetyNotices []string

	// Duration is how long the execution took.
	Duration time.Duration

	// Timing is where Duration went: model calls, tool execution, each
	// verification kind, repair rounds, the rest (package turntime has the
	// accounting rule). Set when the turn is settled; the chat's end-of-turn
	// line and the turn_cost log line render it.
	Timing turntime.Split

	// ToolErrors are the tool failures the working loop recorded, in order.
	// On a turn that ended in an error they are evidence about it; on one
	// that recovered they are history, and only the closing evidence says
	// whether Error should carry them (surfaceToolErrors).
	ToolErrors []string

	// Error is set if execution failed.
	Error error

	// TurnOutcome is the kernel's verdict for this turn (/done, /hollow,
	// /failed, /unverified), captured by checkHollowSuccess before per-turn
	// facts are retracted so turn_cost can record it. Empty until determined.
	TurnOutcome types.MangleAtom

	// MissingEvidence are the turn_missing_evidence atoms the corpus derived
	// for an /unverified turn (/build_not_green, /tests_not_green). It is why
	// the turn is not done, in the kernel's words rather than the executor's,
	// and it is what the closing evidence sentence names. Empty for a verified
	// turn and for a turn that changed nothing.
	MissingEvidence []string

	// UnwitnessedElements are the turn_unwitnessed refs behind a
	// /change_unwitnessed atom: the changed elements no passing test
	// executed, every one of them. The closing sentence names them all.
	UnwitnessedElements []string

	// OwedGates are the gates the corpus derived this turn owed
	// (turn_owes_gate: /build, /test, /test_run, ...). On a /done turn each of
	// them is met, so the closing sentence names these and nothing else as
	// measured; an empty list is a turn that owed no gate at all.
	OwedGates []string
}

// Process handles user input through the clean loop.
//
// The loop:
//  1. Transducer: NL → Intent
//  2. JIT: Compile prompt (persona + skills + context)
//  3. JIT: Compile config (tools, policies)
//  4. LLM: Generate response with tool calls
//  5. Execute: Route tool calls through VirtualStore
//  6. Articulate: Response to user
func (e *Executor) Process(ctx context.Context, input string) (*ExecutionResult, error) {
	return e.ProcessWithIntent(ctx, input, nil)
}

// taskIntentCounter feeds unique task-scoped intent IDs (see ProcessWithIntent).
var taskIntentCounter uint64

// withSessionContext puts the executor's session context on the request
// context, unless the caller attached one. Perception and articulation read
// session context only from ctx (types.GetSessionContext); until 2026-09-25
// nothing in production attached it, so the transducer and the prompt
// assembler always saw none, dream mode and blackboard included, while the
// executor itself read its stored copy.
func (e *Executor) withSessionContext(ctx context.Context) context.Context {
	if types.GetSessionContext(ctx) != nil {
		return ctx
	}
	e.mu.RLock()
	sc := e.sessionContext
	e.mu.RUnlock()
	if sc == nil {
		return ctx
	}
	return types.WithSessionContext(ctx, sc)
}

// wrapToolLoopError separates two error classes sharing one return path.
// runToolLoop returns genuine LLM failures and post-edit verification gate
// failures (build/test/critic re-verification, marked with
// ErrVerificationFailed). Only the former is an LLM failure; a turn whose
// edits do not compile must not tell the user "LLM generation failed".
func wrapToolLoopError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrVerificationFailed) || errors.Is(err, ErrStepsIncomplete) {
		return err
	}
	return fmt.Errorf("LLM generation failed: %w", err)
}

// embeddedBaselineCompilation is the only prompt degradation path. It keeps
// the mandatory identity, safety, and protocol atoms when the JIT compiler is
// unavailable or fails, and refuses when that baseline cannot fit the turn's
// actual prompt budget. In particular, a failed mandatory-skeleton budget
// check must never be converted into an ungoverned prompt that appears to fit.
func embeddedBaselineCompilation(
	ctx context.Context,
	cc *prompt.CompilationContext,
	compileErr error,
) (*prompt.CompilationResult, error) {
	if compileErr == nil {
		compileErr = errors.New("JIT compiler unavailable")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("JIT prompt compilation canceled: %w", err)
		}
	}
	if errors.Is(compileErr, context.Canceled) || errors.Is(compileErr, context.DeadlineExceeded) {
		return nil, fmt.Errorf("JIT prompt compilation canceled: %w", compileErr)
	}
	if cc == nil {
		return nil, fmt.Errorf("JIT prompt compilation failed: %w; compilation context unavailable for embedded baseline", compileErr)
	}

	baseline, err := prompt.AssembleEmbeddedBaselinePrompt(cc)
	if err != nil {
		return nil, fmt.Errorf("JIT prompt compilation failed: %w; embedded mandatory baseline assembly failed: %v", compileErr, err)
	}
	if strings.TrimSpace(baseline) == "" {
		return nil, fmt.Errorf("JIT prompt compilation failed: %w; embedded mandatory baseline is empty", compileErr)
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("JIT prompt compilation canceled: %w", err)
		}
	}
	budget := cc.AvailableTokens()
	if budget <= 0 {
		return nil, fmt.Errorf("JIT prompt compilation failed: %w; no prompt budget remains for the embedded mandatory baseline", compileErr)
	}
	tokens := prompt.EstimateTokens(baseline)
	if tokens > budget {
		return nil, fmt.Errorf("JIT prompt compilation failed: %w; embedded mandatory baseline needs %d tokens, exceeding the %d-token prompt budget", compileErr, tokens, budget)
	}
	return &prompt.CompilationResult{Prompt: baseline, TotalTokens: tokens, BudgetUsed: float64(tokens) / float64(budget)}, nil
}

// ProcessWithIntent runs the clean loop with an optional pre-classified
// intent. When preset is non-nil the OBSERVE phase is skipped entirely:
//
//   - No perception LLM call is made. Delegated tasks arrive with their
//     intent verb already decided by the routing layer; re-classifying the
//     machine-generated task string burned a classification call per
//     delegation AND could select the wrong persona prompt when the
//     re-classification disagreed with the original routing.
//
//   - The intent fact is asserted under a unique task-scoped ID (and
//     retracted afterwards) instead of /current_intent. SubAgents share the
//     session kernel; writing /current_intent from a concurrent task would
//     clobber the interactive turn's routing facts mid-flight.
//
// Once the turn is admitted (it has a result) every exit is settled against
// the values it actually returns: the audit record and the prompt co-use
// feedback read turnResult and turnErr, never a local that a return statement
// does not assign. A hard error from the working loop returns the result that
// holds the work already measured together with the error (settleTurn).
func (e *Executor) ProcessWithIntent(ctx context.Context, input string, preset *perception.Intent) (turnResult *ExecutionResult, turnErr error) {
	start := time.Now()
	logging.Session("Processing input: %d chars (preset_intent=%v)", len(input), preset != nil)

	if strings.TrimSpace(input) == "" {
		return nil, errors.New("empty input provided")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context error before processing: %w", err)
	}
	if types.GeneratedCallScope(ctx) == "" {
		ctx = types.WithGeneratedCallScope(ctx, e.generatedScope())
	}
	ctx = e.withSessionContext(ctx)
	ctx = withDiagnosticTimeout(ctx, e.diagnosticTimeout())
	ctx = withTestSelectionTimeout(ctx, e.configSnapshot().TestSelectionTimeout)

	result := &ExecutionResult{}
	// A caller that owns this turn's span (a self-repair fix turn) undoes
	// exactly what it wrote when the span fails (write_journal.go). Deferred
	// so every exit records, the error paths most of all.
	defer func() { journalTurn(ctx, e.workspaceForVerification(), result) }()
	if contract, ok := evidence.ContractFromContext(ctx); ok {
		tx, err := evidence.Begin(ctx, e.workspaceForVerification(), contract)
		if err != nil {
			return nil, fmt.Errorf("acceptance baseline: %w", err)
		}
		result.acceptanceTransaction = tx
	}
	// Audit: turn boundaries (sessionID/turnNum derived from executor state).
	e.mu.RLock()
	auditSessionID := e.sessionID
	auditTurnNum := len(e.conversationHistory)/2 + 1
	e.mu.RUnlock()
	if auditSessionID == "" {
		auditSessionID = "default"
	}
	logging.Audit().TurnStart(auditSessionID, auditTurnNum, len(input))
	// TurnEnd is deferred so every exit path (including early errors after this
	// point) emits a matching session_event. Success is what the caller is
	// told: no returned error and no error on the result. Reading the local
	// result alone called an early `return nil, err` a success.
	defer func() {
		success := turnSucceeded(turnResult, turnErr)
		// hollow-success and tool-error cases already surface via result.Error
		logging.Audit().TurnEnd(auditSessionID, auditTurnNum, time.Since(start).Milliseconds(), success)
	}()

	// Memory is read back on the executor path, not just persisted: learned
	// facts and prior-session context hydrate the kernel before prompt
	// compilation so logic can use persisted context. Best-effort — hydration
	// failures are logged and never fail the turn — and skipped entirely when
	// the store does not implement the hydration interface (stub adapters).
	// Tag the turn with its session identity so LLM clients record spend under
	// this session (BySession) rather than "unknown"; turn_cost reads that
	// entry, never the cross-process project total. A caller that already
	// names the session wins: a subagent's executor holds the ID it was built
	// with, and stamping that over the chat's filed a multi-step coder's
	// calls under another .nerd/sessions folder.
	if usage.SessionIDFromContext(ctx) == "" {
		ctx = usage.WithSessionID(ctx, e.SessionID())
	}
	// The default account for a turn. Subsystems that run inside it --
	// perception, compression, verification, spawned shards -- override this
	// on their own sub-context, so what stays tagged "session" is the turn's
	// own reasoning rather than everything it triggered.
	ctx = broker.WithPurpose(ctx, broker.PurposeSession)
	// A turn run by a spawned agent already carries that agent's scope
	// (sessionlog.RunAgent); a bare turn (nerd run) is the main agent's.
	if !sessionlog.HasAgent(ctx) {
		ctx = sessionlog.WithChat(ctx)
	}
	ctx = sessionlog.WithTurn(ctx, auditTurnNum)
	// Carry the owned usage meter on the turn context so snapshotTurnUsage
	// below (and every sub-agent/clone turn derived from this executor) reads
	// this session's spend instead of zeros. A tracker already on ctx wins.
	ctx = e.meteredContext(ctx)
	// A per-turn identity for cost attribution: every executor in a campaign
	// shares the session id, so a session-level delta absorbed sibling shards'
	// tokens (one coder turn read 4.9 M). Per-turn counts are exact and local.
	ctx = usage.WithTurnID(ctx, fmt.Sprintf("%s#%d#%d", e.SessionID(), auditTurnNum, time.Now().UnixNano()))
	// The turn's time ledger: where its wall time goes (package turntime).
	// A turn always installs its own, so a delegated turn's model and tool
	// time is its own and the parent sees the delegation as one tool call.
	ledger := turntime.New()
	ctx = turntime.WithLedger(ctx, ledger)
	defer func() {
		ledger.Close()
		// Exits that never reached persistTurn (a baseline that does not fit,
		// a restriction that cannot be recorded) still report their time.
		if turnResult != nil && !turnResult.Timing.Recorded() {
			turnResult.Timing = ledger.Snapshot()
		}
	}()
	// Settle this turn's prompt-atom selections against its outcome. The
	// compiler records what was selected; only here is it known whether the
	// selection worked. The id is read into a local rather than out of ctx at
	// defer time because ctx is reassigned repeatedly below, and a closure
	// reading it later would settle against whatever the last reassignment
	// left behind.
	coUseTurnID := usage.TurnIDFromContext(ctx)
	defer func() {
		outcome := prompt.OutcomeSuccess
		if !turnSucceeded(turnResult, turnErr) {
			outcome = prompt.OutcomeFailure
		}
		prompt.CoUse().Settle(coUseTurnID, outcome)
	}()
	// Preset tasks already know their persona: account even hydration/setup
	// calls to it, before compilation. Interactive perception remains unscoped
	// until it has actually selected a persona.
	if preset != nil {
		ctx = withShardUsage(ctx, preset.Verb, "")
	}
	e.hydrateMemory(ctx, input)
	usageBefore := snapshotTurnUsage(ctx, e.SessionID())

	// 1. OBSERVE: Transducer converts NL → Intent (skipped for preset intents)
	var intent perception.Intent
	if preset != nil {
		intent = *preset
	} else {
		observed, err := e.observe(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("observation failed: %w", err)
		}
		intent = observed
	}
	ctx = withShardUsage(ctx, intent.Verb, "")
	// The limit the user put on this request: from the intent perception
	// returned, and from the turn that spawned this one. A delegated task adds
	// to its parent's restriction and never drops it, and it is not
	// re-perceived to find it (perception/restriction.go).
	restriction := intent.Restriction.Merge(perception.RestrictionFromContext(ctx))
	intent.Restriction = restriction
	ctx = perception.WithRestriction(ctx, restriction)
	// What the user's words allowed beyond the edits ("then commit it"),
	// carried the same way and with the same inheritance. It grants nothing
	// by itself (policy/constitution.mg, section 7E).
	authorization := intent.Authorization.Merge(perception.AuthorizationFromContext(ctx))
	intent.Authorization = authorization
	ctx = perception.WithAuthorization(ctx, authorization)
	result.Intent = intent

	// What the system understood the user to mean is the first link in every
	// derivation chain that follows, and it was the one step no durable record
	// captured — IntentParsed had zero callers. Without it, a turn that went
	// wrong in an unattended run cannot be told apart from a turn that was
	// asked for the wrong thing.
	logging.Audit().IntentParsed(intent.Category, intent.Verb, intent.Target, intent.Confidence)

	// Assert intent to kernel for Mangle policy evaluation. Interactive runs
	// own /current_intent; task runs get a unique ID that is cleaned up when
	// the run ends so concurrent subagents can never fight over routing facts.
	intentID := "/current_intent"
	if preset != nil {
		intentID = fmt.Sprintf("/task_intent_%d", atomic.AddUint64(&taskIntentCounter, 1))
	}
	if e.kernel != nil {
		intentFact := types.Fact{
			Predicate: "user_intent",
			Args: []any{
				types.MangleAtom(intentID),
				types.MangleAtom(intent.Category),
				types.MangleAtom(intent.Verb),
				intent.Target,
				intent.Constraint,
			},
		}
		if assertErr := e.kernel.Assert(intentFact); assertErr != nil {
			logging.Get(logging.CategorySession).Warn("Failed to assert intent: %v", assertErr)
		} else if preset != nil {
			defer func() {
				if retractErr := e.kernel.RetractFact(intentFact); retractErr != nil {
					logging.SessionDebug("Failed to retract task intent %s: %v", intentID, retractErr)
				}
			}()
		}
	}

	// ORIENT, retrieval: the kernel decides whether this intent's turn runs
	// the issue-driven sparse pass and which of the files it finds the model
	// is handed (schemas_knowledge.mg 52.5). The brief rides the turn context
	// into the working loop's anchor; the pass's facts leave with the turn.
	ctx, releaseRetrieval := e.retrieveForTurn(ctx, intentID, input)
	defer releaseRetrieval()

	// The catalog is one projection, turn_catalog(Turn, Tool): the static
	// envelope, plus run_check when this context carries a declared campaign
	// check and the persona edits. Asserted before the compile so the prompt
	// and the tool loop read the same turn. A precompiled config is not
	// re-derived; the facts still stand so the /check gate can see the check.
	//
	// This is the turn's first owned assertion, so its retirement is installed
	// first: any exit below -- a baseline that does not fit, a loop that
	// failed -- retracts exactly what the turn recorded. The ordinary close
	// retracts them earlier, after reading the verdict; retracting twice is
	// retracting nothing.
	defer e.cleanupTurnFacts()
	e.prepareTurnCatalog(ctx, result, intent.Verb)
	ctx = withCatalogTurn(ctx, result.turnAtom())
	// Told to the kernel before the catalog is narrowed and before any call is
	// admitted (policy/constitution.mg, section 7D); a restriction that cannot be
	// recorded ends the turn rather than running it unrestricted.
	if restrictErr := e.assertTurnRestriction(result.turnAtom(), restriction); restrictErr != nil {
		e.cleanupTurnFacts()
		result.Error = restrictErr
		result.Duration = time.Since(start)
		e.closeAcceptanceEvidence(ctx, result)
		return result, restrictErr
	}

	// The request's authorization is told to the kernel beside the restriction
	// and the shell gate learns the turn it decides for. An authorization that
	// cannot be recorded leaves the gate at its default, which refuses; the turn
	// still runs.
	if authErr := e.assertTurnAuthorization(result.turnAtom(), authorization); authErr != nil {
		logging.Get(logging.CategorySession).Warn("%v; shell mutations stay refused this turn", authErr)
	}
	ctx = e.withShellScope(ctx, result.turnAtom(), result)

	// 2. ORIENT: Build compilation context from intent + world state
	// Which shard agents this turn needs, asked once: the compile carries
	// their knowledge, and the consultations the kernel derives run below.
	compilationCtx, expertSel := e.turnCompilationContext(ctx, intent)
	// The persona is known from here: its shard profile rides on the context
	// every model call of the turn is made under.
	ctx = e.withShardProfile(ctx, compilationCtx.ShardType)
	// The profile can route the turn to another provider or model: the
	// compile is pinned and budgeted for the client the calls will reach.
	e.applyServing(ctx, intent.Verb, compilationCtx)
	// Delegation frequently supplies only a verb in its structured intent.
	// The actual task must reach retrieval; searching for the expert's name
	// instead made every task share a cache key and discard task-specific memory.
	if query := strings.TrimSpace(input); query != "" {
		const maxRetrievalQueryRunes = 4096
		runes := []rune(query)
		if len(runes) > maxRetrievalQueryRunes {
			query = string(runes[:maxRetrievalQueryRunes])
		}
		compilationCtx.SemanticQuery = query
	}
	// The turn's tool catalog: the persona's envelope minus what the kernel
	// withholds for this turn (turn_catalog.go, policy/jit_tools.mg). Decided
	// once, before the compile, so the atoms that teach a tool and the tool
	// loop's catalog agree, and held for the turn.
	turnWithheld := e.turnWithheldTools(compilationCtx.Language, input)
	turnWithheld = append(turnWithheld, e.restrictionWithheldTools(result.turnAtom(), restriction, compilationCtx.AvailableTools)...)
	compilationCtx.AvailableTools = withoutTools(compilationCtx.AvailableTools, turnWithheld)

	// 3. JIT: Compile prompt with persona, skills, context
	var compileResult *prompt.CompilationResult
	var baselineErr error
	if e.jitCompiler == nil {
		logging.Get(logging.CategorySession).Warn("JIT compiler unavailable, assembling embedded mandatory baseline")
		compileResult, baselineErr = embeddedBaselineCompilation(ctx, compilationCtx, nil)
	} else {
		compiled, compileErr := e.jitCompiler.Compile(ctx, compilationCtx)
		if compileErr != nil {
			logging.Get(logging.CategorySession).Warn("JIT compilation failed, assembling embedded mandatory baseline: %v", compileErr)
			compileResult, baselineErr = embeddedBaselineCompilation(ctx, compilationCtx, compileErr)
		} else {
			compileResult = compiled
		}
	}
	if baselineErr != nil {
		// Compiler cancellation and a baseline that cannot fit the remaining
		// prompt budget both end the turn before configuration or provider work.
		result.Error = baselineErr
		result.Duration = time.Since(start)
		e.closeAcceptanceEvidence(ctx, result)
		return result, baselineErr
	}

	NoteCompile(ctx, compileResult)

	// 4. JIT: Compile config (tools, policies)
	EffectiveAgentRuntimeConfig, err := e.compileConfig(ctx, compileResult, intent)
	if err != nil {
		logging.Get(logging.CategorySession).Warn("Config compilation failed: %v", err)
		// Continue with empty config - LLM can still respond
		EffectiveAgentRuntimeConfig = &config.EffectiveAgentRuntimeConfig{}
	} else {
		EffectiveAgentRuntimeConfig = configWithoutTools(EffectiveAgentRuntimeConfig, turnWithheld)
		// The compiled allowlist is measured too: it can name tools the
		// compilation context did not.
		EffectiveAgentRuntimeConfig = configWithoutTools(EffectiveAgentRuntimeConfig,
			e.restrictionWithheldTools(result.turnAtom(), restriction, EffectiveAgentRuntimeConfig.AllowedTools))
		logging.Session("Config compiled: %d tools allowed", len(EffectiveAgentRuntimeConfig.AllowedTools))
	}

	// The compile's tool offer, for the tool ledger: each tool's catalog and
	// teaching-atom tokens, paid whether or not the model calls it.
	e.noteToolOffers(compileResult, EffectiveAgentRuntimeConfig)

	// 4b. Project instructions from nerd.md.
	//
	// Appended after JIT compilation rather than modelled as a prompt atom
	// because it is per-workspace user content, not part of the shipped corpus:
	// the atom selector has no way to score a document it has never seen, and
	// budget-driven eviction could silently drop the project's own rules.
	systemPrompt := e.withCompiledFileContext(ctx, e.withProjectInstructions(ctx, compileResult.Prompt, intent.Target), intent.Target)
	// 4c. Spawn second: the consultations the kernel derived (expert_spawn),
	// and the reviews the turn owes after its writes (expert_critique).
	systemPrompt = e.withExpertConsultations(ctx, systemPrompt, intent, input, expertSel, result, knowledgeDelivered(compileResult))
	result.promptCards = len(result.expertCards)
	e.recordExpertCritics(result, expertSel)

	// 5+6. LLM ↔ tools loop. The model may request tools, we execute them, then
	// feed the results back as a new turn — repeated until the model returns a
	// final answer with no tool calls, or we hit the iteration cap.
	closure := turnClosure{
		input:         input,
		intent:        intent,
		compileResult: compileResult,
		usageBefore:   usageBefore,
		start:         start,
	}
	llmResponse, toolErrs, err := e.runToolLoop(ctx, systemPrompt, input, EffectiveAgentRuntimeConfig, compilationCtx, result)
	if err != nil {
		// The loop failed after it began: what it measured is on result, and
		// the turn is settled with that evidence, not discarded with the error.
		return e.settleTurn(ctx, closure, result, llmResponse, toolErrs, wrapToolLoopError(err))
	}

	// 7. Articulate response — process Piggyback control packet (best-effort)
	surface := e.admitResponseControls(llmResponse, result)
	result.Response = withSafetyNotices(surface, result.safetyNotices)
	if result.StepReport != "" {
		result.Response = strings.TrimSpace(result.Response) + "\n\n" + result.StepReport
	}
	return e.settleTurn(ctx, closure, result, llmResponse, toolErrs, nil)
}

// observe uses the transducer to convert natural language to intent.
func (e *Executor) observe(ctx context.Context, input string) (perception.Intent, error) {
	e.mu.RLock()
	transducer := e.transducer
	history := e.conversationHistory
	e.mu.RUnlock()

	// A missing transducer fails closed as an error, never as a nil-pointer
	// panic: Process must stay callable on partially-wired executors.
	if transducer == nil {
		return perception.Intent{}, fmt.Errorf("cannot perceive intent %q: no transducer configured", input)
	}
	intent, err := transducer.ParseIntentWithContext(ctx, input, history)
	if err != nil {
		return intent, err
	}
	// A classification no model completed is not the user's request: the
	// compatibility /explain a failed one leaves behind must not enter retrieval,
	// catalog selection and the working loop as if it were read. The kernel
	// derives the disposition from the typed outcome (perception_outcome.mg) and
	// the turn ends with it; a delegated task's preset never comes through here.
	if err := perception.AdmitClassification(e.kernel, "/current_intent", intent); err != nil {
		return intent, err
	}
	return intent, nil
}

// buildCompilationContextWith creates a CompilationContext carrying the shard
// agents the kernel already derived for this intent (experts).
func (e *Executor) buildCompilationContextWith(ctx context.Context, intent perception.Intent, experts []string) *prompt.CompilationContext {
	cc := &prompt.CompilationContext{
		IntentVerb:      intent.Verb,
		IntentTarget:    intent.Target,
		OperationalMode: "/active",
	}
	// The client that will be sent this prompt: its input cap (a slot's
	// max_input_tokens) bounds the prompt's budget as it bounds every request
	// of the turn, and its identity pins the atoms.
	e.applyServing(ctx, intent.Verb, cc)

	if e.kernel != nil {
		if langFacts, err := e.kernel.Query("project_language"); err != nil {
			logging.Get(logging.CategorySession).Warn("buildCompilationContextWith: project_language query failed: %v", err)
		} else if len(langFacts) > 0 && len(langFacts[0].Args) > 0 {
			lang := types.ExtractString(langFacts[0].Args[0])
			if lang != "" && !strings.HasPrefix(lang, "/") {
				lang = "/" + lang
			}
			cc.Language = lang
		}
		if fwFacts, err := e.kernel.Query("project_framework"); err != nil {
			logging.Get(logging.CategorySession).Warn("buildCompilationContextWith: project_framework query failed: %v", err)
		} else {
			seen := make(map[string]struct{}, len(fwFacts))
			for _, f := range fwFacts {
				if len(f.Args) == 0 {
					continue
				}
				fw := types.ExtractString(f.Args[0])
				if fw == "" {
					continue
				}
				if !strings.HasPrefix(fw, "/") {
					fw = "/" + fw
				}
				if _, ok := seen[fw]; !ok {
					seen[fw] = struct{}{}
					cc.Frameworks = append(cc.Frameworks, fw)
				}
			}
		}
	}

	// The file the turn is aimed at outranks the project's language: a turn on
	// a policy file in a Go project needs the /mangle corpus, and the project's
	// language would hand it the Go one (planned steps do the same per step,
	// work_steps.go stepSystemPrompt).
	if lang := e.languageOfFile(intent.Target); lang != "" {
		cc.Language = lang
	}
	cc.DerivedNeeds = e.compileNeeds(cc.Language, intent.Verb)
	cc.Experts = experts

	// Drive vector atom selection.
	//
	// This struct is built literally, which bypasses the SemanticTopK default of
	// 20 that NewCompilationContext applies, and SemanticQuery was never set at
	// all. AtomSelector gates vector search on
	// `s.vectorSearcher != nil && cc.SemanticQuery != ""`, so on the session
	// executor path — every interactive turn and every CLI verb — the gate was
	// always false and semantic search never ran. Observed live on one
	// `nerd explain`: "vector=0ms | atoms=23 (skel=23 flesh=0)". The entire
	// probabilistic half of the skeleton/flesh architecture was inert, with an
	// embedding engine attached and 1,417 atoms indexed.
	//
	// The query is the target plus any constraint, which is the richest text
	// available here — the same choice PromptAssembler.toCompilationContext
	// makes (SemanticQuery = UserIntent.Target), widened because a bare file
	// path embeds poorly and the constraint usually carries the real prose.
	cc.SemanticQuery = strings.TrimSpace(intent.Target + " " + intent.Constraint)
	if cc.SemanticQuery == "" {
		// A verb alone is a weak query, but it is not nothing, and an empty
		// string disables retrieval entirely.
		cc.SemanticQuery = strings.TrimPrefix(intent.Verb, "/")
	}
	if cc.SemanticTopK <= 0 {
		cc.SemanticTopK = defaultSemanticTopK
	}

	// Derive the persona this turn is acting as. Without it the compilation
	// context carries no /shard dimension, and jit_compiler.mg's
	// blocked_by_context only blocks an atom when the context HAS that
	// dimension — so every shard-gated atom in the corpus was admitted. A
	// single "explain this file" turn arrived with 114 mandatory atoms and
	// ~60k tokens containing 25+ contradictory identities (Nemesis, Coder,
	// Tester, Legislator, Perception Firewall, ...). The model then obeyed
	// whichever it latched onto — usually the Perception Layer's "you describe
	// what the user wants, the harness fulfills it" — and returned an intent
	// announcement instead of doing the work. That is the hollow-output class
	// previously treated as a model failure and papered over with retries.
	//
	// shardTypeForVerb resolves the built-in persona from the taxonomy/alias
	// corpus and falls back to the kernel's verb_persona table so the prompt
	// agrees with the router about who is acting.
	if shardType := e.shardTypeForVerb(intent.Verb); shardType != "" {
		cc.ShardType = "/" + strings.TrimPrefix(shardType, "/")
		// ShardID selects the per-shard atom DB and must be the bare agent
		// name, not an instance id.
		cc.ShardID = strings.TrimPrefix(shardType, "/")
	} else if agent := turnUserAgent(intent.Verb); agent != "" {
		// The verb is not in the built-in taxonomy, which leaves exactly one
		// population: user-defined agents from .nerd/agents/<name>/prompts.yaml,
		// reached as "/consult/<name>" (chat delegation) or "/<name>"
		// (`nerd spawn <name>`, Cortex.SpawnTask).
		//
		// Two separate breakages were fixed by these two lines.
		//
		// ShardID: boot parses the agent's prompts.yaml into
		// .nerd/shards/<name>_knowledge.db and registers it with the JIT
		// compiler under the agent's name (internal/system/factory.go
		// RegisterAgentDBWithJIT). collectAtomsWithStats only reads that DB when
		// CompilationContext.ShardID names it. Nothing ever set ShardID to a
		// user agent's name, so every custom agent ran with a generic prompt and
		// its authored identity/methodology/domain atoms were dead weight on
		// disk.
		//
		// ShardType: jit_compiler.mg's blocked_by_context only excludes an atom
		// when the context HAS the shard dimension. With ShardType empty, every
		// shard-gated atom in the corpus was admitted, so a custom agent was
		// handed 25+ contradictory built-in identities (Coder, Nemesis, Tester,
		// Perception Firewall, ...) and answered as whichever it latched onto.
		// That is the same hollow-output failure documented above for the
		// persona-less case.
		cc.ShardType = "/" + agent
		cc.ShardID = agent
	}

	// Determine world states from kernel facts
	if e.kernel != nil {
		// Check for failing tests
		if facts, err := e.kernel.Query("test_state(/failing)"); err == nil {
			cc.FailingTestCount = len(facts)
		}

		// Check for active diagnostics
		if facts, err := e.kernel.Query("diagnostic"); err == nil {
			cc.DiagnosticCount = len(facts)
		}
	}

	// Set session context if available
	// Priority 1: Check context (thread-safe, request-scoped)
	if sCtx := types.GetSessionContext(ctx); sCtx != nil {
		cc.SessionContext = sCtx
		if sCtx.DreamMode {
			cc.OperationalMode = "/dream"
		}
		applyCampaignPhase(cc, sCtx)
		e.resolveAvailableTools(ctx, cc, intent)
		return cc
	}

	// Priority 2: Fallback to stateful context (legacy)
	e.mu.RLock()
	if e.sessionContext != nil {
		cc.SessionContext = e.sessionContext
		if e.sessionContext.DreamMode {
			cc.OperationalMode = "/dream"
		}
		applyCampaignPhase(cc, e.sessionContext)
	}
	e.mu.RUnlock()
	e.resolveAvailableTools(ctx, cc, intent)
	return cc
}

// shardTypeForVerb returns the built-in persona for verb from the taxonomy or
// the kernel's verb_persona table, or "" when verb is persona-less (/none,
// /general) or a custom user agent.
func (e *Executor) shardTypeForVerb(verb string) string {
	if shardType := perception.GetShardTypeForVerb(verb); shardType != "" {
		return shardType
	}
	if perception.IsTaxonomyVerb(verb) || e == nil || e.kernel == nil || !validMangleVerb(verb) {
		return ""
	}
	rows, err := e.kernel.Query(fmt.Sprintf("verb_persona(%s, Persona)", verb))
	if err != nil {
		return ""
	}
	for _, f := range rows {
		if len(f.Args) == 2 {
			persona := strings.TrimPrefix(types.ExtractString(f.Args[1]), "/")
			if persona != "" && persona != "general" && persona != "none" {
				return persona
			}
		}
	}
	return ""
}

// applyCampaignPhase copies an active campaign's phase onto the compilation
// context. jit_compiler.mg treats /phase as a regime dimension, so an atom
// that declares campaign_phases is excluded unless the context carries a
// matching phase. The assembler already did this for campaign-role system
// prompts; this path compiles the task the model executes and never did,
// which left the recurse fix and improve atoms unselectable. A phase that
// matches no atom (a human display name such as "Discovery") admits nothing
// extra: the regime stays fail-closed.
func applyCampaignPhase(cc *prompt.CompilationContext, sCtx *types.SessionContext) {
	if cc == nil || sCtx == nil || !sCtx.CampaignActive {
		return
	}
	phase := strings.TrimSpace(sCtx.CampaignPhase)
	if phase == "" {
		return
	}
	cc.CampaignPhase = phase
}

// resolveAvailableTools populates cc.AvailableTools with the kernel's turn
// catalog BEFORE prompt compilation, so Mangle can gate tool-specific atoms
// on the same catalog the tool loop will enforce. When the context carries
// this turn, that catalog is turn_catalog(Turn, Tool); otherwise it is the
// static turn_tool_allowed envelope. A precompiled
// EffectiveAgentRuntimeConfig (subagent injection) wins and is not
// re-derived: the spawner already froze the catalog the prompt was compiled
// against. It is copied so one turn cannot alias the next. A failed or empty
// derivation leaves the catalog empty: no tools is not all tools.
func (e *Executor) resolveAvailableTools(ctx context.Context, cc *prompt.CompilationContext, intent perception.Intent) {
	if cc == nil {
		return
	}
	e.mu.RLock()
	precompiled := e.EffectiveAgentRuntimeConfig
	e.mu.RUnlock()
	verb := intent.Verb
	if verb == "" {
		verb = "/general"
	}
	// The compile is told what this turn's request can actually carry, not
	// every name policy grants: a grant with no backend, or a generated tool
	// on a native channel, is listed as unavailable with its reason instead
	// of being claimed callable (tool_offer.go).
	textChannel := e.servingConsumer(verb) == "/executor_text_channel"
	if precompiled != nil {
		cc.AvailableTools, cc.UnavailableTools = e.splitOfferable(precompiled.AllowedTools, textChannel)
		return
	}
	tools, err := e.turnDerivedTools(ctx, verb)
	if err != nil {
		logging.Get(logging.CategorySession).Warn("Tool envelope resolution failed for %q: %v (compiling with empty catalog)", verb, err)
		cc.AvailableTools, cc.UnavailableTools = nil, nil
		return
	}
	cc.AvailableTools, cc.UnavailableTools = e.splitOfferable(tools, textChannel)
}

// compileConfig creates an EffectiveAgentRuntimeConfig from the compilation result and intent.
// Policies come from the factory atom. The tool allowlist is the kernel
// derivation, overwriting anything the atom declared, so the two cannot drift.
// A precompiled config is returned as-is (the caller narrows it with
// configWithoutTools). A failed derivation fails the config closed; the
// caller then runs the turn with an empty allowlist.
func (e *Executor) compileConfig(ctx context.Context, result *prompt.CompilationResult, intent perception.Intent) (*config.EffectiveAgentRuntimeConfig, error) {
	e.mu.RLock()
	if e.EffectiveAgentRuntimeConfig != nil {
		cfg := e.EffectiveAgentRuntimeConfig
		e.mu.RUnlock()
		return cfg, nil
	}
	e.mu.RUnlock()

	intentVerb := intent.Verb
	if intentVerb == "" {
		intentVerb = "/general"
	}

	var cfg *config.EffectiveAgentRuntimeConfig
	if e.configFactory == nil {
		cfg = &config.EffectiveAgentRuntimeConfig{IntentVerb: intentVerb}
	} else {
		generated, err := e.generateAgentConfigSafely(ctx, result, intentVerb)
		if err != nil {
			return nil, err
		}
		if generated == nil {
			return nil, fmt.Errorf("turn catalog: config factory returned a nil config for %s", intentVerb)
		}
		cfg = generated
	}
	tools, err := e.turnDerivedTools(ctx, intentVerb)
	if err != nil {
		return nil, err
	}
	cfg.AllowedTools = tools
	return cfg, nil
}

// generateAgentConfigSafely calls the config factory with panic recovery. A
// factory that panics degrades exactly like one that errors — the caller
// continues with an empty config — instead of crashing the turn.
func (e *Executor) generateAgentConfigSafely(ctx context.Context, result *prompt.CompilationResult, intentVerb string) (cfg *config.EffectiveAgentRuntimeConfig, err error) {
	defer func() {
		if r := recover(); r != nil {
			cfg = nil
			err = fmt.Errorf("config factory Generate panicked: %v", r)
		}
	}()
	return e.configFactory.Generate(ctx, result, intentVerb)
}

// generateResponse calls the LLM with the compiled prompt and tools for tool calling.
// Uses Piggyback Protocol for tools when the client supports it (e.g., Gemini with grounding).
//
// client is the turn's resolved LLM (see llmForVerb) and is passed explicitly
// rather than read from the struct so that every call in one tool loop provably
// hits the same model.
// usesPiggybackTools reports whether a client carries tool calls inside the
// Piggyback envelope instead of native function calling (e.g. Gemini with
// grounding on). generateResponse takes the text channel on it, and the
// compile asks it too (servingConsumer), so the two cannot disagree.
func usesPiggybackTools(client types.LLMClient) bool {
	ptp, ok := client.(types.PiggybackToolProvider)
	return ok && ptp.ShouldUsePiggybackTools()
}

func (e *Executor) generateResponse(ctx context.Context, client types.LLMClient, systemPrompt, userInput string, cfg *config.EffectiveAgentRuntimeConfig) (*types.LLMToolResponse, error) {
	// A missing model client fails closed as an error, never as a nil-pointer
	// panic on the completion call below.
	if client == nil {
		return nil, fmt.Errorf("cannot generate response: no LLM client configured")
	}
	// A Piggyback client (the CLI engines; Gemini with grounding on) carries
	// its tool calls in the envelope. Inside a working loop its first request
	// is a working request like a native one -- the prior turns, the anchor
	// with the focus view, the budget check -- sent on the envelope channel,
	// so the rounds that follow continue the same conversation.
	if usesPiggybackTools(client) {
		if channel, ok := e.toolResultsChannel(client, cfg); ok && activeWorkingLoop(ctx) != nil {
			return e.completeWithWorkingContext(ctx, channel, systemPrompt,
				[]types.Message{{Role: "user", Text: userInput}}, e.buildToolDefinitions(cfg))
		}
		return e.generateResponseWithPiggybackTools(ctx, client, systemPrompt, userInput, cfg)
	}

	prior := e.priorTurnMessages()
	logging.SessionDebug("history window: %d prior messages (%d chars)", len(prior), historyMessageChars(prior))

	// Convert EffectiveAgentRuntimeConfig tool names to ToolDefinition structs
	toolDefs := e.buildToolDefinitions(cfg)
	if activeWorkingLoop(ctx) != nil {
		if provider, ok := client.(types.ToolResultsProvider); ok {
			return e.completeWithWorkingContext(ctx, provider, systemPrompt, []types.Message{{Role: "user", Text: userInput}}, toolDefs)
		}
		// A client with no message channel sends one system prompt and one
		// user string, once: there is no ledger to carry (singleShotRequest).
		var err error
		if userInput, err = e.singleShotRequest(ctx, systemPrompt, userInput, toolDefs); err != nil {
			return nil, err
		}
	}

	// If we have tools, use native function calling; otherwise fall back to simple completion
	if len(toolDefs) > 0 {
		// When prior turns exist and the client speaks native multi-turn
		// tool calling, send them as messages so the model sees the
		// conversation instead of only the current input.
		if len(prior) > 0 {
			if trp, ok := client.(types.ToolResultsProvider); ok {
				history := make([]types.Message, 0, len(prior)+1)
				history = append(history, prior...)
				history = append(history, types.Message{Role: "user", Text: userInput})
				logging.Session("Calling LLM with %d tools via CompleteWithToolResults (%d prior messages)", len(toolDefs), len(prior))
				return e.completeWithWorkingContext(ctx, trp, systemPrompt, history, toolDefs)
			}
			// No native history channel: degrade to a compact transcript
			// prepended to the user prompt.
			userInput = renderHistoryTranscript(prior, userInput)
		}
		logging.Session("Calling LLM with %d tools via CompleteWithTools", len(toolDefs))
		return client.CompleteWithTools(ctx, systemPrompt, userInput, toolDefs)
	}
	logging.Session("No tools configured, using CompleteWithSystem")

	if len(prior) > 0 {
		userInput = renderHistoryTranscript(prior, userInput)
	}
	// No tools configured - use simple completion
	text, err := client.CompleteWithSystem(ctx, systemPrompt, userInput)
	if err != nil {
		return nil, err
	}
	e.warnOnDroppedToolRequests(text, cfg)
	return &types.LLMToolResponse{
		Text:       text,
		StopReason: "end_turn",
	}, nil
}

// warnOnDroppedToolRequests surfaces the case where the model asked for tools we
// never offered it.
//
// This path runs with an empty tool catalog, so a tool_request in the envelope
// cannot be executed -- but it MUST NOT be silent. Live, `nerd explain <file>`
// hit a verb with no config atom, got zero tools, and the model responded with
// required tool_requests for read_file and get_elements plus the surface text
// "reading the file now...". The harness printed that sentence, logged
// "Execution complete: 0 tool calls", and exited 0. To every downstream
// consumer -- including the meta-cognitive supervisor, which was told
// "Success: true" -- the turn had succeeded.
//
// The tool grant is the real fix (see NewDefaultConfigAtomProvider). This is the
// detector that keeps the next instance of it from being invisible.
func (e *Executor) warnOnDroppedToolRequests(text string, cfg *config.EffectiveAgentRuntimeConfig) {
	processed := articulation.ProcessLLMResponse(text)
	if processed.Control == nil || len(processed.Control.ToolRequests) == 0 {
		return
	}

	names := make([]string, 0, len(processed.Control.ToolRequests))
	required := 0
	for _, req := range processed.Control.ToolRequests {
		names = append(names, req.ToolName)
		if req.Required {
			required++
		}
	}

	verb := "<unknown>"
	if cfg != nil && cfg.IntentVerb != "" {
		verb = cfg.IntentVerb
	}
	logging.Get(logging.CategorySession).Warn(
		"Dropped %d tool_request(s) (%d required) for intent %s: the model asked for [%s] "+
			"but no tools were configured, so this turn answered blind and still reports success",
		len(names), required, verb, strings.Join(names, ", "))
}

// generateResponseWithPiggybackTools uses structured output for tool invocation.
// This enables tool use to coexist with Gemini's built-in grounding tools
// (Google Search, URL Context) which cannot be combined with native function calling.
func (e *Executor) generateResponseWithPiggybackTools(ctx context.Context, client types.LLMClient, systemPrompt, userInput string, cfg *config.EffectiveAgentRuntimeConfig) (*types.LLMToolResponse, error) {
	// Piggyback path keeps its structured-output envelope contract: history
	// arrives only as a rendered transcript in the user prompt, never as
	// native messages.
	prior := e.priorTurnMessages()
	logging.SessionDebug("history window: %d prior messages (%d chars)", len(prior), historyMessageChars(prior))
	effectiveInput := userInput
	if len(prior) > 0 {
		effectiveInput = renderHistoryTranscript(prior, userInput)
	}
	// Build tool catalog for injection into system prompt
	toolCatalog := e.buildToolCatalogForPiggyback(cfg)
	if toolCatalog != "" {
		systemPrompt = systemPrompt + "\n\n" + toolCatalog
		logging.Session("Injected tool catalog into system prompt for Piggyback++ (%d chars)", len(toolCatalog))
	}

	// Use CompleteWithSystem (supports grounding + structured output)
	// The Piggyback envelope will contain tool_requests
	schemaLen := len(articulation.GetPiggybackSchema(false))
	logging.Session("Using Piggyback++ for tool invocation (grounding-compatible mode, schema_len=%d)", schemaLen)
	text, err := client.CompleteWithSystem(ctx, systemPrompt, effectiveInput)
	if err != nil {
		return nil, err
	}

	// Controls are applied here, once, and the response says so: its Text is
	// the surface, which the tool loop's tail must not read as an envelope.
	// This path used to apply the mangle_updates and drop everything else the
	// packet carried (memory operations, self-correction, context feedback).
	processed := articulation.ProcessLLMResponse(text)
	surface, dispositions := e.applyPiggybackControls(processed)
	var turn *ExecutionResult
	if loop := activeWorkingLoop(ctx); loop != nil {
		turn = loop.result
	}
	carryControlNotices(turn, dispositions)

	// Parse tool_requests from Piggyback envelope
	toolCalls := e.parseToolRequestsFromControl(processed.Control)
	logging.Session("Parsed %d tool_requests from Piggyback response", len(toolCalls))

	return &types.LLMToolResponse{
		Text:            surface,
		ToolCalls:       toolCalls,
		StopReason:      "end_turn",
		ControlsApplied: true,
	}, nil
}

// parseToolRequestsFromControl extracts tool_requests from a control packet.
func (e *Executor) parseToolRequestsFromControl(control *articulation.ControlPacket) []types.ToolCall {
	if control == nil || len(control.ToolRequests) == 0 {
		return nil
	}

	var calls []types.ToolCall
	for _, req := range control.ToolRequests {
		calls = append(calls, types.ToolCall{
			ID:    req.ID,
			Name:  req.ToolName,
			Input: req.ToolArgs,
		})
	}
	return calls
}

// processMangleUpdatesFromEnvelope extracts and processes mangle_updates.
// This includes:
// 1. Asserting allowed Mangle facts to the kernel
// 2. Detecting missing_tool_for facts and triggering Ouroboros tool generation
//
// It returns one disposition per update, by position in the list the model
// sent (origins maps the envelope's updates back to it; nil means they are
// the model's own list): refused by policy, failed at the kernel, or applied. Until the
// dispositions existed an assertion failure was a log line and the turn went
// on as though the kernel held the fact.
func (e *Executor) processMangleUpdatesFromEnvelope(envelope *articulation.PiggybackEnvelope, origins []int) []articulation.ControlDisposition {
	if envelope == nil || len(envelope.Control.MangleUpdates) == 0 {
		return nil
	}
	updates := envelope.Control.MangleUpdates

	if e.kernel == nil {
		logging.SessionDebug("Skipping mangle_updates: no kernel configured")
		out := make([]articulation.ControlDisposition, 0, len(updates))
		for i, update := range updates {
			index := i
			if i < len(origins) {
				index = origins[i]
			}
			out = append(out, articulation.ControlDisposition{
				Kind: articulation.ControlMangleUpdate, Index: index, Stage: articulation.StageUnsupported,
				Detail: update, Reason: "no kernel is configured on this path",
			})
		}
		return out
	}

	facts, blocked := core.FilterMangleUpdates(e.kernel, updates, core.ModelObservationPolicy())
	if len(blocked) > 0 {
		blockedAtoms := make([]string, 0, len(blocked))
		for _, b := range blocked {
			logging.SessionDebug("Blocked mangle_update %q: %s", b.Update, b.Reason)
			blockedAtoms = append(blockedAtoms, b.Update)
		}
		articulation.ApplyConstitutionalOverride(envelope, blockedAtoms, "blocked unsafe mangle_updates")
	}

	var batchErr error
	factErr := make(map[int]error)
	if len(facts) > 0 {
		if batcher, ok := e.kernel.(interface{ AssertBatch([]types.Fact) error }); ok {
			if batchErr = batcher.AssertBatch(facts); batchErr != nil {
				logging.Get(logging.CategorySession).Warn("Failed to assert mangle_updates batch: %v", batchErr)
			}
		} else {
			for k, fact := range facts {
				if err := e.kernel.Assert(fact); err != nil {
					factErr[k] = err
					logging.Get(logging.CategorySession).Warn("Failed to assert mangle update: %v", err)
				}
			}
		}
	}

	for _, fact := range facts {
		if fact.Predicate == "missing_tool_for" && len(fact.Args) >= 2 {
			intent := types.ExtractString(fact.Args[0])
			capability := types.ExtractString(fact.Args[1])
			logging.Session("Detected missing_tool_for: intent=%s capability=%s", intent, capability)
		}
	}

	return articulation.MangleUpdateDispositions(updates, origins, blocked, func(admitted int) error {
		if batchErr != nil {
			return batchErr
		}
		return factErr[admitted]
	})
}

// appendToHistory stores a turn whole. What reaches the next turn's model is
// decided by priorTurnWindow from session.history_turn_window and
// session.history_char_budget: whole exchanges that do not fit are evicted
// and, inside a working loop, returned by recall_context. Slicing the turn
// on the way in (8000 chars of content, 2000 of reasoning) destroyed the text
// the window and the recall path would have held, and a silent 50-turn cap
// dropped the rest with no notice at all.
func (e *Executor) appendToHistory(turn perception.ConversationTurn) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.conversationHistory = append(e.conversationHistory, turn)
}

// ClearHistory clears the conversation history.
func (e *Executor) ClearHistory() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.conversationHistory = make([]perception.ConversationTurn, 0)
}

// GetHistory returns a copy of the conversation history.
func (e *Executor) GetHistory() []perception.ConversationTurn {
	e.mu.RLock()
	defer e.mu.RUnlock()

	history := make([]perception.ConversationTurn, len(e.conversationHistory))
	copy(history, e.conversationHistory)
	return history
}

// priorTurnMessages converts the most recent conversation turns into LLM
// messages for the generating model. Perception keeps the full history; this
// is the bounded window generation is allowed to see.
//
// Bounds: HistoryTurnWindow messages (0 disables, negative treated as
// disabled) and HistoryCharBudget total characters (non-positive falls back
// to session.history_char_budget). The window keeps the most recent messages;
// the character cap then drops the oldest exchanges first, two at a time, so
// a trimmed window never splits a user/assistant pair. An exchange that
// contains a message longer than the budget is evicted whole — it is not
// sliced — and the exchanges that fit stay. Turns with empty Content are
// skipped. Role mapping is "user" -> "user", anything else -> "assistant".
//
// Eviction is announced, not silent. Whole turns leaving the window is the
// same event as a tool result being clamped — the model is given less than
// there was — and it used to leave nothing behind but a debug line the model
// never sees. A model whose first six turns were dropped answers "as I said
// earlier" questions from a transcript that no longer contains what it said,
// and has no way to tell that from a conversation that started here. The
// surviving oldest message now opens with the pipeline's marker naming how
// many messages and characters left. Inside a working loop the evicted
// messages themselves stay behind recall_context for the loop's life, and the
// notice names the handle (priorTurnWindow, historyRecall), so what was dropped
// can be brought back rather than reconstructed.
//
// The notice rides inside that message rather than arriving as a message of
// its own, which would put two user turns in a row and break the alternation
// strict providers require. When the oldest survivor is an assistant turn the
// notice therefore sits in assistant text, and the marker's bracketed prefix
// is what keeps it from reading as something the assistant said — that
// distinctive prefix is the reason the convention has one.
func (e *Executor) priorTurnMessages() []types.Message {
	msgs, _ := e.priorTurnWindow(false)
	return msgs
}

// priorTurnWindow is priorTurnMessages plus the messages it evicted, oldest
// first. When recallable, the eviction notice names the handle that gives
// them back (historyEvictionHandle). Only a caller that installs the redeemer
// -- a working loop, which puts historyRecall behind recall_context -- asks
// for one: a handle nobody can redeem is worse than none
// (types.DroppedNotice). Each call recomputes the window from the whole
// history, so what it evicted is what is evicted now.
func (e *Executor) priorTurnWindow(recallable bool) ([]types.Message, []types.Message) {
	cfg := e.configSnapshot()
	window := cfg.HistoryTurnWindow
	if window <= 0 {
		return nil, nil
	}
	budget := cfg.HistoryCharBudget
	if budget <= 0 {
		budget = defaultSessionPolicy.HistoryCharBudget
	}

	turns := e.GetHistory()
	if len(turns) == 0 {
		return nil, nil
	}
	msgs := make([]types.Message, 0, len(turns))
	for _, turn := range turns {
		if turn.Content == "" {
			continue
		}
		role := "assistant"
		if turn.Role == "user" {
			role = "user"
		}
		msgs = append(msgs, types.Message{Role: role, Text: turn.Content})
	}
	if len(msgs) == 0 {
		return nil, nil
	}
	eligible := len(msgs)
	var evicted []types.Message
	if len(msgs) > window {
		evicted = append(evicted, msgs[:len(msgs)-window]...)
		msgs = msgs[len(msgs)-window:]
	}
	kept, dropped := fitHistoryToBudget(msgs, budget)
	evicted = append(evicted, dropped...)
	msgs = kept
	if len(evicted) == 0 {
		return msgs, nil
	}
	notice := historyEvictionNotice(len(evicted), eligible, evicted, recallable)
	if len(msgs) == 0 {
		// No exchange fit. The notice is its own message so the drop is not
		// silent, and it is an assistant turn so the user's next message
		// keeps the alternation strict providers require.
		return []types.Message{{Role: "assistant", Text: notice}}, evicted
	}
	msgs[0].Text = notice + "\n\n" + msgs[0].Text
	return msgs, evicted
}

// historyEvictionNotice names what left the window. recover is set only when
// a verb in this process redeems the handle.
func historyEvictionNotice(dropped, eligible int, evicted []types.Message, recallable bool) string {
	recover := ""
	if recallable {
		recover = fmt.Sprintf("recall_context id=%q returns them", historyEvictionHandle(evicted))
	}
	return types.DroppedNotice(dropped, eligible,
		fmt.Sprintf("conversation messages (%d chars) evicted from this window; the session still holds them",
			historyMessageChars(evicted)), recover)
}

// fitHistoryToBudget keeps the exchanges that fit in budget and evicts the
// rest, oldest first, without slicing a message. An exchange is a pair of
// messages (a trailing singleton when the count is odd). One message longer
// than the budget takes its whole exchange out, so a pasted log does not
// drag every earlier turn out of the window with it and does not arrive
// half-cut.
func fitHistoryToBudget(msgs []types.Message, budget int) (kept, evicted []types.Message) {
	keep := make([]bool, len(msgs))
	for i := range keep {
		keep[i] = true
	}
	exchangeAt := func(i int) int {
		if i+1 < len(msgs) {
			return 2
		}
		return 1
	}
	for i := 0; i < len(msgs); {
		n := exchangeAt(i)
		over := false
		for _, m := range msgs[i : i+n] {
			if len(m.Text) > budget {
				over = true
				break
			}
		}
		if over {
			for j := i; j < i+n; j++ {
				keep[j] = false
			}
		}
		i += n
	}
	total := 0
	for i, m := range msgs {
		if keep[i] {
			total += len(m.Text)
		}
	}
	for i := 0; i < len(msgs) && total > budget; {
		n := exchangeAt(i)
		fullyKept := true
		for j := i; j < i+n; j++ {
			if !keep[j] {
				fullyKept = false
				break
			}
		}
		if fullyKept {
			for j := i; j < i+n; j++ {
				keep[j] = false
				total -= len(msgs[j].Text)
			}
		}
		i += n
	}
	for i, m := range msgs {
		if keep[i] {
			kept = append(kept, m)
		} else {
			evicted = append(evicted, m)
		}
	}
	return kept, evicted
}

// historyMessageChars totals the text carried by prior messages.
func historyMessageChars(msgs []types.Message) int {
	total := 0
	for _, m := range msgs {
		total += len(m.Text)
	}
	return total
}

// renderHistoryTranscript degrades prior messages to plain text for clients
// without a native history channel (no ToolResultsProvider, no tools, or the
// Piggyback envelope path whose contract is unchanged).
func renderHistoryTranscript(prior []types.Message, currentInput string) string {
	var sb strings.Builder
	sb.WriteString("Conversation so far:\n")
	for _, m := range prior {
		sb.WriteString(m.Role)
		sb.WriteString(": ")
		sb.WriteString(m.Text)
		sb.WriteString("\n")
	}
	sb.WriteString("\nCurrent request:\n")
	sb.WriteString(currentInput)
	return sb.String()
}

// persistTurn stores the session turn for cross-session continuity and records
// the turn's cost denominator for tokens-per-verified-work.
// Best-effort: failures are logged but do not interrupt execution.
func (e *Executor) persistTurn(ctx context.Context, input string, intent perception.Intent, result *ExecutionResult, telemetry turnTelemetry) {
	if result == nil {
		return
	}
	e.mu.RLock()
	persister := e.sessionPersister
	sid := e.sessionID
	historyLen := len(e.conversationHistory)
	e.mu.RUnlock()

	// Determine session ID
	sessionID := sid
	if sessionID == "" {
		sessionID = "default"
	}

	// Turn number based on conversation history length (each turn = user + assistant = 2 entries)
	turnNumber := historyLen / 2

	// Cost denominator: usage delta across this turn plus the kernel verdict.
	promptTokens, completionTokens := telemetry.usageBefore.delta(snapshotTurnUsage(ctx, sessionID))
	outcome := e.resolveTurnOutcome(result)
	// The time split to this point: persisting is the turn's last phase, and
	// the same split goes on the result the chat renders.
	result.Timing = turntime.From(ctx).Snapshot()
	e.assertTurnCost(turnCost{
		sessionID:        sessionID,
		turnNumber:       turnNumber,
		promptTokens:     promptTokens,
		completionTokens: completionTokens,
		toolCalls:        result.ToolCallsExecuted,
		outcome:          outcome,
		timing:           result.Timing,
	})

	// Report the turn to the learning sink with the same verdict turn_cost
	// records. This runs before the persister check on purpose: a delegated
	// task clone has no persister (see CloneForTask) and returning early would
	// have skipped exactly the executions worth learning from.
	e.recordContextFeedback(ContextFeedbackRecord{
		SessionID:  sessionID,
		TurnNumber: turnNumber,
		IntentVerb: intent.Verb,
		Verified:   outcome == types.MangleAtom("/done"),
	}, telemetry)

	provider, model := e.servingIdentity(ctx, intent.Verb)
	e.recordTurn(TurnRecord{
		SessionID:        sessionID,
		TurnNumber:       turnNumber,
		IntentVerb:       intent.Verb,
		Task:             input,
		Response:         result.Response,
		Outcome:          outcome,
		Err:              result.Error,
		AtomIDs:          turnAtomIDs(telemetry),
		Duration:         result.Duration,
		ToolCalls:        result.ToolCallsExecuted,
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		Provider:         provider,
		Model:            model,
	})
	// And what the turn taught its persona, into the persona's own store.
	e.recordShardLearnings(intent.Verb, input, outcome, result)

	if persister == nil {
		return
	}

	// Serialize intent for storage
	intentJSON, err := json.Marshal(intent)
	if err != nil {
		logging.Get(logging.CategorySession).Debug("Failed to marshal intent for persistence: %v", err)
		intentJSON = []byte("{}")
	}

	atomsJSON := compilationAtomsJSON(telemetry.compileResult)

	// Store asynchronously to avoid blocking the response
	go func() {
		if storeErr := persister.StoreSessionTurn(
			sessionID,
			turnNumber,
			input,
			string(intentJSON),
			result.Response,
			atomsJSON,
		); storeErr != nil {
			logging.Get(logging.CategorySession).Warn("Failed to persist session turn %d: %v", turnNumber, storeErr)
		} else {
			logging.SessionDebug("Persisted session turn %d for session %s", turnNumber, sessionID)
		}
	}()
}

// admitResponseControls reads a response's Piggyback envelope once, applies its
// control effects, and returns the surface (user-facing text). The response
// then carries the surface as its Text and is marked ControlsApplied, so
// nothing downstream (the task tail, a later round, a forced final answer) can
// read that display text as control input again: an answer that explains the
// Piggyback format may contain a well-formed envelope of its own, and parsing
// it as the model's controls would apply an example.
//
// A response that was already admitted returns its Text unchanged. A reply
// that carried no envelope is returned as written, still marked, because
// plain text has no controls to find. A reply that was ambiguous (a repeated
// key, two envelopes) has no controls and its Text becomes the host's notice.
//
// Controls that did not take effect are carried to the user as notices on
// result (nil result: the notices are only logged). Best-effort by design:
// parsing never fails the turn.
//
//   - Self-correction signals (logged + asserted to kernel)
//   - Memory operations (applied through the shared scoped implementation)
//   - Mangle updates (asserted to kernel via processMangleUpdatesFromEnvelope)
//   - Context feedback (logged for spreading activation tuning)
func (e *Executor) admitResponseControls(resp *types.LLMToolResponse, result *ExecutionResult) string {
	if resp == nil {
		return ""
	}
	if resp.ControlsApplied {
		return resp.Text
	}
	processed := articulation.ProcessLLMResponseAllowPlain(resp.Text)
	surface, dispositions := e.applyPiggybackControls(processed)
	carryControlNotices(result, dispositions)
	if processed.Control != nil || processed.Admission == articulation.AdmissionAmbiguous {
		resp.Rewrite(surface, resp.ToolCalls)
	}
	resp.ControlsApplied = true
	return surface
}

// carryControlNotices puts a notice on the turn for every control that did not
// take full effect. A kernel update refused by policy is excluded: the
// constitutional override already put its own safety notice on the surface.
func carryControlNotices(result *ExecutionResult, dispositions []articulation.ControlDisposition) {
	for _, d := range dispositions {
		if d.Took() || (d.Kind == articulation.ControlMangleUpdate && d.Stage == articulation.StageRejectedPolicy) {
			continue
		}
		notice := d.Notice()
		logging.Get(logging.CategorySession).Warn("Control did not take effect: %s", notice)
		if result != nil {
			result.safetyNotices = append(result.safetyNotices, notice)
		}
	}
}

// applyPiggybackControls applies the effects of one admitted envelope, exactly
// once, and returns its surface with the disposition of every control the
// parser removed, the policy refused, or a store failed. A response with no
// control packet returns its surface and nothing else.
func (e *Executor) applyPiggybackControls(processed *articulation.ProcessedLLMResponse) (string, []articulation.ControlDisposition) {
	dispositions := append([]articulation.ControlDisposition(nil), processed.Dispositions...)
	if processed.Control == nil {
		// No control packet found — return raw surface as-is
		return processed.Surface, dispositions
	}

	logging.Session("Piggyback control packet detected (method=%s, confidence=%.2f)",
		processed.ParseMethod, processed.Confidence)

	// Build envelope for helper functions
	envelope := articulation.PiggybackEnvelope{
		Surface: processed.Surface,
		Control: *processed.Control,
	}

	// --- Self-Correction ---
	if articulation.HasSelfCorrection(envelope) {
		hypothesis := envelope.Control.SelfCorrection.Hypothesis
		logging.Session("Piggyback self-correction triggered: %s", hypothesis)

		// Assert self-correction fact to kernel for autopoiesis tracking
		if e.kernel != nil {
			if err := e.kernel.Assert(types.Fact{
				Predicate: "self_correction",
				Args:      []any{hypothesis, time.Now().Unix()},
			}); err != nil {
				logging.Get(logging.CategorySession).Warn("Failed to assert self_correction fact: %v", err)
			}
		}
	}

	// --- Memory Operations ---
	if articulation.HasMemoryOperations(envelope) {
		memOps := envelope.Control.MemoryOperations
		logging.Session("Piggyback memory operations: %d total", len(memOps))

		// Log by operation type for visibility
		for _, opType := range []string{"promote_to_long_term", "forget", "store_vector", "note"} {
			ops := articulation.GetMemoryOperationsByType(envelope, opType)
			if len(ops) > 0 {
				for _, op := range ops {
					logging.SessionDebug("Piggyback memory op: %s key=%s value=%.100s", op.Op, op.Key, op.Value)
				}
			}
		}

		// Land each operation where the chat compressor lands it: a note as
		// session_note in the kernel, a promotion and a vector in the
		// session's store. Until 2026-09-25 this asserted
		// memory_operation(Op, Key, Value), which no .mg file declares, so no
		// rule or query ever read what the model asked to remember on this path.
		var kernel working.MemoryKernel
		if e.kernel != nil {
			kernel = e.kernel
		}
		store := e.memoryStore()
		dispositions = append(dispositions, working.ApplyMemoryOperations(kernel, store, memOps)...)
	}

	// --- Mangle Updates ---
	if len(envelope.Control.MangleUpdates) > 0 {
		logging.Session("Piggyback mangle_updates: %d atoms", len(envelope.Control.MangleUpdates))
		dispositions = append(dispositions, e.processMangleUpdatesFromEnvelope(&envelope, processed.MangleOrigins)...)
	}

	// --- Context Feedback ---
	// The model has just told us which of the context we assembled earned its
	// tokens. This used to be logged and dropped on every path but the chat
	// TUI, which is the one path that was already keeping it. Stash it for
	// persistTurn, which has the turn number and the compiled manifest the
	// rating has to be filed against.
	if envelope.Control.ContextFeedback != nil {
		fb := envelope.Control.ContextFeedback
		logging.Session("Piggyback context feedback: usefulness=%.2f, helpful=%d, noise=%d",
			fb.OverallUsefulness, len(fb.HelpfulFacts), len(fb.NoiseFacts))
		if fb.MissingContext != "" {
			logging.SessionDebug("Piggyback missing context: %s", fb.MissingContext)
		}
		e.stashContextFeedback(fb)
	}

	// --- Intent Classification ---
	ic := envelope.Control.IntentClassification
	if ic.Category != "" || ic.Verb != "" {
		logging.SessionDebug("Piggyback intent: category=%s verb=%s target=%s confidence=%.2f",
			ic.Category, ic.Verb, ic.Target, ic.Confidence)
	}

	// Return only the surface response (control data has been routed to
	// kernel) -- the envelope's, not the parse's: blocking an unsafe
	// mangle_update prefixes the surface with a safety notice
	// (ApplyConstitutionalOverride), and returning the parse's copy dropped it,
	// so the user was never told the model had tried to write a protected
	// fact. The single-shot Piggyback path kept the notice; every path that
	// promotes an envelope through here did not.
	return envelope.Surface, dispositions
}

// turnSeq numbers turn verdicts across the process, so two executors sharing a
// kernel never mint the same turn.
var turnSeq atomic.Uint64

// newTurnAtom mints the key every fact of one turn verdict carries. The kernel
// is shared -- CloneForTask hands the same one to every delegated task, and a
// campaign runs tasks side by side -- so the verb cannot be a turn's identity:
// two concurrent /fix turns read each other's gates under it (external audit
// F1, 2026-09-19). The process id keeps two processes' turns apart in anything
// that outlives one of them.
func newTurnAtom() types.MangleAtom {
	return types.MangleAtom(fmt.Sprintf("/turn_%d_%d", os.Getpid(), turnSeq.Add(1)))
}

// turnAtom is this turn's key in the kernel, minted the first time a forcing
// round or the closure asks for it.
func (r *ExecutionResult) turnAtom() types.MangleAtom {
	if r.turn == "" {
		r.turn = newTurnAtom()
	}
	return r.turn
}

// assertTurnWrites asserts turn_written for each path the turn has written
// and not yet asserted, with its lower-case extension, and turn_doc_write for
// each that lies under a path the workspace's nerd.md declares as docs: the
// corpus decides from those what evidence the write owes (turn_owes_gate). A
// turn only adds writes, so a fact asserted before a forcing round is still
// true at the closure.
//
// Whether each written path is net unchanged is measured again on every call,
// because a later round can revert a write or redo a reverted one:
// turn_write_reverted names the paths whose bytes on disk are their pre-image,
// and the corpus owes nothing for those (turn_net_written).
func (e *Executor) assertTurnWrites(turn types.MangleAtom, result *ExecutionResult) {
	e.retractTurnPredicates(turn, "turn_write_reverted")
	for _, path := range result.WrittenPaths {
		if writeReverted(e.workspaceForVerification(), path, result.PreWriteContents) {
			e.assertTurnFact(types.Fact{Predicate: "turn_write_reverted", Args: []any{turn, types.MangleString(path)}})
		}
	}
	if result.writtenAsserted == nil {
		result.writtenAsserted = make(map[string]bool, len(result.WrittenPaths))
	}
	docs := e.docPaths(result)
	for _, path := range result.WrittenPaths {
		key := string(turn) + "\x00" + path
		if result.writtenAsserted[key] {
			continue
		}
		ext := strings.ToLower(filepath.Ext(path))
		if _, ok := projectdoc.MatchPaths(docs, path); ok {
			if !e.assertTurnFact(types.Fact{Predicate: "turn_doc_write", Args: []any{turn, types.MangleString(path)}}) {
				continue
			}
		}
		if ext == ".go" && strings.HasSuffix(strings.ToLower(path), "_test.go") {
			if !e.assertTurnFact(types.Fact{Predicate: "turn_test_go_written", Args: []any{turn, types.MangleString(path)}}) {
				continue
			}
		}
		if e.assertTurnFact(types.Fact{Predicate: "turn_written", Args: []any{turn, types.MangleString(path), types.MangleString(ext)}}) {
			result.writtenAsserted[key] = true
		}
	}
}

// docPaths is the workspace's nerd.md docs: list, read once per turn. A
// nerd.md that does not parse declares no docs, and the writes owe what any
// file owes: the cautious side.
func (e *Executor) docPaths(result *ExecutionResult) []string {
	if !result.docsLoaded {
		result.docsLoaded = true
		docs, err := projectdoc.DocPaths(e.workspaceForVerification())
		if err != nil {
			logging.Get(logging.CategorySession).Warn("nerd.md docs: list unreadable; every write owes what its extension owes: %v", err)
		}
		result.docs = docs
	}
	return result.docs
}

// assertTurnVerb asserts turn_verb, the intent the turn serves, once: what
// the turn's writes owe can depend on it (a behaviour change owes /pinned), and
// a forcing round asks before the closure asserts turn_evidence, which carries
// the verb too.
func (e *Executor) assertTurnVerb(turn types.MangleAtom, verb string, result *ExecutionResult) {
	verb = strings.TrimSpace(verb)
	if (result.verbAsserted && result.verbAssertedTurn == turn) || verb == "" {
		return
	}
	if e.assertTurnFact(types.Fact{Predicate: "turn_verb", Args: []any{turn, types.MangleAtom(verb)}}) {
		result.verbAsserted = true
		result.verbAssertedTurn = turn
	}
}

// assertTurnFact asserts one fact of this turn's verdict and records it for
// cleanupTurnFacts, which retracts exactly what was recorded.
func (e *Executor) assertTurnFact(fact types.Fact) bool {
	if err := e.kernel.Assert(fact); err != nil {
		logging.Get(logging.CategorySession).Warn("failed to assert %s%v: %v", fact.Predicate, fact.Args, err)
		return false
	}
	e.mu.Lock()
	e.turnFacts = append(e.turnFacts, fact)
	e.mu.Unlock()
	logging.Get(logging.CategorySession).Debug("asserted %s%v", fact.Predicate, fact.Args)
	return true
}

// assertTurnFactsBatch asserts a slice of turn-scoped facts in one kernel
// batch and records them for cleanupTurnFacts.
func (e *Executor) assertTurnFactsBatch(facts []types.Fact) bool {
	if len(facts) == 0 {
		return true
	}
	if err := e.kernel.AssertBatch(facts); err != nil {
		logging.Get(logging.CategorySession).Warn("failed to assert batch (%d facts, first %s): %v", len(facts), facts[0].Predicate, err)
		return false
	}
	e.mu.Lock()
	e.turnFacts = append(e.turnFacts, facts...)
	e.mu.Unlock()
	return true
}

// assertTurnEvidence records this turn's observable outcome (Go measures) as
// facts keyed by the turn, so the policy corpus can derive the verdict (Mangle
// decides): one turn_evidence fact, the gates, the coverage debt, the
// acceptance witness and the files the turn created. cleanupTurnFacts retracts
// them on every checkHollowSuccess path, so a later turn never sees them, and
// they are keyed by turn, so a concurrent one never does either.
func (e *Executor) assertTurnEvidence(turn types.MangleAtom, verb string, result *ExecutionResult) {
	if e.kernel == nil || result == nil {
		return
	}
	// The mechanical gates are evidence about the workspace, and the policy
	// corpus already asks for them by name. Assert them before turn_evidence
	// so !turn_build_red(Turn) can exclude turn_executed on the same pass.
	e.recordBuildState(turn, result)
	// A receipted change a later, unobserved writer replaced no longer
	// describes the file: its validation must not withhold (or vouch for)
	// bytes that are gone.
	e.assertSupersededEffects(turn, result)
	// What each call still owes now, read before the turn's facts go: the
	// parent receives this, not the recovery cached when the call returned.
	e.recordEffectClosure(turn, result)
	if result.Acceptance != nil && result.Acceptance.Status == "verified" {
		e.assertTurnFact(types.Fact{Predicate: "turn_acceptance", Args: []any{turn, result.Acceptance.ContractID, result.Acceptance.After}})
	}
	if result.SelfReportedIncomplete {
		e.assertTurnFact(types.Fact{Predicate: "turn_self_reported_incomplete", Args: []any{turn}})
	}
	claimedOutput := types.MangleAtom("/false")
	if responsePresentsTestRunnerOutput(result.Response) {
		claimedOutput = types.MangleAtom("/true")
	}
	dreamMode := types.MangleAtom("/false")
	if e.sessionContext != nil && e.sessionContext.DreamMode {
		dreamMode = types.MangleAtom("/true")
	}
	// A test run by the executor's own post-edit gate is execution, not a
	// claim: the model may quote that output in its answer. Only a run that
	// actually ran counts; a skipped gate produced nothing to quote.
	testRuns := result.TestRunCalls

	if result.TestCheck.Ran {
		testRuns++
	}
	e.assertTurnFact(types.Fact{Predicate: "turn_evidence", Args: []any{
		turn,
		types.MangleAtom(verb),
		result.SuccessfulToolCalls,
		result.WriteToolEffects,
		testRuns,
		claimedOutput,
		dreamMode,
	}})
	// The files this turn created, from the executor's own record: the
	// new-source obligation (turn_missing_test) joins only these, so a file
	// another turn created -- or one the world scanner found -- cannot raise
	// or discharge it.
	e.mu.RLock()
	sources := append([]string(nil), e.turnCreatedSources...)
	tests := append([][2]string(nil), e.turnCreatedTests...)
	e.mu.RUnlock()
	sources = e.retainExistingCreatedFiles(sources)
	tests = e.retainExistingCreatedTests(tests)
	seen := make(map[string]bool, len(sources)+len(tests))
	for _, file := range sources {
		if !seen[file] {
			seen[file] = true
			e.assertTurnFact(types.Fact{Predicate: "turn_created_source", Args: []any{turn, types.MangleString(file)}})
		}
	}
	for _, pair := range tests {
		if key := pair[0] + "\x00" + pair[1]; !seen[key] {
			seen[key] = true
			e.assertTurnFact(types.Fact{Predicate: "turn_created_test", Args: []any{turn, types.MangleString(pair[0]), types.MangleString(pair[1])}})
		}
	}
	e.assertTurnVerb(turn, verb, result)
	e.assertTurnWrites(turn, result)
	// The changed elements ride the closure with the writes: they measure the
	// workspace as the last post-edit round left it, and no forcing round
	// consults them yet.
	e.assertTurnElements(turn, result)
}

// retainExistingCreatedFiles drops entries for files that no longer exist at
// verdict time, so a Go source created then deleted in the same turn owes no
// test. A file that still exists is kept unchanged, so its obligation is
// exactly what it was. When the workspace cannot be resolved the existence
// cannot be determined and everything is kept, preserving the previous
// behaviour rather than pruning on an uncertain signal.
func (e *Executor) retainExistingCreatedFiles(sources []string) []string {
	kept := make([]string, 0, len(sources))
	for _, s := range sources {
		if e.createdFilePresence(s) != createdFileAbsent {
			kept = append(kept, s)
		}
	}
	return kept
}

// retainExistingCreatedTests requires a confirmed file at verdict time.
// Missing or unresolvable tests cannot discharge a surviving source.
func (e *Executor) retainExistingCreatedTests(tests [][2]string) [][2]string {
	kept := make([][2]string, 0, len(tests))
	for _, p := range tests {
		if e.createdFilePresence(p[0]) == createdFilePresent {
			kept = append(kept, p)
		}
	}
	return kept
}

type createdFileStatus uint8

const (
	createdFileUnknown createdFileStatus = iota
	createdFileAbsent
	createdFilePresent
)

// createdFilePresence distinguishes a regular file from confirmed absence.
// Ambiguous paths retain recorded source obligations but cannot provide test coverage.
func (e *Executor) createdFilePresence(canonical string) createdFileStatus {
	canonical = strings.TrimSpace(canonical)
	if canonical == "" {
		return createdFileAbsent
	}
	phys := filepath.FromSlash(canonical)
	if !filepath.IsAbs(phys) {
		ws := e.workspaceForVerification()
		if strings.TrimSpace(ws) == "" {
			return createdFileUnknown
		}
		phys = filepath.Join(ws, phys)
	}
	info, err := os.Stat(phys)
	if err == nil {
		if info.Mode().IsRegular() {
			return createdFilePresent
		}
		return createdFileUnknown
	}
	// Windows can classify a path below a regular file as NotExist.
	// Confirm the missing suffix begins under a reachable directory.
	for os.IsNotExist(err) {
		if _, err := os.Lstat(phys); !os.IsNotExist(err) {
			// A dangling alias or a path that changed while we checked.
			return createdFileUnknown
		}
		parent := filepath.Dir(phys)
		if parent == phys {
			break
		}
		phys = parent
		info, err = os.Stat(phys)
		if err == nil && info.IsDir() {
			return createdFileAbsent
		}
	}
	return createdFileUnknown
}

// recordBuildState asserts this turn's mechanical measurements as the facts
// the policy corpus reads: build_state/1 and test_state/1 for the session,
// the per-turn rows the derived gates read, and turn_gate/3 for /pinned.
// /build is not asserted here. The policy derives it from the measurements.
//
// Until this existed the field below it tracked was written by nothing —
// perTurnBuildStateFacts named a recordBuildState that was not in the tree, the
// only build_state assertions in the repo were in a test, and so the
// !build_state(/failing) conjunct of turn_executed
// (internal/core/defaults/policy/coder_safety.mg) excluded nothing in
// production: a turn whose build failed could still be turn_executed, and with
// an acceptance contract, turn_done.
//
// Only an affirmative verdict is asserted. A skipped, canceled or
// indeterminate gate proves nothing about the workspace, and asserting
// /passing for it would be the same guess this seam exists to delete —
// while asserting /failing would fail turns on a missing Go toolchain.
//
// Two facts per gate. build_state/1 and test_state/1 are the session-global
// workspace state the rest of the corpus reads (commit_gate.mg, tdd_loop.mg,
// context_compilation.mg) and other producers also write. turn_gate/3 is the
// same measurement keyed by this turn, and it is the only gate evidence the
// turn verdict (coder_safety.mg turn_verified / turn_executed /
// turn_build_failed) reads: a global left behind by an earlier turn's tool
// call is not this turn's evidence (REVIEW-wave1 F2), and neither is a
// concurrent turn's gate. Both are retracted with the turn's other evidence.
func (e *Executor) recordBuildState(turn types.MangleAtom, result *ExecutionResult) {
	if e.kernel == nil || result == nil {
		return
	}
	// /pinned is this function's assertion. /build, /test, /vet, /test_run,
	// /check and /test_retention are derived (coder_safety.mg): asserting
	// turn_gate for them here would be a second source for one gate.
	// build_state and test_state stay the raw exits. A build that fails
	// only outside this turn is still a failing build; the turn is not
	// charged for it, and that charge is the derived gate, not this fact.
	stateOf := func(verdict VerifyOutcome) (types.MangleAtom, bool) {
		switch verdict {
		case VerifyPassed:
			return types.MangleAtom("/passing"), true
		case VerifyFailed:
			return types.MangleAtom("/failing"), true
		default:
			return "", false
		}
	}
	if state, ok := stateOf(result.BuildCheck.Verdict()); ok {
		e.assertTurnFact(types.Fact{Predicate: "build_state", Args: []any{state}})
	}
	// recordBuildState has no caller context. The list is bounded by
	// buildVerifyTimeout inside runVerificationCommand, the same budget
	// the build itself just ran under.
	e.syncBuildGateFacts(context.Background(), turn, result)
	// test_state stays the raw suite exit. suiteExit includes an importer
	// run that failed or did not finish; the charge for that run is the
	// derived /test gate, which still passes when every named failure
	// predates the turn.
	if state, ok := stateOf(suiteExit(result)); ok {
		e.assertTurnFact(types.Fact{Predicate: "test_state", Args: []any{state}})
	}
	e.syncTestGateFacts(turn, result)
	e.syncVetGateFacts(turn, result)
	e.syncRemovedTestGateFacts(turn, removedTestFunctions(
		e.workspaceForVerification(), result.WrittenPaths, result.PreWriteContents))
	// Writes recorded on the result, and a test run recorded only on the
	// pointer, join the clock the tool loop already uses. The turn argument
	// is the key the caller is closing, which is not always result.turnAtom().
	e.ensureWriteSequenced(turn, result)
	e.ensurePointerTestRun(turn, result)
	if state, ok := stateOf(result.PinCheck.Verdict()); ok {
		e.assertTurnFact(types.Fact{Predicate: "turn_gate", Args: []any{turn, types.MangleAtom("/pinned"), state}})
	}
	// Coverage debt rides with the gates: asserted here, retracted with them.
	// The corpus withholds turn_verified while any holds and names it as
	// turn_missing_evidence(Turn, /tests_not_written) or
	// (Turn, /changed_code_unexecuted).
	for _, path := range result.UntestedPaths {
		e.assertTurnFact(types.Fact{Predicate: "turn_untested", Args: []any{turn, path}})
	}
	for _, path := range uncoveredPaths(e.workspaceForVerification(), result) {
		e.assertTurnFact(types.Fact{Predicate: "turn_uncovered", Args: []any{turn, path}})
	}
	// The same run, named per changed element. The profile cannot say which
	// test executed an element, so the uncovered fact is only the element it
	// never executed, and the measured fact is the element whose statements
	// the profile contains at all. witness.mg reads both (witness_executed);
	// turn_uncovered above now holds only what lies outside changed elements.
	for _, ref := range result.ElementMeasured {
		e.assertTurnFact(types.Fact{
			Predicate: "turn_element_measured",
			Args:      []any{turn, types.MangleString(ref)},
		})
	}
	for _, ref := range result.ElementUncovered {
		e.assertTurnFact(types.Fact{
			Predicate: "turn_element_uncovered",
			Args:      []any{turn, types.MangleString(ref)},
		})
	}
	// The gate's parsed run is asserted by syncTestGateFacts, with the
	// baseline names. A second call here would assert the rows twice.
}

// uncoveredPaths names each file holding blocks of this turn's changed code
// that no test executes, once, as the turn wrote it: the profile's
// import-qualified path is matched to the written path it ends with, and a
// block with no written match keeps its profile path.
//
// Only blocks outside every turn_changed_element span of their file (W6,
// witness_uncovered.go): a block inside a changed element is judged at
// element level (turn_unwitnessed), and naming it here too would put
// /changed_code_unexecuted and /change_unwitnessed over the same block.
func uncoveredPaths(workspace string, result *ExecutionResult) []string {
	if result == nil || len(result.UncoveredBlocks) == 0 {
		return nil
	}
	spansByPath := make(map[string][]LineRange)
	spansFor := func(written string) []LineRange {
		if spans, ok := spansByPath[written]; ok {
			return spans
		}
		var spans []LineRange
		if pre, ok := preImageFor(workspace, written, result.PreWriteContents); ok {
			spans = changedElementSpans(workspace, written, pre)
		}
		spansByPath[written] = spans
		return spans
	}
	seen := make(map[string]bool)
	var paths []string
	for _, b := range result.UncoveredBlocks {
		path := NormalizeCoverPath(b.File)
		matched := ""
		for _, written := range result.WrittenPaths {
			if blockIn(b, written) {
				matched = written
				path = NormalizeCoverPath(written)
				break
			}
		}
		if matched != "" && !uncoveredOutsideChangedElements(b, spansFor(matched)) {
			continue
		}
		if !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	return paths
}

// turnRows returns the rows of a turn-keyed predicate that belong to this
// turn. Every verdict relation carries the turn as its first argument, and a
// row with another turn's key is another execution's verdict.
func (e *Executor) turnRows(predicate string, turn types.MangleAtom) ([]types.Fact, error) {
	facts, err := e.kernel.Query(predicate)
	if err != nil {
		return nil, err
	}
	var own []types.Fact
	for _, f := range facts {
		if len(f.Args) > 0 && types.ExtractString(f.Args[0]) == string(turn) {
			own = append(own, f)
		}
	}
	return own, nil
}

// consumeHollowSuccessVerdict is the Go consumer of the policy-derived
// hollow_success verdict. hollow_success carries the failure reason; a
// present fact for this turn fails it with the matching hollow-success error.
// Query failures degrade to the imperative fallbacks below so MockKernel unit
// tests and degraded kernels still gate.
func (e *Executor) consumeHollowSuccessVerdict(turn types.MangleAtom, verb string, result *ExecutionResult) error {
	if e.kernel == nil {
		logging.Get(logging.CategorySession).Debug("checkHollowSuccess: nil kernel, using Go fallback checks (verb %s)", verb)
		return nil
	}
	if hollowFacts, qerr := e.turnRows("hollow_success", turn); qerr != nil {
		logging.Get(logging.CategorySession).Debug("checkHollowSuccess: hollow_success query failed: %v", qerr)
	} else if len(hollowFacts) > 0 {
		reasons := make([]string, 0, len(hollowFacts))
		for _, hf := range hollowFacts {
			r := ""
			if len(hf.Args) > 1 {
				r = types.ExtractString(hf.Args[1])
			}
			reasons = append(reasons, r)
		}
		sort.Strings(reasons)
		reason := reasons[0]
		switch reason {
		case "requires side effects but no tool call succeeded":
			attempted := 0
			if result != nil {
				attempted = result.ToolCallsExecuted
			}
			return newHollowSuccessError(
				"intent %s requires side effects but no tool calls completed successfully (attempted=%d)",
				verb, attempted,
			)
		case "write-oriented intent completed without a recognized write-mutation tool":
			calls := 0
			if result != nil {
				calls = result.ToolCallsExecuted
			}
			return newHollowSuccessError(
				"write-oriented intent %s completed without a recognized write-mutation tool (tool_calls=%d)",
				verb, calls,
			)
		case "response presents test-runner output but no test-execution tool ran":
			return newHollowSuccessError("response presents test-runner output but no test-execution tool ran this turn (verb %s)", verb)
		case "new source was created without a test file":
			// The reason derives from turn_missing_test for this turn, so the
			// file it names is this turn's creation and nothing older.
			var files []string
			if missing, merr := e.turnRows("turn_missing_test", turn); merr == nil {
				for _, f := range missing {
					if len(f.Args) > 1 {
						files = append(files, types.ExtractString(f.Args[1]))
					}
				}
			}
			if len(files) == 0 {
				return newHollowSuccessError("turn created Go source without a test file (verb %s)", verb)
			}
			sort.Strings(files)
			return newHollowSuccessError("turn created Go source %s without a test file (verb %s)", files[0], verb)
		default:
			return newHollowSuccessError("policy blocked hollow completion for intent %s (reason %s)", verb, reason)
		}
	}
	// Fallback for kernels without the turn_evidence rules (unit-test mocks):
	// imperative checks mirror the policy verdict so MockKernel turns still
	// gate. Policy decides when available; this only runs when no
	// hollow_success fact was derived for the turn.
	if result != nil {
		if e.intentRequiresToolCall(verb) || e.writeOrientedIntent(verb) {
			if result.SuccessfulToolCalls == 0 {
				return newHollowSuccessError(
					"intent %s requires side effects but no tool calls completed successfully (attempted=%d)",
					verb, result.ToolCallsExecuted,
				)
			}
		}
		if e.writeOrientedIntent(verb) && result.WriteToolEffects == 0 {
			return newHollowSuccessError(
				"write-oriented intent %s completed without a recognized write-mutation tool (tool_calls=%d)",
				verb, result.ToolCallsExecuted,
			)
		}
	}
	return nil
}

// turnVerdict is what the kernel says about the turn whose evidence is still
// asserted. It is read once, in consumeTurnDoneSignal, and every surface that
// wants to know how the turn went reads the atom that read produced —
// result.TurnOutcome — rather than asking the kernel again or inspecting the
// checks itself.
type turnVerdict struct {
	// Answered is false when there was no kernel to ask (MockKernel unit
	// tests, degraded runtime). A consumer must not read "no verdict" as
	// "not done": it means nothing was asked.
	Answered bool

	// Done is turn_done — executed AND verified.
	Done bool

	// BuildFailed is turn_build_failed: build_state(/failing) this turn.
	BuildFailed bool

	// Missing are the turn_missing_evidence atoms (/build_not_green,
	// /tests_not_green). Empty for a verified turn and for a turn that
	// changed nothing.
	Missing []string

	// Unwitnessed are the turn_unwitnessed refs (fn:<pkg>.<Name>) behind a
	// /change_unwitnessed atom: the changed elements no passing test
	// executed. Empty unless that atom holds.
	Unwitnessed []string

	// Owed are the gates the corpus derived the turn owed (turn_owes_gate).
	Owed []string
}

// consumeTurnDoneSignal is THE read of the turn's verdict from the kernel.
//
// It used to query turn_done, compare the row count to one, and write two Debug
// lines — the single completion signal had no consumer at all, and could not
// have had one: turn_done needed turn_acceptance, which only `nerd fix
// --acceptance` ever produced, so on every chat turn, campaign task and
// observer run the query was answered "no" by construction.
//
// Now the corpus derives verification from the mechanical gates
// (turn_verified, coder_safety.mg) and this is where that lands. It must be
// called while the per-turn facts are still asserted — cleanup retracts them
// and the derivation goes with them.
func (e *Executor) consumeTurnDoneSignal(turn types.MangleAtom, verb string) turnVerdict {
	var v turnVerdict
	if e.kernel == nil {
		logging.Get(logging.CategorySession).Debug("turn verdict: no kernel to ask for verb %s", verb)
		return v
	}
	v.Answered = true

	if doneFacts, derr := e.turnRows("turn_done", turn); derr != nil {
		logging.Get(logging.CategorySession).Debug("turn verdict: turn_done query failed: %v", derr)
		v.Answered = false
	} else {
		v.Done = len(doneFacts) > 0
		if len(doneFacts) > 1 {
			logging.Get(logging.CategorySession).Debug("turn verdict: turn_done count=%d for turn %s (expected at most one)", len(doneFacts), turn)
		}
	}

	if failFacts, ferr := e.turnRows("turn_build_failed", turn); ferr != nil {
		logging.Get(logging.CategorySession).Debug("turn verdict: turn_build_failed query failed: %v", ferr)
	} else {
		v.BuildFailed = len(failFacts) > 0
	}

	if missingFacts, merr := e.turnRows("turn_missing_evidence", turn); merr != nil {
		logging.Get(logging.CategorySession).Debug("turn verdict: turn_missing_evidence query failed: %v", merr)
	} else {
		seen := make(map[string]struct{}, len(missingFacts))
		for _, f := range missingFacts {
			if len(f.Args) < 2 {
				continue
			}
			atom := types.ExtractString(f.Args[1])
			if atom == "" {
				continue
			}
			if _, dup := seen[atom]; dup {
				continue
			}
			seen[atom] = struct{}{}
			v.Missing = append(v.Missing, atom)
		}
		sort.Strings(v.Missing)
	}

	v.Unwitnessed = e.turnUnwitnessedRefs(turn)

	if owedFacts, oerr := e.turnRows("turn_owes_gate", turn); oerr != nil {
		logging.Get(logging.CategorySession).Debug("turn verdict: turn_owes_gate query failed: %v", oerr)
	} else {
		seenGate := map[string]bool{}
		for _, f := range owedFacts {
			if gate := types.ArgString(f, 1); gate != "" && !seenGate[gate] {
				seenGate[gate] = true
				v.Owed = append(v.Owed, gate)
			}
		}
		sort.Strings(v.Owed)
	}

	logging.Get(logging.CategorySession).Debug("turn verdict for %s (%s): done=%t build_failed=%t missing=%v", verb, turn, v.Done, v.BuildFailed, v.Missing)
	return v
}

// missingEvidenceSentence renders one turn_missing_evidence atom as the clause
// a human reads. The corpus decides WHICH atoms hold; this only spells them.
func missingEvidenceSentence(atom string) string {
	switch atom {
	case "/build_not_green":
		return "the build was not verified green"
	case "/build_failure_foreign":
		// The packages are not in the atom. verdictSentence appends them
		// from the result, which captured the rows before they were retracted.
		return "the build is broken outside this turn"
	case "/tests_not_green":
		return "the tests were not verified green"
	case "/tests_not_written":
		return "production code was written with no test beside it"
	case "/changed_code_unexecuted":
		return "code this turn changed is executed by no test"
	case "/change_unwitnessed":
		return "a change this turn made was executed by no passing test"
	case "/vet_not_clean":
		return "go vet reports problems this turn introduced"
	case "/test_run_not_green":
		return "no test run passed after this turn's last write"
	case "/test_run_unavailable":
		return "a test check the workspace declares could not run, so what it covers was not tested"
	case "/test_run_no_tests":
		return "the workspace's test check collected no test for what this turn wrote, or no check covers a language it wrote"
	case "/check_not_green":
		return "the campaign acceptance check did not pass after this turn's last write"
	case "/change_not_pinned":
		return "a change this turn made is pinned by no test it wrote: the tests still pass with the change taken out"
	case "/self_reported_incomplete":
		return "the turn's own report says part of the requested work was not done"
	case "/effect_rejected":
		return "a file this turn changed was rejected by its post-action validator and not repaired"
	case "/effect_unmeasured":
		return "a file this turn changed was never measured by a completed validation"
	case "/code_unwired":
		return "a function this turn added is called by no production code and no accepted reason says why"
	case "/family_review_open":
		return "a member of a declared code family changed and a peer was neither changed nor decided to need no change"
	case "/mandate_unmet":
		return "a test an authorized shard agent required did not pass in this turn's own test run"
	default:
		return strings.TrimPrefix(atom, "/")
	}
}

// DescribeMissingEvidence joins the derived reasons into the phrase that
// follows "Unverified: ". Empty when nothing is missing.
func DescribeMissingEvidence(missing []string) string {
	if len(missing) == 0 {
		return ""
	}
	parts := make([]string, 0, len(missing))
	for _, atom := range missing {
		parts = append(parts, missingEvidenceSentence(atom))
	}
	return strings.Join(parts, "; ")
}
