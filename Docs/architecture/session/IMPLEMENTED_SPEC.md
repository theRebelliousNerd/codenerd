# session — Implemented Spec (Deep-Dive)

## Optional critic diagnostic ownership

Gopls, Python and TypeScript grounding retain their independent positive
`session.lsp_timeout` budget while observing explicit cancellation and the
operation owner's `WithOwnerStop` channel, even after a caller soft deadline
(`internal/session/build_verify.go:1244`, `:1262`). Cancellation cannot be
detached again by LSP cleanup: the request closes its transport on stop/timeout,
normal completion attempts polite shutdown within the remaining request budget,
and cleanup joins an active close callback (`:1297`). This also unblocks a protocol
write that otherwise cannot observe its caller's context.

`goplsCheck` preserves partial diagnostic lines and names unchecked files
(`internal/session/lsp_diagnostics.go:137`). `serverDiagnostics` similarly checks
stop at initialization and file-open boundaries and retains collected output
(`:275`). The critic gate refuses later diagnostic/review stages once the owner
stops (`internal/session/build_verify.go:941`). It remains advisory; mandatory
build/test gates, permission checks and the review's existing request bounds
retain their contracts. Real in-memory protocol and gate fixtures exercise
owner cancellation and normal completion
(`internal/session/diagnostic_owner_test.go:33`, `:68`, `:133`;
`internal/session/diagnostic_owner_controls_test.go:17`, `:43`, `:71`).

> Last verified against codebase: 2026-08-09
> Status: Living Reference Document  
> Language: Go  
> Module: `codenerd`  
> Primary sources: `internal/session/`  
> Scale: **14** non-test Go ≈ **5,700** lines; **33** test files; **0** package-local `.mg`
> Flagship component: **`Executor`** (`executor.go` + `executor_tools.go`)

---

## 1. Overview

`internal/session` is codeNERD’s **clean execution loop**: a unified, JIT-driven agent runtime that replaced tens of thousands of lines of hardcoded domain-shard Go with a thin executive shell around:

| Concern | Owner outside session | Session role |
|---------|----------------------|--------------|
| Natural-language → intent | `perception.Transducer` | Call + assert `user_intent` |
| Prompt specialization | `prompt` JIT compiler | Build `CompilationContext`, compile, fall back |
| Tool/policy identity | `jit/config` + ConfigFactory | Generate / inject `EffectiveAgentRuntimeConfig` |
| Constitutional permission | Mangle policy via `types.Kernel` | Assert `pending_action`, query `permitted` |
| Tool implementation | `tools.Global()`, Ouroboros `core.ToolRegistry` | Route, timeout, allow-list |
| Side-effect executive layers | `core.VirtualStore` as `InteractiveExecutiveGate` | Preflight + post-validate on interactive path |
| Surface/control envelope | `articulation` | Piggyback parse, mangle_updates filter |

Package slogan (from `executor.go` package comment):

> No shards. No spawn. No factories. Clean.

In practice, **spawn and factories still exist** as higher-level surfaces (`Spawner`, `ConfigFactory` interface), but domain behavior no longer lives as giant Go shard classes. Specialization is JIT config + prompt atoms.

### Shard usage attribution contract

Model usage during a persona turn must carry the active persona's type and stable name through prompt/config compilation, model/tool rounds, critique, and nested work. A consultation or subagent establishes its own identity rather than inheriting its caller's bucket; named workers retain their configured name. Session and per-turn accounting remain independent. Calls outside shard work retain the `unknown` bucket (also used by historical unattributed records); existing totals must not be relabeled without evidence.

Regression checks must exercise the executor, inline delegation, consultation, and subagent entry paths, including setup calls, failed calls with reported usage, and concurrent work. The persisted `by_shard_type` and `by_shard_name` totals must reconcile with the project total.

Wiring: `internal/session/executor.go:816` resolves accounting identity; `internal/session/executor.go:1194` applies it to persona turns; `internal/session/task_executor.go:354`, `internal/session/spawner.go:421`, and `internal/session/subagent.go:279` establish delegated scopes. Regression tests in `internal/session/executor_usage_tracker_test.go` check persisted entry-path attribution, concurrent turns sharing one tracker, and follow-up/critic calls during an editing turn (including a critic provider failure after reporting usage). Direct user-agent verbs keep the agent's name on asynchronous tasks rather than using the generic executor name.

### Consultation evidence freshness

Completed expert answers remain scoped to their execution result. The routing
ladder has no cross-result `/reuse` route: its consultation interface returns
text without evidence receipts, and equal filesystem samples cannot certify
which source, CodeDOM, or knowledge revision produced that text. This explicitly
replaces the former completed-answer cache; it can increase consultation calls
on identical requests. Within-result scoped cards, handoffs, mandates, and
step/repair dealing retain their existing contracts.

The executor and task clones share attempt history containing dispositions,
escalation state, and complete file observations, without answer bodies
(`internal/session/consult_route.go:39`, `internal/session/executor.go:742`).
Each expected path retains either a SHA-256 digest or its read error. Pre-call
observations survive routing; post-call observations are taken immediately on
return, before waiting for sibling calls (`internal/session/expert_spawn.go:93`,
`:112`). At the next route Go emits expected files and typed
before/after/current observations. `consult_file_stable` and
`consult_card_stale` determine coverage in Mangle; only a nonempty fully stable
scope permits failed/empty history to drive escalation or unresolved status
(`internal/core/defaults/policy/shard_experts.mg:238`). A new ordinary attempt
clears prior escalation state. Fileless and unreadable scopes are asked again
unless the knowledge route applies. All consultation predicates share the
explicit cortex home in `internal/shards/registration.go:545`.

`internal/consultation/manager.go` coalesces in-flight work. An already-canceled
consumer can receive a completed receipt but cannot start a new producer.
Receipts retain inline references and caveats and normalize finite confidence
to the 0–1 scale (`internal/consultation/prompt.go:72`). A consultation receipt
is advice and its self-reported confidence carries no acceptance authority.

Evidence status: source-inspected and authored, not executed. Regression cases
in `internal/session/consult_snapshot_test.go` cover answer transport, source
mutation, missing/unreadable coverage, fileless scope, failure escalation and
within-result continuity. `internal/system/consult_snapshot_boot_test.go` adds
real boot/JIT/world/CodeDOM/request assembly with a controlled source reader and
serving provider. Live specialist evidence consumption, model quality and cost
remain unevaluated. See GAP-SESSION-CONSULT-EVIDENCE in `03-GAP-ANALYSIS.md`.

### 1.1 Key characteristics

| Property | Value |
|----------|-------|
| Primary entry (interactive turn) | `Executor.Process` / `ProcessWithIntent` |
| Primary entry (system tasks) | `TaskExecutor` → `JITExecutor` |
| Parallel workers | `Spawner` → `SubAgent` (own history, shared kernel/store) |
| Safety default | `EnableSafetyGate: true`, fail-closed if kernel nil |
| Tool iteration caps | `MaxToolCalls=50`, base `MaxToolIterations=8`, adaptive `2x8` extension cap, repeat threshold `2`, `ToolTimeout=5m`, `FinalAnswerReserve=5m` |
| Token budget default | `DefaultTokenBudget = 65536` |
| History cap (executor) | 50 turns |
| Compression (subagent) | threshold 10 → LLM summary + recent half |
| Logging category | `logging.CategorySession` (`"session"`) |

### 1.2 High-level control flow

```
                    ┌─────────────────────────────────────────┐
                    │  Process / ProcessWithIntent            │
                    └─────────────────┬───────────────────────┘
                                      │
           ┌──────────────────────────┼──────────────────────────┐
           │ OBSERVE                  │ ORIENT                   │ JIT
           │ Transducer or preset     │ CompilationContext       │ prompt+config
           │ assert user_intent       │ kernel world facts       │
           └──────────────────────────┼──────────────────────────┘
                                      │
                           ┌──────────▼──────────┐
                           │   runToolLoop       │
                           │ LLM ↔ tools (≤8)    │
                           └──────────┬──────────┘
                                      │
              ┌───────────────────────┼───────────────────────┐
              │ checkSafety           │ modular / Ouroboros   │ executive gate
              │ pending_action        │ tools.Global()        │ preflight+validate
              │ query permitted       │ ToolRegistry          │
              └───────────────────────┼───────────────────────┘
                                      │
                           ┌──────────▼──────────┐
                           │ Piggyback control   │
                           │ history + persist   │
                           │ taxonomy learning   │
                           └─────────────────────┘
```

Fact-flow alignment with the product north star:

```
user_intent → kernel (policy/orient facts) → next creative step (LLM)
  → tool calls gated by permitted(...) → VirtualStore/tools → articulation
```

Session is **not** a second kernel. It is the **runtime that asks the kernel** and **executes only what policy allows**.

---

## 2. Implementation status

| Component | Status | Notes |
|-----------|--------|-------|
| `Executor` clean loop | **Implemented** | `executor.go` Process/ProcessWithIntent |
| Native multi-turn tool loop | **Implemented** | `ToolResultsProvider` path in `runToolLoop` |
| Piggyback tool path | **Partial** | Single-round tools; no multi-iter Piggyback feedback |
| Constitutional `checkSafety` | **Implemented** | Fail-closed; safe_action payload fallback |
| `InteractiveExecutiveGate` | **Implemented** | Optional type-assert on VirtualStore |
| No-tool-call retry (Mangle + atom) | **Implemented** | `intent_requires_tool_call` + JIT nudge |
| Ouroboros dual registry | **Implemented** | Catalog + execute; generation handoff is assert-only |
| Session turn persistence | **Partial** | Async `SessionPersister`; atomsJSON empty |
| Piggyback memory ops | **Partial** | Asserted/logged; Cold Storage not fully wired |
| `Spawner` lifecycle | **Implemented** | Pending-spawn reservation, Cleanup, metrics |
| Specialist load from `.nerd/agents/` | **Implemented** | Path-traversal + 1MB guards |
| `SubAgent` isolation | **Implemented** | Own history; shared kernel carefully scoped |
| Memory compression | **Implemented** | `SemanticCompressor` + threshold trim fallback |
| `TaskExecutor` / `JITExecutor` | **Implemented** | Inline clone vs subagent; async wait/stop |
| Intent verb normalization | **Implemented** | CLI shard-type aliases → `/verb` |
| Preset intent for delegated tasks | **Implemented** | Skips perception; task-scoped intent IDs |
| `CloneForTask` isolation | **Implemented** | Prevents history contamination |
| Package-local Mangle | **N/A** | Queries global policy corpus only |
| Full Piggyback multi-turn | **Gap** | Documented as future work in code comments |

**Overall:** production living package — **not** pre-implementation.

---

## 3. Source inventory

### 3.1 Layout

```
internal/session/
  executor.go              # Executor, Process*, JIT helpers, Piggyback, history, persist
  executor_tools.go        # runToolLoop, safety, tool route, no-tool retry
  spawner.go               # Spawner, specialist load, intent→name maps
  subagent.go              # SubAgent lifecycle, metrics, compression
  task_executor.go         # TaskExecutor, JITExecutor, verb normalize
  semantic_compressor.go   # LLM history summarizer
  README.md                # Package-level overview (slightly stale slogans)
  *_test.go                # 14 test files + mocks_test.go
```

### 3.2 Non-test sources (approximate line counts)

| Path | Lines | Role |
|------|------:|------|
| `internal/session/executor.go` | ~1057 | Core loop, interfaces, Piggyback, persistence |
| `internal/session/executor_tools.go` | ~587 | Tool loop + constitutional gate |
| `internal/session/spawner.go` | ~517 | Subagent factory + registry |
| `internal/session/subagent.go` | ~471 | Isolated runner + memory |
| `internal/session/task_executor.go` | ~419 | Unified task API for Cortex/campaigns |
| `internal/session/semantic_compressor.go` | ~104 | Compressor implementation |
| **Total non-test** | **~3149** | |

### 3.3 Test inventory

| Path | Focus |
|------|--------|
| `executor_test.go` | checkSafety unit paths, extractTarget |
| `executor_process_test.go` | Process end-to-end with mocks; fail-closed; caps |
| `executor_boundary_test.go` | Payload size, empty name, nil args |
| `executor_mangle_test.go` | parseMangleArg(s) |
| `check_safety_real_kernel_test.go` | Real kernel glob/write |
| `check_safety_write_large_test.go` | Large write_file payload path |
| `spawner_test.go` | Spawn success, max limit, lifecycle |
| `spawner_improvements_test.go` | Concurrency, config fallback |
| `spawner_gaps_test.go` | TOCTOU, StopAll races, GetByName |
| `spawner_config_test.go` | Specialist YAML load |
| `subagent_test.go` | Run, compress, cancel, double-stop |
| `task_executor_test.go` | Inline/subagent/async, isolation, aliases |
| `semantic_compressor_test.go` | Empty, extremes, timeout, unprintables |
| `mocks_test.go` | Shared mocks for kernel/LLM/VS/JIT |

Cross-package e2e under `tests/e2e/` (session_* , orchestrator_*, piggyback_*, campaign_session_*, etc.) exercise real wiring.

---

## 4. Executor deep dive (flagship)

### 4.1 Type and dependencies

```go
// internal/session/executor.go
type Executor struct {
    mu sync.RWMutex

    kernel       types.Kernel
    virtualStore types.VirtualStore
    llmClient    types.LLMClient

    jitCompiler   JITCompiler
    configFactory ConfigFactory
    transducer    perception.Transducer

    ouroborosRegistry *core.ToolRegistry

    conversationHistory []perception.ConversationTurn
    sessionContext      *types.SessionContext

    sessionPersister SessionPersister
    sessionID        string

    config ExecutorConfig
    EffectiveAgentRuntimeConfig *config.EffectiveAgentRuntimeConfig
}
```

Local interfaces (to avoid tight import cycles / over-coupling):

| Interface | Methods | Purpose |
|-----------|---------|---------|
| `JITCompiler` | `Compile(ctx, *prompt.CompilationContext)` | Prompt atom selection |
| `ConfigFactory` | `Generate(ctx, *CompilationResult, intents...)` | Allowed tools / policies |
| `SessionPersister` | `StoreSessionTurn`, `StoreCompressedState` | Cross-session continuity |
| `InteractiveExecutiveGate` | `PreflightDestructiveToolCall`, `ValidateInteractiveToolResult` | Dreamer + validators on interactive path |

`InteractiveExecutiveGate` is implemented by `*core.VirtualStore` (`virtual_store_interactive_gate.go`). When the store does not implement it, gates are **skipped gracefully**.

### 4.2 Configuration

`DefaultExecutorConfig()`:

| Field | Default | Rationale |
|-------|---------|-----------|
| `MaxToolCalls` | 50 | Hard budget per Process |
| `MaxToolIterations` | 8 | Base LLM↔tools rounds |
| `AdaptiveToolBudget` | true | Permit deterministic progress extensions |
| `ToolIterationExtensionSize` | 8 | Rounds per extension |
| `MaxToolIterationExtensions` | 2 | Per-turn extension cap |
| `ToolLoopRepeatThreshold` | 2 | Identical tail cycles deny extension |
| `ToolTimeout` | 5 minutes | Per tool call |
| `FinalAnswerReserve` | 5 minutes | Preserve a conclusion window before a turn deadline; short turns reserve half of their remainder |
| `EnableSafetyGate` | true | Constitutional default |
| `TokenBudget` | 65536 (`DefaultTokenBudget`) | Avoid silent atom drop at 8192 |

Historical bug (documented in comments): hardcoded 8192 token budget caused spawned agents to lose mandatory prompt atoms on modern long-context models.

### 4.3 Construction and mutators

| API | Behavior |
|-----|----------|
| `NewExecutor(...)` | Wires deps; empty history; default config |
| `SetSessionContext` | Dream mode / blackboard (legacy stateful) |
| `CloneForTask` | Shares deps; **isolates** history, session, persister, agent config |
| `SetConfig` / `SetAgentConfig` | Caps / inject precompiled config (SubAgent path) |
| `SetHistory` / `GetHistory` / `ClearHistory` | Conversation isolation |
| `SetOuroborosRegistry` | Dual-registry Piggyback++ |
| `SetSessionPersister` / `SetSessionID` | Turn storage |

**Why CloneForTask exists:** inline task execution used to run on the shared session executor, which (a) raced on `SetSessionContext` and (b) contaminated interactive history with delegated task turns.

`SetConfig` remains legal after construction. Runtime readers take a mutex-backed
`configSnapshot`, so replacing the multi-field struct cannot race with tool,
budget, compilation, or verification paths.

### 4.4 Process / ProcessWithIntent

`Process(ctx, input)` → `ProcessWithIntent(ctx, input, nil)`.

#### Phase A — Guards

- Empty input → error  
- nil context → `context.Background()`  
- Already-cancelled context → error  

#### Phase B — OBSERVE

| Mode | Behavior |
|------|----------|
| `preset == nil` | `transducer.ParseIntentWithContext(ctx, input, history)` |
| `preset != nil` | Skip perception LLM; use routing-layer intent |

**Why preset matters:** delegated tasks arrive with verb already decided. Re-classifying the machine-generated task string burned an LLM call **and** could pick the wrong persona.

#### Phase C — Intent facts on shared kernel

```
user_intent(IntentID, Category, Verb, Target, Constraint)
```

| Run kind | Intent ID | Cleanup |
|----------|-----------|---------|
| Interactive | `/current_intent` | Left for policy/session |
| Task (`preset != nil`) | `/task_intent_<counter>` | `defer RetractFact` |

SubAgents share the session kernel; concurrent writes to `/current_intent` would clobber the interactive turn mid-flight. Task-scoped IDs are the isolation strategy.

#### Phase D — ORIENT (`buildCompilationContext`)

Builds `prompt.CompilationContext`:

- `IntentVerb`, `IntentTarget`  
- `OperationalMode`: `/active` or `/dream` (from request-scoped `types.GetSessionContext` **or** legacy field)  
- `TokenBudget` from config  
- Optional world: `FailingTestCount` from `test_state(/failing)`, `DiagnosticCount` from `diagnostic`  

#### Phase E — JIT prompt

| Condition | Result |
|-----------|--------|
| `jitCompiler == nil` | Baseline: “You are an AI assistant…” |
| Compile error | Same baseline (warn log) |
| Success | Full atom-selected system prompt |

#### Phase F — JIT config (`compileConfig`)

| Condition | Result |
|-----------|--------|
| Injected `EffectiveAgentRuntimeConfig` | Use as-is (SubAgent) |
| `configFactory == nil` | Empty config |
| Factory error | Empty config + warn (LLM may still chat) |
| Success | Allowed tools list drives tool defs |

Empty allowed-tools is **not** fail-closed for chat: the model can still produce text without tools.

#### Phase G — Tool loop (`runToolLoop` in `executor_tools.go`)

See §5.

#### Phase H — Articulate / post-process

1. `admitResponseControls` extracts surface text + control side-effects  
2. History append user + assistant (incl. thought summary/signature if present)  
3. Cap history at 50 turns  
4. `perception.SharedTaxonomy.QueueForLearning` if available  
5. `persistTurn` async if persister set  
6. If tools errored **and** final response empty → set `result.Error`  

Returns `*ExecutionResult` with response/intent, attempted and successful tool counters, written-path evidence, duration, and error state.

#### Phase I — Terminal settlement (`settleTurn`, `turn_settlement.go`)

Every admitted turn (one that holds an `ExecutionResult`) leaves through `settleTurn` exactly once, whether `runToolLoop` returned normally or with a hard error (provider failure after tool work, continuation-policy stop, cancel, unsatisfied post-edit gate, incomplete planned steps).

- A hard error is the turn's primary failure: `result.Error = err`, returned unchanged (`errors.Is` still finds the provider's error, the context's, `ErrVerificationFailed`, `ErrStepsIncomplete`). The result keeps what the loop measured: writes, preimages, tool receipts, checks run, `ToolErrors`.
- The response of a failed turn is never parsed as a completion claim and its control packet is not applied. `Response` holds only the planned-step ledger, executive safety notices and the closing evidence sentence.
- The same closure as the ordinary path runs: acceptance report (`unverified` when the turn never reached verification), kernel verdict (`/failed`, with `turn_missing_evidence` for the checks not reached), `turn_cost`, turn record, context feedback, history (only when there is a reply to pair with the request), learning. Closure makes no model call and runs no tool. A canceled turn is closed on `context.WithoutCancel(ctx)` and queues no learning.
- The audit `TurnEnd` and prompt co-use settlement read the returned values (`turnSucceeded`), so they agree with the caller. Per-turn kernel facts are retired by a `defer` installed before the first owned assertion; exits before the model call (unfittable baseline, refused restriction) retire them too.
- A request refused before admission (empty input, pre-canceled context, failed perception, acceptance baseline) has no result and returns `nil, err`.
- The parent's observation (`observedReturn`, `observed_return.go`) carries every `ToolReceipts` entry as `observation.Return.Effects` (call, tool, write-clock seq, per-path before/after content identities, validation state and reason, handler error, policy recovery). Identities only, never content, so it is serialized and retained with the return. A receipt with a recovery (`/repair`, `/inspect`, `/revalidate`, `/reconcile`) is projected to the parent as `unsettled` and listed in `PartialState`; a measured one adds nothing (`internal/observation/effects.go`).

#### Phase J — The workspace test plan (`workspace_test_plan.go`, `workspace_test_run.go`)

A non-Go, non-documentation write owes `/test_run`. When the workspace declares an applicable test check (nerd.md, else pyproject/package.json/Cargo.toml), `verifyAndRepairTestRun` always plans it, whatever test process the model already ran: one obligation per gate and node (`turn_test_obligation`), plus `uncovered:<lang>` for a written language no declared check covers. Each obligation's measured outcome is `turn_test_obligation_run(Turn, Ob, Seq, /passed|/failed|/unavailable|/indeterminate|/no_tests|/uncovered)` on the turn's seq clock; `coder_safety.mg` derives the gate from the latest outcome after the last write. A declared check that cannot run is still owed; a pass is the obligation's own, never another's; `/no_tests` (detected pytest exit 5, `Gate.NoTestsExitCodes`; a nerd.md `ok_exit_codes` stays a pass) and `/uncovered` are met only by a passing model-selected process; an identical argv receipt after the last write satisfies an obligation without a rerun. Unmet reasons surface as `/test_run_unavailable` and `/test_run_no_tests`. A round with only unavailable/stopped obligations sends the model nowhere. The `/done` sentence names the gates `turn_owes_gate` derived (`ExecutionResult.OwedGates`), so a document or a script turn is never told it was built.

### 4.5 ExecutionResult

```go
type ExecutionResult struct {
    Response             string
    Intent               perception.Intent
    ToolCallsExecuted    int
    SuccessfulToolCalls  int
    SuccessfulWriteTools int
    WrittenPaths         []string
    Duration             time.Duration
    Error                error
}
```

---

## 5. Tool loop architecture

### 5.1 `runToolLoop` decision tree

```
generateResponse(...)
  │
  ├─ no tool_calls?
  │    ├─ intentRequiresToolCall(verb)?  // Mangle: intent_requires_tool_call/1
  │    │    └─ retryWithNoToolNudge once (world_state no_tool_call_retry atom)
  │    └─ else return text
  │
  ├─ PiggybackToolProvider.ShouldUsePiggybackTools()?
  │    └─ executeToolBatchPiggyback (shared batch semantics; no results feedback)
  │         └─ verifyCompletedToolTurn (hard failures cannot auto-repair)
  │
  └─ native path
       derive exploration cutoff = turn deadline - FinalAnswerReserve
       controller = base MaxToolIterations + bounded extension policy
       for iter < controller.effectiveLimit:
         execute each ToolCall (budget MaxToolCalls, bounded by exploration cutoff)
         attach compact remaining-call/round guidance to the paired tool result
         if !ToolResultsProvider → return after first batch (warn)
         CompleteWithToolResults(..., exploration context)
         if no more tool_calls → return final
         at boundary: extend only for intent-appropriate material progress;
           write turns need a durable write or focused post-write verification,
           and repeated cycles/read-only stalls deny extension
         if exploration cutoff → pair pending results and force a capability-reduced final under parent context
       warn effective iteration budget reached
```

The deadline and adaptive iteration ceilings are independent. Adaptive grants
remain subordinate to the hard tool-call count and deadline. A live 12-minute
self-review previously reached the outer deadline during an ordinary tool-result
follow-up and returned no verdict. The deadline-aware path now cancels
exploration with five minutes reserved, preserves provider tool-use/tool-result
pairing, and makes one capability-reduced final completion. Read-oriented finals
receive no tools; write-oriented finals may receive only write mutations when no
write has landed. For a turn with less than ten minutes remaining when the loop
begins, the reserve is capped at half of that remainder so exploration is not
eliminated.

`verifyCompletedToolTurn` owns the post-edit build, test/coverage, and advisory
critic sequence for every terminal path: natural completion, deadline/iteration
forced final, one-shot native fallback, and Piggyback. Native providers may
receive one repair round. Piggyback remains single-round, so a compiler/test
failure returns the grounded error rather than bypassing proof or attempting an
incompatible native follow-up.

### 5.2 Why no-tool retry exists

Observed failure mode (comment cites `.nerd/logs/2026-05-28`): model returns planning-only text for a `/create` intent; orchestrator marks step complete with **zero side effects**.

Mitigation is **neuro-symbolic**, not a hardcoded Go string:

1. Policy derives `intent_requires_tool_call/1` from `action_mapping/2` + `side_effecting_action/1`  
2. Go queries kernel; if true and no tools, clone compilation context  
3. Set `PreviousAttemptNoToolCall` + `AvailableTools`  
4. JIT injects `system/tool_nudge/no_tool_call_retry` atom with `{{available_tools}}`  
5. Single reissue  

If kernel unavailable, `intentRequiresToolCall` returns **false** (do not block final answers on missing policy).

The narrower terminal contract for durable mutation is
`write_oriented_intent/1`. It controls which forced finals retain write tools
and whether successful read/command calls can satisfy hollow-success checks.
The policy relation is authoritative; a parity-tested static set is retained as
a conservative minimum for degraded or partially initialized kernels.

### 5.3 `generateResponse` dual mode

| Mode | When | Mechanism |
|------|------|-----------|
| Piggyback++ | `PiggybackToolProvider` + `ShouldUsePiggybackTools()` | Inject tool catalog into system prompt; `CompleteWithSystem`; parse control packet tool_requests |
| Native tools | Default with AllowedTools | `CompleteWithTools` + ToolDefinition schemas from modular registry |
| Text only | No tools | `CompleteWithSystem` |

Piggyback exists so tool use coexists with Gemini grounding tools that cannot mix with native function calling.

### 5.4 Tool offer and catalog (verified 2026-10-28, `tool_offer.go`)

Policy grants a name; the request offers it only when a backend owns it and the channel can carry its argument contract.

- Native offer (`buildToolDefinitions`): every granted modular tool (`tools.Global()`) with its schema.
- Text-channel offer: the native definitions plus `generatedToolDefinitions` (granted Ouroboros tools no modular tool shadows; dispatch prefers modular, so the offer does too). A generated tool has no typed argument schema, so it is offered only here, as an object with no properties. The single-shot path (`buildToolCatalogForPiggyback`) and the working loop (`completeWithWorkingContext` with a `piggybackChannel`) both add it; the commit regime withholds it.
- `renderPiggybackCatalog` renders from the offered definitions, so both channels describe the same contract: each property with type (`array of <item>`), required/optional, description, enum and default; an untyped generated tool is stated as "one JSON object, passed unchanged ... no typed schema". `piggybackCatalog` narrows the offer to the allowlist.
- The compile sees the same split: `resolveAvailableTools` asks the serving channel (`servingConsumer`) and sets `CompilationContext.AvailableTools` to the callable names and `UnavailableTools` to `name: reason` (no backend on this runtime; generated tool on a native channel). `{{available_tools}}` lists the second group as "Granted but not callable this turn".

### 5.5 `executeToolCall` pipeline

Strict order:

1. **Allow-list**: modular name in config **or** Ouroboros tool exists  
2. **Constitutional gate** (`checkSafety`) if enabled  
3. **Preflight** `InteractiveExecutiveGate.PreflightDestructiveToolCall`  
4. **Timeout** context (`ToolTimeout`)  
5. **Execute** modular registry first, else Ouroboros JSON-args binary  
6. **Post-validate** `ValidateInteractiveToolResult` (modular success path)  

Modular path returns `result.Result` string. A generated (Ouroboros) call returns `generatedObservation(receipt)` (`generated_observation.go`): the decoded result, then the process stderr under a `[generated tool stderr]` label, credential-redacted and marked when the capture bound cut it; `receipt.Output` itself is unchanged for validators and learning (legacy-argv already appends stderr). Tool results fed back to native loop are truncated at **16 KiB** (`truncateToolResult`).

### 5.6 Allow-list semantics

`isToolAllowed` fails closed when the effective config is nil or `AllowedTools` is empty. A failed ConfigFactory can still leave the model able to produce prose, but it grants no ambient tool capability.

---

## 6. Constitutional safety (`checkSafety`)

### 6.1 Algorithm

Located in `executor_tools.go`. Invoked only when `EnableSafetyGate` is true.

| Step | Behavior |
|------|----------|
| Empty tool name | **Deny** (would become `/` atom) |
| Kernel nil + gate on | **Deny fail-closed** (“god mode” prevention) |
| Kernel nil + gate off | Allow |
| Normalize action | Prefix `/` if missing → `MangleAtom` |
| Args nil | `{}` JSON (not `null`) for permitted match |
| Extract target | shared `projectdoc.PathArgs` first (`path`, `file_path`, `filepath`, `file`, `filename`, `target`, `dest`, `destination`), then URL/search keys |
| Payload | JSON marshal; **>100KB → deny** (no silent truncate) |
| Assert | `pending_action(ActionID, ActionType, Target, Payload, Timestamp)` |
| Query | grounded `permitted(Action, Target, Payload)` fast path; bare-predicate compatibility fallback; exact match remains mandatory |
| Cleanup | `defer RetractFact(pending)` |
| No match / query error | Deny |

### 6.2 Project write protection

Machine-readable `nerd.md` forbids are enforced independently at the session executor, VirtualStore action router, and global registry write guard. All three use `projectdoc.IsWriteMutationTool`, `TargetPath`, and `ForbiddenByKernel`; all three fail closed when the kernel cannot evaluate protection. This is intentionally stricter than prompt prose: a degraded policy authority cannot prove a write is allowed.

`pending_edit(FilePath, Content)` is asserted only during a recognized write mutation and always retracted with `defer`. Content larger than 16 KiB is represented as `sha256:<digest> bytes:<size>` because current policy rules bind only FilePath and ignore Content.

### 6.3 Mangle predicates touched by session (not Decl’d here)

Session **asserts/queries** global policy surface:

| Predicate | Direction | Purpose |
|-----------|-----------|---------|
| `user_intent` | assert | Orient routing |
| `pending_action` | assert+retract | Safety gate input |
| `permitted` | query | Constitutional allow |
| `safe_action` | query | Payload-match fallback |
| `intent_requires_tool_call` | query | No-tool retry |
| `test_state` / `diagnostic` | query | Compilation context |
| `self_correction` | assert | Piggyback autopoiesis signal |
| `memory_operation` | assert | Future cold storage |
| Filtered Piggyback updates | assert | `missing_tool_for`, `observation`, task/diagnostic/review/modified… |

Allowed Piggyback mangle predicates are hard-coded in `processMangleUpdatesFromEnvelope` via `core.MangleUpdatePolicy` (max 100). Blocked updates get constitutional override on the envelope.

---

## 7. Spawner and SubAgent

### 7.1 Spawner

`Spawner` holds shared deps and a map of active `*SubAgent`.

**Spawn capacity protocol:**

1. Lock; if `countActive()+pendingSpawns >= max` → error  
2. Increment `pendingSpawns` (reservation)  
3. Unlock; generate JIT config (may be slow)  
4. Create `SubAgent`  
5. Lock; decrement pending; re-check active; register  

Default: `MaxActiveSubagents=10`, token budget `DefaultTokenBudget`.

**Entry points:**

| Method | Use |
|--------|-----|
| `Spawn(ctx, SpawnRequest)` | Full control; does **not** auto-start Run |
| `SpawnForIntent(intent, task)` | Maps verb → name/type then Spawn |
| `SpawnSpecialist(name, task)` | Load `.nerd/agents/{name}/config.yaml`; auto `go agent.Run` |

Specialist load guards:

- Reject names with `..` or path separators  
- Max YAML size 1MB  
- Prefer `virtualStore.ReadRaw`; fallback `os.ReadFile`  
- Missing file → ConfigFactory with empty prompt shell  

**Intent → name map** (`determineAgentName`):

| Verbs | Name |
|-------|------|
| `/fix`, `/implement`, `/refactor`, `/create` | coder |
| `/test`, `/cover`, `/verify` | tester |
| `/review`, `/audit`, `/check` | reviewer |
| `/research`, `/learn`, `/document` | researcher |
| else | executor |

Category `/system` → `SubAgentTypeSystem`; else ephemeral.

Lifecycle ops: `Get`, `GetByName` (first non-terminal), `Stop`, `StopAll`, `Cleanup`, `ListActive`, `GetMetrics`.

### 7.2 SubAgent state machine

```
IDLE ──Run()──► RUNNING ──success──► COMPLETED
                    │
                    └──error/cancel──► FAILED
```

States are `int32` atomic (`SubAgentState`).

`Run` is async:

- Optional `CtxKeyModelCapability` hint from agent name (coder/reviewer high reasoning; tester high speed; researcher balanced)  
- Timeout from config (default 30m in `DefaultSubAgentConfig`; spawner may override via `appconfig.GetLLMTimeouts().ShardExecutionTimeout`)  
- `execute` → `ProcessWithIntent` with preset intent when `IntentVerb` set  
- Sync history back; `CompressMemory(ctx, 10)`  

`Wait` / `WaitWithContext` poll every 100ms. `Stop` cancels context.

### 7.3 Memory compression

When history length > threshold:

1. Keep last `max(threshold/2, 1)` turns  
2. Compress older via `Compressor` (default `SemanticCompressor`)  
3. Reconstruct: `[MEMORY SUMMARY] …` + recent  
4. On compress failure: hard trim to threshold  
5. Cap summary at 4096 chars  

Compressor releases lock during LLM call to avoid blocking Stop/metrics.

---

## 8. TaskExecutor / JITExecutor

### 8.1 Interface

```go
type TaskExecutor interface {
    Execute(ctx, TaskRequest) (string, error)
    ExecuteWithContext(ctx, TaskRequest, *SessionContext, SpawnPriority) (string, error)
    ExecuteAsync(ctx, TaskRequest) (taskID string, err error)
    GetResult(taskID) (result string, done bool, err error)
    WaitForResult(ctx, taskID) (string, error)
}
```

Migration narrative in source: consumers move from `ShardManager.Spawn` → `TaskExecutor`; `JITExecutor` is the current implementation.

`SpawnConsultation` on `JITExecutor` implements `shards.ConsultationSpawner` via `/consult/<name>` intents.

### 8.2 Intent normalization

`normalizeTaskIntentVerb` accepts:

- Already-canonical `/fix`  
- Bare shard types: coder→`/fix`, tester→`/test`, reviewer→`/review`, researcher→`/research`, generalist→`/implement`, nemesis→`/review`, image generators→`/create`, tool_generator→`/generate_tool`  
- Other bare identifiers → `/lowercase`  
- Invalid whitespace → error  

### 8.3 Execute routing

```
ExecuteWithContext
  normalize verb
  inject CtxKeyPriority if missing
  if DreamMode → always subagent
  if needsSubagent(verb) → subagent   // /research,/implement,/refactor,/campaign
  else CloneForTask + ProcessWithIntent(preset)
```

Async path:

1. `Spawn` (without auto-run)  
2. Register `TaskResult{Completed:false}` **before** `go agent.Run` (TOCTOU fix)  
3. Return task ID  

`WaitForResult` on cancel: **Stop** subagent to prevent zombie LLM spend.

### 8.4 Agent name map (JITExecutor)

Extends spawner map with nemesis (`/attack`), legislator (`/legislate`), planner (`/plan`), consult strip.

---

## 9. Semantic compressor

`SemanticCompressor` formats turns as XML-ish `<turn role="…">` blocks (skip empty, strip unprintables), truncates ~64k chars, asks LLM to summarize decisions/facts/task state. System role: “context compressor”.

Used by SubAgent default; injectable via `SetCompressor`.

---

## 10. Integration map (who calls session)

| Consumer | How |
|----------|-----|
| `internal/system.factory` `initFinalExecutors` | Builds Executor, Spawner, JITExecutor; wires VS task delegator; optional DB persister |
| `Cortex` fields | `TaskExecutor`, `SessionExecutor`, `SessionSpawner` |
| `Cortex.SpawnTask` / related | Routes through TaskExecutor |
| `cmd/nerd/chat` | Boot helpers, delegation_routing → TaskRequest, model_types hold session refs |
| `cmd/nerd/cmd_campaign.go` | Local Executor/Spawner/JITExecutor for campaign orchestrator |
| `internal/campaign` | Orchestrator types/handlers depend on TaskExecutor |
| `internal/verification` | Imports session (verifier wiring) |
| `tests/e2e/*` | Heavy integration suite |

Adapters in `internal/system` (`sessionKernelAdapter`, `sessionVirtualStoreAdapter`, `sessionLLMAdapter`, `taskDelegatorAdapter`) bridge Cortex concrete types to session interfaces without import cycles.

Worker LLM note: task path may use `shardLLMClient` (local Ollama worker) instead of main TUI client when configured (`initFinalExecutors` comments).

---

## 11. Concurrency model

| Component | Locking |
|-----------|---------|
| Executor | `sync.RWMutex` for history, config, registries, session fields |
| Spawner | `sync.RWMutex` + pending spawn counter |
| SubAgent | `sync.RWMutex` + atomic state |
| JITExecutor results | `sync.RWMutex` |
| Task intent IDs | `atomic.AddUint64` |
| Catalog builders | `sync.Pool` |
| Persist turn | fire-and-forget goroutine |

Shared kernel between concurrent SubAgents is **intentional** with task-scoped intent IDs; tool safety still asserts/retracts `pending_action` per call (serialization depends on kernel implementation).

---

## 12. Gaps pointer

See [03-GAP-ANALYSIS.md](03-GAP-ANALYSIS.md) and [TODO.md](TODO.md). Highest-impact residual gaps:

1. Piggyback multi-turn tool feedback incomplete  
2. Memory operations / atomsJSON persistence partial  
3. Empty AllowedTools = unrestricted (with safety gate still on)  
4. Package README still claims “No spawn” while Spawner is first-class  
5. `SpawnSpecialist` vs `Spawn` auto-start inconsistency  
6. Wait-by-polling rather than completion channels  

---

## 13. Related corpora

| Corpus | Relationship |
|--------|--------------|
| `Docs/architecture/core/` | Kernel, VirtualStore, InteractiveExecutiveGate, ToolRegistry |
| `Docs/architecture/prompt/` | JIT compiler, atoms, config factory |
| `Docs/architecture/perception/` | Transducer, Intent, taxonomy learning |
| `Docs/architecture/articulation/` | Piggyback envelope processing |
| `Docs/architecture/tools/` | Modular tool registry |
| `Docs/architecture/campaign/` | Orchestrator uses TaskExecutor |
| `Docs/architecture/cli/` | Chat boot + delegation consumers |
| `Docs/architecture/shards/` | ConsultationManager, residual shard manager |
| `internal/session/README.md` | Package-local overview (verify against this corpus) |

---

## 14. Verify commands

```powershell
go test ./internal/session/...
go test ./tests/e2e/ -run "Session|Executor|Piggyback|Orchestrator" -count=1
```

---

## 15. Change discipline

When editing session:

1. Prefer extending ProcessWithIntent / TaskExecutor seams over new parallel loops  
2. Keep safety fail-closed; do not “fix open for tests” without explicit gate disable  
3. New LLM-facing behavior → prompt atoms (JIT), not hardcoded system strings in Go  
4. Audit wiring (Cortex, VirtualStore SetTaskExecutor, campaign) before declaring unused  
5. Run unit tests; for safety changes prefer real-kernel tests  

---

## 16. Quick reference: Process phase checklist

| # | Phase | Code | Fail behavior |
|---|-------|------|---------------|
| 1 | Guard input/ctx | `ProcessWithIntent` | Error return |
| 2 | Observe / preset | `observe` or preset | Error if transducer fails |
| 3 | Assert intent | kernel.Assert | Warn continue |
| 4 | Compilation context | `buildCompilationContext` | Always builds |
| 5 | JIT prompt | `jitCompiler.Compile` | Baseline prompt |
| 6 | JIT config | `compileConfig` | Empty config |
| 7 | LLM + tools | `runToolLoop` | Fatal LLM error; tool errs collected |
| 8 | No-tool nudge | optional | Best-effort single retry |
| 9 | Safety per tool | `checkSafety` | Block tool |
| 10 | Executive gate | type assert | Skip if absent |
| 11 | Piggyback post | `admitResponseControls` | Raw text fallback |
| 12 | History / learn / persist | append / Queue / go Store | Best-effort |

This is the authoritative living spec for `internal/session` as of **2026-07-13**.

## Internal deliberation and request continuations (2026-10-30)

Implementation status: source authored; builds, runtime checks and regression
execution remain pending. This section records the new paths without extending
older verification receipts to them.

`internal/deliberation.Service.Run` is the reusable conductor for uncertain
requests and development design questions. It receives the original request,
intent, autonomy mode and session identity. The frame includes the current conversational brief. Its participant runner dispatches
registered `deliberation_proposer` and `requirements_interrogator` shards. The
first frame requests divergent candidates; subsequent frames carry the preceding
challenge, measured probes and the person's answer for convergent refinement.
Only the last completed round is replayed, under a configured context byte bound.

The conductor asserts typed round facts and reads `deliberation_decision` and
`deliberation_disposition`. It never sorts candidate scores or chooses a winner.
A merge lattice retains the smallest recommendation rank among eligible
candidates, independently for each thread, round and verdict kind. A ready
candidate passes the challenger's requirements success test and has no critical
item. Important items remain visible without blocking readiness. This is a
judgment about the proposed reading; implementation verification still belongs
to the delegated execution path.

Critical items have a closed kind vocabulary: data, design and values. An
empirical candidate has only data blockers and supplies concrete read-only tool
calls. The conductor executes these through the existing guarded tool registry,
persists outputs and errors, and feeds them into the next frame. A design blocker
requests refinement. Two viable values alternatives, with a valid recommendation,
produce a values fork. Outside yolo it asks one options question, recommending the
first displayed option. In yolo it proceeds with the recommendation and discloses
the preference assumption. A free-text answer may trigger refinement, but a
thread that already asked cannot ask a second question.

The `routing` section of `.nerd/config.json` supplies the bounds through
`internal/config/routing.go` and `config_param` facts:

| Key | Default | Meaning |
|---|---:|---|
| `deliberation_round_cap` | 4 | completed rounds allowed; checked before another round |
| `deliberation_no_progress` | 2 | consecutive repeated progress fingerprints before stopping |
| `deliberation_tool_calls` | 6 | per-role combined model/tool calls, and bounded probe/consultation calls |
| `deliberation_candidate_cap` | 4 | proposal and consultation list admission bound |
| `deliberation_context_bytes` | 65536 | role input and individual evidence output bound |

Progress fingerprints include stable critical-item identities and observed probe
outputs and errors. Rewording a brief alone does not reset the counter. Mangle
compares measured round and unchanged counts against the configured limits. A
stop returns its reason without claiming completion or asking for missing data.
Malformed participant output, unavailable JIT/model infrastructure and absent
proof support fail visibly; they do not generate fallback questions.

Every completed round, selected candidate, assessment, probe receipt, assumption
and bounded proof envelope is written atomically under
`.nerd/sessions/<session>/deliberation/<thread>.json`, independently of debug
logging. Pending values questions retain their options and original intent.
Session loading restores that question. Runtime deliberation facts are ephemeral
and are retracted by exact identity on exit. An exact option reasserts the saved
round only after the current local evidence snapshot matches the snapshot at
question publication (`internal/deliberation/outcome.go:68` and
`internal/deliberation/service.go:86`). A changed, missing, or unavailable
snapshot leaves the design unresolved and saves the preference for reference.
The snapshot uses project membership and includes dirty and untracked files.
This check covers the published question pause. Evidence outside that local
snapshot retains its own producer's freshness contract.

`cmd/nerd/chat/model_handlers.go` resumes clarification using a saved intent and
adds the answer to its constraints. It does not substitute the answer for the
original target or classify the answer as a new request. `perception.Restriction`
has JSON serialization so confirmation and read-only obligations survive the
durable continuation. Choosing a values option does not authorize held work:
propose and explicit modes still pass through their existing work-admission gate.
A resolved yolo turn satisfies the brief-readiness gate for that turn. Held work
carries the resolution receipt so its later go-ahead reuses the chosen reading.

The chat wires `sessionlog.LiveEvent` plan, step, assistant, tool and final events
into its delegated-progress feed. The final surface includes the chosen brief,
assumptions, success test and recorded proof identifier. `/deliberate` and
`/innovate` run the same conductor and return a design brief. Their design-only
thread never launches a development worker. `/clarify` enters this same internal
resolution path. A planner can call `Service.Run` and adopt its admitted candidate
through its existing execution and permission paths; automatic campaign-step
adoption is not wired by this change.

Authored acceptance coverage is in `cmd/nerd/chat/deliberation_test.go` and
`internal/system/deliberation_boot_test.go`. These cover sharded policy evaluation,
registered JIT roles, a real read probe, values handling, configured stops,
persistence, continuation restrictions and command dispatch. None has been run
in this authoring pass. Both disposable Mangle experiments are also unrun, so
lattice/proof behavior and strict-bounds compatibility remain validation gates.
The atom importance, prompt corpus and predicate corpus generators in `nerd.md`
must run before generated artifacts can be considered fresh.


## Mission-owned campaign turns

Mission mode enters the existing session executor through campaign `spawnTask`,
carrying the admitted design on every dispatch. Its campaign write guard
measures scope and oracle protection and requires live Mangle
`mission_write_allowed` in addition to constitutional permission and write
leases. Session verification still owns the turn's actual verdict; a model's
mission claim confers no permission or acceptance. Replanned tasks inherit the
campaign receipt. The production fixture is authored and unrun; see
`Docs/architecture/campaign/MISSION-IMPROVEMENT.md`.

## Configured live TypeSafe test admission

The test-only report-reader helper in `internal/session/finish_round_test.go:34`
requires `CODENERD_LIVE_TYPESAFE=1` before loading configuration. The paired chat
helper in `cmd/nerd/chat/request_delivery_test.go:286` follows the same contract.
A configured key is insufficient. Without admission, these live tests report a
skip; their existing assertions remain intact. Production Jev and other
explicitly selected `jevlive` probes retain their existing behavior.

`internal/session/typesafe_live_admission_test.go:89` and
`cmd/nerd/chat/typesafe_live_admission_test.go:89` run the real helpers in child
processes using synthetic configuration and an in-memory HTTP transport. They
cover default/malformed admission, missing configuration/key, exact admission,
ordinary inference without the switch, default gate filtering and both existing
explicit environment-forwarding paths. No control dispatches to the network.
`internal/build/live_test_admission_test.go:13` checks the retained environment
contract for Go and non-Go workspace commands. This is a test-admission boundary,
not an egress sandbox or cross-process usage meter.

## Repair rounds: failing tests first, new tests named, verdicts at INFO

After a red test, a repair recheck reruns only the tests the turn has to clear
(`failingFirstRuns`, `internal/session/failing_first.go:61`); the full gate, own
packages plus importers, runs once those pass. Failures that predate the turn or
did not reproduce are not in that set. When a failing test is one the turn
itself wrote (`newFailingTests`, `internal/session/new_tests.go:63`) the repair
prompt says so, and a turn whose only failures are its own new tests gives up
with "the tests this turn wrote fail" and not "edits broke the tests"
(`testsBrokenPhrase`, `internal/session/new_tests.go:114`). A verification
verdict on the workspace, a repair round and a gate's FAILED line log at INFO.

`WriteJournal` (`internal/session/write_journal.go:53`) records a turn's writes
with their first pre-image on every exit path, so a caller can restore exactly
what a chain of turns wrote and leave a file another writer changed since.

## What a working request is made of (GAP-SESSION-REPAIR-COST-01)

Every working request logs its input by part at INFO and hands the same
measurement to the broker, whose receipt records it beside the provider's token
count (`Composition`, `internal/broker/composition.go:14`; assembled in
`internal/session/request_composition.go`; shown by `nerd meter`). The parts are
bytes, not tokens, and are labelled so: system prompt, tool catalog, prior
turns, the task anchor, assistant turns, replayed reasoning, tool results,
focus views, harness notes, and the repair payload.

A repair round's prompt (failing output, test source, budgeted diff) is a
working-ledger row of its own kind. The next round's payload supersedes it and
the superseded one is retired at once behind its recall handle
(`working_retire`, `internal/context/working_set.mg:453`), so a request
carries the newest payload whole and a pointer for each earlier one, and the
earlier ones stay recoverable through `recall_context`.
TestRepairLoop_ASupersededPayloadIsRetiredAndRecallable and
TestRepairLoop_RequestsDoNotGrowByEverySupersededPayload
(`internal/session/repair_payload_test.go:49`, `:144`) hold both.

Not built: these are measured with a scripted model. The live cost that
prompted them (1.63M input tokens over 17 calls in one repair turn; 2.55M over
32 calls in another) has not been re-measured on this build, and the step
prompt itself is about 147-150k characters before any payload.

## A plan halts at a step that errored and wrote nothing

A planned step whose pass ended in an execution error and that has written
nothing after its retry stops the plan: the kernel derives `/halt_plan`
(`internal/core/defaults/policy/turn_steps.mg:97`), the executor asks
(`stepPlanHalt`, `internal/session/work_steps.go:508`), and the steps after it
stay owed as `step_plan_remaining`, so the verdict is incomplete without their
work. A step that errors and then makes its edit on the retry goes on.
TestRunPlannedSteps_AnErroredStepThatWroteNothingHaltsThePlan and
TestRunPlannedSteps_AnErroredStepThatThenEditsGoesOn
(`internal/session/work_steps_halt_test.go:38`, `:82`) hold both.

## Gates after the 2026-11-12 sprint

An import change keeps the importer test selection when every added or removed
package-level import is already reachable through another import of the
package. The proof requires a complete `go list -deps` stream and a listed
source file for each edit. Malformed records, missing dependency records, and
package or dependency errors fall back to running complete importer packages.
A new package-level declaration keeps selection when it calls nothing and
shadows no builtin (`internal/session/rts_imports.go`); a swapped or dot
import, or a new blank import, still runs every importer. The pinning gate
remembers each finished verdict for the tree it measured
(`internal/session/pin_gate.go`). A failure the rerun cleared as flaky is not
the turn's in the importer schedule or the uplift recheck
(`internal/session/test_baseline.go:170`). A working request's composition
names a tool call whose arguments it could not measure instead of counting it
as nothing. A recall handle written as an observation's short number under the
eviction prefix goes to the working set.

Not built: retrieved knowledge rows fill most of a step prompt (about 100k of
a 147k-character step prompt in the measured case); the relevance judgment
now refuses rows read as not applying, which removed about 13% in a sample of
that step's rows, and the same paragraphs are still ingested several times
into expert knowledge bases from mirrored agent files.

## A planned step's imported technologies are read against the step

For a planned step, Jev reads each imported technology against the step's
change text (`JudgeStepTechnologies`, `internal/turnjudge/step_technology.go:78`;
switch `typesafe.step_technologies`). A reading at or below `jev_no_percent`
declines that technology's expert for the step (`expert_step_declines`,
`internal/core/defaults/policy/shard_experts.mg:67`). With Jev off, failed or
unsettled, and for a whole turn, the import rule stands. Probe, 8 cases with
package names in the state: Go-only steps read 3-29%, Mangle-writing steps
97-99%; one Go-only case read 29%, just under the threshold of 30.

## The pinning gate is bounded and can find a change not pinnable

A pinning repair episode stops at `session.pin_repair_max_attempts` (2) or at
`session.pin_gate_share_percent` (25) of what the turn had left when the gate
began (`repair_pin_exhausted`, `repair_over_share`,
`internal/core/defaults/policy/repair_episode.mg:90`, `:96`), and reports the
unpinned changes as owed. `turn_pin_not_pinnable`
(`internal/core/defaults/policy/turn_rounds.mg:138`) requires both Jev's reading
that taking the change out alters nothing a test can observe
(`typesafe.pin_equivalence`) and a pass of the package's whole suite with it
taken out (`classifyUnpinnable`, `internal/session/pin_classify.go:54`); such a
change is dropped from what the gate asks for and named in `PinNotPinnable`.

Not built: one build serving many mutants (measured 7.6 s a mutant against
2.0 s cached for `internal/session`). A race-only branch is read by Jev as
observable (82-85%) and stays owed, bounded by the attempt and share limits.

### Captured provider bodies and replay

HTTP capture observes reads from the body passed to the underlying transport
and from the response body returned to the caller. It preserves streaming,
body read errors, close behavior, and the client's request replay callback.
A body with a read error, a short close, or an unfinished read is labeled
incomplete. The exchange retains the observed byte count and any readable
prefix for inspection. Replay requires a complete body.

New replayable HTTP bodies carry a digest of the observed bytes. Ordered JSON
uses split lines only when re-encoding preserves the exact bytes. Bodies with
different whitespace or escape spelling use text lines to preserve that
spelling. JSON null is recorded as an explicit body value. Replay validates
all supplied line paths and rejects bytes that disagree with the recorded
digest. Older ordered JSON bodies, text line bodies, and structured exec
captures remain readable when their metadata is valid.
