package system

import (
	"codenerd/internal/broker"
	"codenerd/internal/core"
	"codenerd/internal/logging"
	"codenerd/internal/perception"
	"codenerd/internal/prompt"
	"codenerd/internal/session"
	"codenerd/internal/tools"
	"codenerd/internal/types"
	"codenerd/internal/usage"
	"strings"

	"codenerd/internal/store"
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	_ "github.com/mattn/go-sqlite3" // SQLite driver for project corpus
)

// LocalStoreTraceAdapter wraps LocalStore to implement perception.TraceStore.
// Duplicated from chat/session.go to avoid import cycle or dependency on `chat`.
type LocalStoreTraceAdapter struct {
	store *store.LocalStore
}

func createTraceStoreAdapter(s *store.LocalStore) *LocalStoreTraceAdapter {
	return &LocalStoreTraceAdapter{store: s}
}

func (a *LocalStoreTraceAdapter) StoreReasoningTrace(trace *perception.ReasoningTrace) error {
	// perception.TraceStore expects StoreReasoningTrace(*ReasoningTrace)
	// store.LocalStore.StoreReasoningTrace takes interface{}.
	return a.store.StoreReasoningTrace(trace)
}

func (a *LocalStoreTraceAdapter) LoadReasoningTrace(traceID string) (*perception.ReasoningTrace, error) {
	// Not implemented for now in this adapter context
	return nil, nil
}

// KernelAdapter adapts core.RealKernel to prompt.KernelQuerier.
// It handles type conversion between []interface{} and []core.Fact.
type KernelAdapter struct {
	kernel core.Kernel
}

var (
	_ prompt.KernelScopeProvider = (*KernelAdapter)(nil)
	_ prompt.KernelRetracter     = (*KernelAdapter)(nil)
)

// NewKernelAdapter creates a new KernelAdapter for the given kernel.
// This adapter bridges core.Kernel to prompt.KernelQuerier interface,
// enabling the JIT Prompt Compiler to query the Mangle kernel for
// skeleton atom selection.
func NewKernelAdapter(kernel core.Kernel) *KernelAdapter {
	return &KernelAdapter{kernel: kernel}
}

type kernelCompilationScope struct {
	*KernelAdapter
	base prompt.KernelSnapshotIdentity
}

var (
	_ prompt.KernelCompilationScope   = (*kernelCompilationScope)(nil)
	_ prompt.KernelScopeIdentity      = (*kernelCompilationScope)(nil)
	_ prompt.KernelSnapshotIdentifier = (*KernelAdapter)(nil)
)

// BaseIdentity is the identity of the live-kernel state this scope cloned,
// read under the same lock as the clone.
func (s *kernelCompilationScope) BaseIdentity() (prompt.KernelSnapshotIdentity, bool) {
	return s.base, true
}

func (s *kernelCompilationScope) Close() error {
	// The scope owns an in-memory RealKernel clone. Dropping the final adapter
	// reference discards every compile_context/selector fact in one operation.
	s.KernelAdapter = nil
	return nil
}

// liveRealKernel is the RealKernel a compilation scope snapshots.
func (ka *KernelAdapter) liveRealKernel() *core.RealKernel {
	if ka == nil || ka.kernel == nil {
		return nil
	}
	switch kernel := ka.kernel.(type) {
	case *core.RealKernel:
		return kernel
	case interface{ GetPrimaryRealKernel() *core.RealKernel }:
		return kernel.GetPrimaryRealKernel()
	}
	return nil
}

func toPromptIdentity(id core.SnapshotIdentity) prompt.KernelSnapshotIdentity {
	return prompt.KernelSnapshotIdentity{Instance: id.Instance, Generation: id.Generation, Reusable: id.Reusable}
}

// SnapshotIdentity names the live kernel's current state without cloning it,
// so the prompt compiler can reuse a dynamic-snapshot preflight while the
// kernel has not changed.
func (ka *KernelAdapter) SnapshotIdentity() (prompt.KernelSnapshotIdentity, bool) {
	live := ka.liveRealKernel()
	if live == nil {
		return prompt.KernelSnapshotIdentity{}, false
	}
	return toPromptIdentity(live.SnapshotIdentity()), true
}

// NewCompilationScope snapshots the production kernel for one JIT prompt
// compilation. Selector assertions and queries are therefore isolated across
// concurrent compiles and never mutate the live executive kernel.
func (ka *KernelAdapter) NewCompilationScope() (prompt.KernelCompilationScope, error) {
	if ka == nil || ka.kernel == nil {
		return nil, fmt.Errorf("cannot create prompt compilation scope from nil kernel")
	}
	live := ka.liveRealKernel()
	if live == nil {
		return nil, fmt.Errorf("kernel type %T does not expose a snapshot-capable RealKernel", ka.kernel)
	}
	clone, identity := live.CloneWithIdentity()
	return &kernelCompilationScope{
		KernelAdapter: NewKernelAdapter(clone),
		base:          toPromptIdentity(identity),
	}, nil
}

func (ka *KernelAdapter) Query(predicate string) ([]prompt.Fact, error) {
	facts, err := ka.kernel.Query(predicate)
	if err != nil {
		return nil, err
	}
	// Convert []core.Fact to []prompt.Fact
	result := make([]prompt.Fact, len(facts))
	for i, f := range facts {
		result[i] = prompt.Fact{
			Predicate: f.Predicate,
			Args:      f.Args,
		}
	}
	return result, nil
}

func (ka *KernelAdapter) AssertBatch(facts []any) error {
	var coreFacts []core.Fact
	for _, f := range facts {
		switch v := f.(type) {
		case core.Fact:
			coreFacts = append(coreFacts, v)
		case prompt.Fact:
			// Typed selector facts: arguments are already the Go values the
			// parser below would produce (string, int64, types.MangleAtom).
			coreFacts = append(coreFacts, core.Fact{Predicate: v.Predicate, Args: v.Args})
		case string:
			input := strings.TrimSuffix(strings.TrimSpace(v), ".")
			parsed, err := core.ParseGroundFactString(input)
			if err != nil {
				return fmt.Errorf("failed to parse fact string %q: %w", v, err)
			}
			coreFacts = append(coreFacts, parsed)
		default:
			return fmt.Errorf("unsupported fact type: %T", f)
		}
	}
	return ka.kernel.LoadFacts(coreFacts)
}

// Retract removes all facts for a predicate from this adapter's kernel. The
// prompt compiler uses this on compatibility adapters; production compilation
// scopes normally discard their private clone wholesale on Close.
func (ka *KernelAdapter) Retract(predicate string) error {
	if ka == nil || ka.kernel == nil {
		return fmt.Errorf("cannot retract %q from nil kernel", predicate)
	}
	return ka.kernel.Retract(predicate)
}

// perceptionLLMAdapter adapts perception.LLMClient to mcp.LLMClient.
type perceptionLLMAdapter struct {
	client perception.LLMClient
}

func (a *perceptionLLMAdapter) Complete(ctx context.Context, prompt string) (string, error) {
	return a.client.Complete(ctx, prompt)
}

func (a *perceptionLLMAdapter) CompleteWithSystem(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	return a.client.CompleteWithSystem(ctx, systemPrompt, userPrompt)
}

// CompleteWithTools implements types.LLMClient interface for MCP integration.
func (a *perceptionLLMAdapter) CompleteWithTools(ctx context.Context, systemPrompt, userPrompt string, tools []types.ToolDefinition) (*types.LLMToolResponse, error) {
	// Forward to underlying client if it supports tool calling
	if toolClient, ok := a.client.(interface {
		CompleteWithTools(ctx context.Context, systemPrompt, userPrompt string, tools []types.ToolDefinition) (*types.LLMToolResponse, error)
	}); ok {
		return toolClient.CompleteWithTools(ctx, systemPrompt, userPrompt, tools)
	}
	return nil, fmt.Errorf("underlying client does not support CompleteWithTools")
}

// mcpKernelAdapter adapts core.RealKernel to mcp.KernelInterface.
// It converts string facts to core.Fact and handles query results.
type mcpKernelAdapter struct {
	kernel core.Kernel
}

// newMCPKernelAdapter creates a new MCP kernel adapter.
func newMCPKernelAdapter(kernel core.Kernel) *mcpKernelAdapter {
	return &mcpKernelAdapter{kernel: kernel}
}

func (a *mcpKernelAdapter) Assert(fact string) error {
	input := strings.TrimSuffix(strings.TrimSpace(fact), ".")
	parsed, err := core.ParseGroundFactString(input)
	if err != nil {
		return fmt.Errorf("failed to parse fact %q: %w", fact, err)
	}
	return a.kernel.LoadFacts([]core.Fact{parsed})
}

func (a *mcpKernelAdapter) Query(predicate string) ([]map[string]any, error) {
	// 1. Parse the query pattern to identify variables
	queryFact, err := core.ParseFactString(predicate)
	if err != nil {
		// Provide a more helpful error if parsing fails
		return nil, fmt.Errorf("invalid query format '%s': %w", predicate, err)
	}

	// 2. Map variable names to argument indices
	variableMap := make(map[int]string)
	for i, arg := range queryFact.Args {
		if s, ok := arg.(string); ok && strings.HasPrefix(s, "?") {
			variableMap[i] = s[1:] // Trim "?" prefix
		}
	}

	// 3. Execute query to get raw facts
	facts, err := a.kernel.Query(predicate)
	if err != nil {
		return nil, err
	}

	// 4. Transform facts into variable bindings maps
	results := make([]map[string]any, 0, len(facts))
	for _, f := range facts {
		binding := make(map[string]any)

		// If query had variables, extract them
		if len(variableMap) > 0 {
			for idx, varName := range variableMap {
				if idx < len(f.Args) {
					binding[varName] = f.Args[idx]
				}
			}
		}
		// A 0-arity or const-only query has no variables to bind; the empty
		// binding above is itself the match.

		results = append(results, binding)
	}
	return results, nil
}

func (a *mcpKernelAdapter) Retract(fact string) error {
	input := strings.TrimSuffix(strings.TrimSpace(fact), ".")

	parsed, err := core.ParseGroundFactString(input)
	if err != nil {
		return fmt.Errorf("failed to parse fact '%s': %w", fact, err)
	}

	return a.kernel.RetractExactFactsBatch([]core.Fact{parsed})
}

// ============================================================================
// Session Adapters for JITExecutor
// These adapters bridge core types to the types.VirtualStore and
// types.LLMClient interfaces required by session.Executor and session.Spawner.
// The kernel needs none: core.Kernel is types.Kernel, and the session layer is
// handed the kernel itself. A forwarding kernel adapter hides every capability
// it does not forward; the one deleted 2026-09-26 hid ExecSinksReachedBy, so
// no prose_only exemption held in production, and Transaction().
// ============================================================================

// sessionVirtualStoreAdapter adapts core.VirtualStore to types.VirtualStore.
//
// File access through this adapter is read-only and contained
// (system-virtualstore-adapter-policy-v1, rollback posture). ReadFile and
// WriteFile used to call os.ReadFile / os.WriteFile on whatever path they were
// given: a session task asking the interface for a file got it from anywhere on
// disk, and a write skipped the constitution, the Dreamer and the post-action
// validator the executive applies to a routed /write_file. Until a typed,
// policy-preserving file capability exists on VirtualStore, reads resolve inside
// the workspace and writes are refused -- visibly, never by falling back to a
// raw write. Session file mutation goes through the executive (RouteAction).
type sessionVirtualStoreAdapter struct {
	vs *core.VirtualStore
}

var _ types.GeneratedToolExecutor = (*sessionVirtualStoreAdapter)(nil)

func (a *sessionVirtualStoreAdapter) ExecuteGeneratedToolCall(ctx context.Context, request types.GeneratedToolRequest) (types.GeneratedToolReceipt, error) {
	if a == nil || a.vs == nil {
		receipt := types.GeneratedToolReceipt{Request: request, ExitCode: -1, BackendError: fmt.Errorf("generated VirtualStore disconnected")}
		return receipt, &types.GeneratedExecutionError{Receipt: receipt}
	}
	return a.vs.ExecuteGeneratedToolCall(ctx, request)
}

// errSessionAdapterWrite is the refusal WriteFile returns.
var errSessionAdapterWrite = errors.New("session VirtualStore adapter does not write files: route the write through the executive (/write_file) so policy, Dreamer preflight and validation apply")

// containedRead reads path after resolving it inside the workspace root.
func (a *sessionVirtualStoreAdapter) containedRead(path string) ([]byte, error) {
	resolved, err := tools.ResolveWorkspacePath(context.Background(), "", path)
	if err != nil {
		return nil, fmt.Errorf("session read of %q refused: %w", path, err)
	}
	return os.ReadFile(resolved)
}

func (a *sessionVirtualStoreAdapter) ReadFile(path string) ([]string, error) {
	data, err := a.containedRead(path)
	if err != nil {
		return nil, err
	}
	return strings.Split(string(data), "\n"), nil
}

func (a *sessionVirtualStoreAdapter) WriteFile(path string, content []string) error {
	return errSessionAdapterWrite
}

func (a *sessionVirtualStoreAdapter) Exec(ctx context.Context, cmd string, env []string) (string, string, error) {
	return a.vs.Exec(ctx, cmd, env)
}

func (a *sessionVirtualStoreAdapter) ReadRaw(path string) ([]byte, error) {
	return a.containedRead(path)
}

// Compile-time assertion that the production adapter exposes the Dreamer
// preflight and post-action validator seam. Without this, the session
// executor's type assertion silently skips both gates on every non-TUI path.
var _ session.InteractiveExecutiveGate = (*sessionVirtualStoreAdapter)(nil)

// isSessionAdapterDestructiveTool mirrors the core gate's destructive
// classification for interactive tool names (see
// internal/core/virtual_store_interactive_gate.go interactiveToolActionType
// filtered by isDestructiveAction). Only read_file is non-destructive; every
// other mapped tool mutates files or executes code.
func isSessionAdapterDestructiveTool(toolName string) bool {
	effect, err := tools.LookupEffect(toolName)
	return err != nil || effect != tools.EffectRead
}

// PreflightDestructiveToolCall delegates to the wrapped VirtualStore's Dreamer
// gate, satisfying session.InteractiveExecutiveGate so the session executor's
// tool loop runs the safety simulation before destructive tool calls.
//
// Nil handling is deliberately fail-CLOSED for destructive tools, matching the
// core gate's documented policy (every mapped destructive tool requires a
// usable Dreamer): a nil store blocks destructive tools instead of allowing
// them. This differs from the TUI chat adapter
// (cmd/nerd/chat/session_adapters.go), which is fail-OPEN on a nil store to
// preserve its prior behavior.
func (a *sessionVirtualStoreAdapter) PreflightDestructiveToolCall(ctx context.Context, actionID, toolName string, args map[string]any) error {
	if a == nil || a.vs == nil {
		if isSessionAdapterDestructiveTool(toolName) {
			return &core.InteractiveGateError{Reason: "interactive executive gate unavailable: VirtualStore is nil; blocked destructive tool " + toolName}
		}
		return nil
	}
	return a.vs.PreflightDestructiveToolCall(ctx, actionID, toolName, args)
}

// ValidateInteractiveToolResult delegates to the wrapped VirtualStore's
// post-action validator registry, satisfying session.InteractiveExecutiveGate.
// Nil store => no validator holds an opinion, which is unvalidated, never
// verified (the nil store's preflight already refuses destructive tools).
func (a *sessionVirtualStoreAdapter) ValidateInteractiveToolResult(ctx context.Context, actionID, toolName string, args map[string]any, output string, success bool) types.ToolValidation {
	if a == nil || a.vs == nil {
		return types.ToolValidation{State: types.ToolValidationUnvalidated, Reason: "no VirtualStore"}
	}
	return a.vs.ValidateInteractiveToolResult(ctx, actionID, toolName, args, output, success)
}

// Compile-time assertion that the production adapter exposes memory read-back.
// The session executor type-asserts its store against session.MemoryHydrator;
// without these delegations the assertion fails silently and every non-TUI
// turn starts with no learned facts and no prior-session context (observed
// live 2026-09-04: no HydrateLearnings line in the chat process's logs).
var _ session.MemoryHydrator = (*sessionVirtualStoreAdapter)(nil)

// HydrateLearnings delegates to the wrapped VirtualStore. A nil store hydrates
// nothing and reports zero facts, never an error.
func (a *sessionVirtualStoreAdapter) HydrateLearnings(ctx context.Context) (int, error) {
	if a == nil || a.vs == nil {
		return 0, nil
	}
	return a.vs.HydrateLearnings(ctx)
}

// HydrateSessionContext delegates to the wrapped VirtualStore; see
// HydrateLearnings for the nil policy.
func (a *sessionVirtualStoreAdapter) HydrateSessionContext(ctx context.Context, sessionID, query string, shardTypes []string) (int, error) {
	if a == nil || a.vs == nil {
		return 0, nil
	}
	return a.vs.HydrateSessionContext(ctx, sessionID, query, shardTypes)
}

// sessionLLMAdapter adapts perception.LLMClient to types.LLMClient.
//
// It also carries the process usage tracker so every LLM call made through the
// session executor is metered even when the incoming ctx was never tagged by a
// CLI entry point. The ten cmd/nerd call sites that attach the tracker by hand
// (cmd_chat.go, cmd_instruction.go, cmd_direct_actions.go, cmd_advanced.go,
// cmd_interactive.go, chat/process.go, chat/campaign.go, chat/campaign_assault.go)
// become redundant once this seam is proven live, but they are left alone here:
// redundant tagging is harmless because meteredContext never overrides a ctx
// that already carries a tracker.
type sessionLLMAdapter struct {
	client  perception.LLMClient
	tracker *usage.Tracker
}

// meteredContext returns ctx unchanged when it already carries a tracker or
// when the adapter has none (tracker init failed at boot); otherwise it tags
// ctx with the adapter's tracker. Session IDs and shard metadata already on
// the ctx are left untouched.
// Unwrap exposes the wrapped client so broker.Base and broker.IsBrokered can
// walk the decorator chain. Without it this type is opaque to both: Base stops
// here instead of reaching the concrete client, and IsBrokered reports an
// already-metered chain as un-metered. Neither surfaces as an error -- Base's
// callers use a comma-ok type assertion, so a miss reads as "not that engine".
func (a *sessionLLMAdapter) Unwrap() perception.LLMClient { return a.client }

func (a *sessionLLMAdapter) meteredContext(ctx context.Context) context.Context {
	if a == nil || a.tracker == nil {
		return ctx
	}
	if usage.FromContext(ctx) != nil {
		return ctx
	}
	return usage.NewContext(ctx, a.tracker)
}

// auditLLMCall records one call the session executor made in the audit trail
// (llm_response events; `nerd audit facts` exports them). Every model call a
// session makes passes through this adapter, which is why the record is made
// here: the audit trail carried turns, intents, tools, files and safety checks
// but no model call, so a forensic replay could see what the agent did and not
// what it asked. tokens is 0 for the text-only methods, whose clients do not
// return a count.
func (a *sessionLLMAdapter) auditLLMCall(start time.Time, tokens int, err error) {
	model := "unknown"
	if identifier, ok := broker.Base(a.client).(types.ModelIdentifier); ok {
		if provider, name := identifier.ModelIdentity(); name != "" {
			model = name
			if provider != "" {
				model = provider + "/" + name
			}
		}
	}
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	logging.Audit().LLMCall(model, tokens, time.Since(start).Milliseconds(), err == nil, errMsg)
}

func responseTokens(resp *types.LLMToolResponse) int {
	if resp == nil {
		return 0
	}
	if resp.Usage.TotalTokens > 0 {
		return resp.Usage.TotalTokens
	}
	return resp.Usage.InputTokens + resp.Usage.OutputTokens
}

func (a *sessionLLMAdapter) Complete(ctx context.Context, prompt string) (string, error) {
	start := time.Now()
	out, err := a.client.Complete(a.meteredContext(ctx), prompt)
	a.auditLLMCall(start, 0, err)
	return out, err
}

func (a *sessionLLMAdapter) CompleteWithSystem(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	start := time.Now()
	out, err := a.client.CompleteWithSystem(a.meteredContext(ctx), systemPrompt, userPrompt)
	a.auditLLMCall(start, 0, err)
	return out, err
}

func (a *sessionLLMAdapter) CompleteWithTools(ctx context.Context, systemPrompt, userPrompt string, tools []types.ToolDefinition) (*types.LLMToolResponse, error) {
	start := time.Now()
	resp, err := a.client.CompleteWithTools(a.meteredContext(ctx), systemPrompt, userPrompt, tools)
	a.auditLLMCall(start, responseTokens(resp), err)
	return resp, err
}

// ShouldUsePiggybackTools forwards types.PiggybackToolProvider. This adapter
// always claims ToolResultsProvider (it forwards or errors), so the Piggyback
// answer is the only thing that keeps an envelope-only client -- the two CLI
// engines, a grounded Gemini -- off the native tool path, whose first
// continuation fails "does not implement ToolResultsProvider" for them.
func (a *sessionLLMAdapter) ShouldUsePiggybackTools() bool {
	if a == nil || a.client == nil {
		return false
	}
	if p, ok := a.client.(types.PiggybackToolProvider); ok {
		return p.ShouldUsePiggybackTools()
	}
	return false
}

// CompleteWithToolResults forwards multi-turn tool results when the underlying
// perception client implements types.ToolResultsProvider (e.g. XAIClient).
// Without this, the session executor always falls back to single-turn tools
// and coding agents stop after the first tool_use batch.
func (a *sessionLLMAdapter) CompleteWithToolResults(ctx context.Context, systemPrompt string, history []types.Message, tools []types.ToolDefinition) (*types.LLMToolResponse, error) {
	ctx = a.meteredContext(ctx)
	if trp, ok := a.client.(types.ToolResultsProvider); ok {
		start := time.Now()
		resp, err := trp.CompleteWithToolResults(ctx, systemPrompt, history, tools)
		a.auditLLMCall(start, responseTokens(resp), err)
		return resp, err
	}
	// perception clients may implement the interface with perception-local aliases
	type perceptionTRP interface {
		CompleteWithToolResults(ctx context.Context, systemPrompt string, history []types.Message, tools []types.ToolDefinition) (*types.LLMToolResponse, error)
	}
	if trp, ok := a.client.(perceptionTRP); ok {
		start := time.Now()
		resp, err := trp.CompleteWithToolResults(ctx, systemPrompt, history, tools)
		a.auditLLMCall(start, responseTokens(resp), err)
		return resp, err
	}
	return nil, fmt.Errorf("LLM client %T does not implement ToolResultsProvider", a.client)
}

// missingLLMClient.CompleteWithStreaming is defined on the type in factory.go.

func (a *sessionLLMAdapter) CompleteWithStreaming(ctx context.Context, systemPrompt, userPrompt string, forceJSON bool) (<-chan string, <-chan types.StreamResult) {
	ctx = a.meteredContext(ctx)
	return types.StreamWhole(ctx, func(ctx context.Context) (string, []string, error) {
		start := time.Now()
		res, err := a.client.CompleteWithSystem(ctx, systemPrompt, userPrompt)
		a.auditLLMCall(start, 0, err)
		return res, nil, err
	})
}
