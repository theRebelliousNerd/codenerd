# perception — Implemented Spec (Deep-Dive)

## Compatible streaming setup uncertainty

`internal/perception/client_openai_compat.go:824` notifies the incomplete-usage
chain on setup HTTP transport errors before unchanged retry/cancellation
handling. Later stream success remains complete and keeps its known counts;
billing uncertainty is retained independently in broker/mission captures.
Local repair `85da34c28503eb5637994ef010db0cd35d67270d` is controlled by a real
endpoint losing a received request's response, cache/count checks and the
production-factory mission kernel. One midstream EOF control preserves partial
counts without replay; other stream transports and non-200 billing remain
outside this bounded result.

## Compatible and Responses transport uncertainty

Compatible Chat (`internal/perception/client_openai_compat.go:545`), shared
non-streaming Responses (`internal/perception/responses_transport.go:57`) and
grounded search (`internal/perception/client_openai_compat_grounding.go:239`)
notify existing incomplete captures after HTTP transport errors. Later success
keeps its known counts without resolving the failed exchange's unknown cost.
Retry, cancellation and grounded error sanitization retain their contracts.
Local repair `33bf57d2731bde876270dfe635b4efa4177be869` is controlled by actual
server/broker fixtures and the real mission kernel; other transport loops,
non-200 billing and hard billing bounds remain outside this result.

## Ambiguous Anthropic transport exchanges

`internal/perception/anthropic_transport.go:147` notifies existing incomplete
observers when a Messages HTTP exchange fails, before retry/cancellation
handling. Later recovery retains all known counts without resolving the lost
response's unknown cost. This also covers stream setup through that same
funnel; stream parsing/replay and pause/resume behavior retain their existing
contracts. Local repair `271336b1b43d9feeda0450ae1b76fdac00caf617` is verified
with a server that consumes inference bodies then closes without headers in
`internal/perception/anthropic_lost_response_test.go:52` and the production
unpooled factory/mission control in
`internal/campaign/recurse_mission_lost_response_test.go:21`. The notification
does not assert every transport error was billed or classify non-200 statuses.

## Decoded Anthropic attempt observations

Each decoded non-streaming Messages attempt supplies its own usage observation
before validation (`internal/perception/anthropic_transport.go:257`). Discarded
incomplete responses and accepted pause/resume parts are counted once; a later
error cannot hide prior reports or missing usage. Send/read/decode failures
notify existing incomplete observers. Callers retain the accepted content and
usage aggregate without observing that aggregate again. The chat/schema and
tool/history operation categories propagate to each attempt. Streaming retains
its separate terminal reporting path. Offline controls in
`internal/perception/anthropic_attempt_usage_test.go:54` and
`internal/perception/anthropic_attempt_usage_test.go:146` verify this local
contract in `ac50802fe1441b05d1530c76df6d31868596d14f`; recovered non-200
retries and server-tool per-use charges remain outside this bounded result.

## Root-qualified context-aware construction (2026-10-02)

**VERIFIED CURRENT:** `internal/perception/transducer.go#InitPerceptionLayerWithContext` at line405 and `semantic_classifier.go#NewSemanticClassifierFromConfigWithContext` at line173 preserve caller cancellation through construction/hydration/cache access. Owned-resource failure cleanup, partial cache durability/retry, alive-parent optional fallback and shared admission/publication controls pass `artifact:.corpus-build/runs/all-features-20261002/round6-coldboot-corrected.receipt.json` and focused race `round6-coldboot-race.receipt.json`. The normal-entry fresh binary exits21.6602s for20s and retains448 cache rows without reaching later prompt corpus initialization (`round6-firstboot-idle.receipt.json`, `round6-firstboot-cache-witness.json`). No model-turn/world/CodeDOM, semantic namespace or universal SQL/shutdown guarantee follows. Historical July inventory below is not globally reverified.

> Last verified against codebase: **2026-07-13**  
> Status: Living Reference Document  
> Language: Go  
> Primary sources: `internal/perception/`  
> Scale (approx): **~50** non-test Go files in root package; **~48** package tests; **0** local `.mg` (taxonomy consumes embedded core schemas)

---

## 1. Overview

`internal/perception` is the **ingress sensory system** for codeNERD. It converts natural language into:

1. **Legacy-compatible `Intent`** (`Category`, `Verb`, `Target`, `Constraint`, …) asserted as `user_intent(...)` Mangle facts.
2. **Rich `Understanding`** (semantic/action/domain/scope/signals/routing) for harness-side routing derivation.
3. **Provider-agnostic `LLMClient`** implementations used by chat, shards, campaigns, and tools.

It is **not** the executive. The Mangle kernel still decides `next_action` / `permitted(...)`. Perception supplies structured description plus optional routing facts; the harness may override LLM suggestions.

### Key characteristics

| Property | Value |
|----------|-------|
| Canonical NL path | `UnderstandingTransducer` → `LLMTransducer.Understand` |
| Fallback / dual path | Regex candidates + `TaxonomyEngine` + `SemanticClassifier` (verb corpus) |
| Fact emission | `Intent.ToFact()` → `user_intent(/current_intent, Cat, Verb, Target, Constraint)` |
| Semantic path | Embed query → dual corpus search → `semantic_match` kernel facts |
| Client factory | Config-first (`DetectProvider` / `NewClientFromConfig`) + env fallback |
| Engines | `api`, `claude-cli`, `codex-cli` |
| API providers | zai, anthropic, openai, gemini, xai, openrouter, ollama |
| Classification tier | `NewClassificationClientFromConfig` (fast models; never inherits main model by default) |
| Philosophy | `LLM describes → Harness determines` (`transducer_llm.go`, `understanding.go`) |
| Logging category | `logging.CategoryPerception` |

### High-level control flow

```
User NL
   │
   ├─ (chat / session) UnderstandingTransducer.ParseIntentWithContext
   │       │
   │       ├─ SharedSemanticClassifier.Classify ──► semantic_match facts + exemplars
   │       ├─ LLMTransducer.Understand (classification prompt + CompleteWithSystem)
   │       │       ├─ parse UnderstandingEnvelope / Understanding JSON
   │       │       └─ deriveRouting via RoutingKernel (Mangle affinities)
   │       └─ understandingToIntent ──► Intent{Verb, Category, Target, …}
   │
   ├─ (legacy / corpus path) matchVerbFromCorpus
   │       ├─ getRegexCandidates (max 2000 chars)
   │       ├─ SemanticClassifier.Classify
   │       └─ TaxonomyEngine.ClassifyInput
   │
   └─ Intent.ToFact() → kernel user_intent → next_action / VirtualStore
```

Fact-flow (always):

```
user input → perception → user_intent → kernel next_action
  → VirtualStore / shards / tools → articulation → TUI/stdout
```

---

## 2. Implementation status

| Component | Status | Notes |
|-----------|--------|-------|
| `UnderstandingTransducer` / `LLMTransducer` | **Implemented** | Primary interactive path |
| Thinking / schema methods | **Implemented** | `LLMTransducer.methodPlan`: schema-enforced attempt for a schema-capable thinking client, then free-form |
| `SemanticClassifier` + dual corpus stores | **Implemented** | Graceful degradation if embed engine fails |
| `TaxonomyEngine` + verb corpus | **Implemented** | SharedTaxonomy init; learned_taxonomy.mg |
| Multi-provider LLM clients | **Implemented** | ZAI, Anthropic, OpenAI, Gemini, xAI, OpenRouter, Ollama |
| CLI engines (Claude / Codex) | **Implemented** | Subprocess backends |
| Classification model tiering | **Implemented** | Haiku / flash-lite / gpt-4o-mini defaults |
| Worker secondary client | **Implemented** | `NewWorkerClientFromUserConfig` |
| TracingLLMClient + ConsolidationWorker | **Implemented** | Async learning from traces |
| Piggyback schema builders | **Implemented** | Canonical schema from articulation |
| Classification outcome | **Implemented** | `Intent.Outcome` (`classification_outcome.go`), `classification_outcome/5`, `policy/perception_outcome.mg` |
| Stability-bypass (reuse prior intent) | **Removed** | Documented as deliberate removal in adapter |
| `validate()` field checks on understand path | **Dead / skipped** | Comments: always discarded; deriveRouting uses suggestions + Mangle |
| Local `.mg` sources in package | **N/A** | Uses `core.GetDefaultContent` schemas + policy taxonomy files |
| Full CLI↔provider feature parity | **Partial** | Tools/streaming/schema differ by provider |
| JIT classification prompt | **Partial** | Falls back to embedded if contract invalid |

**Overall:** living production perception stack — **not** pre-implementation.

---

## 3. Source inventory

### 3.1 Package layout

```
internal/perception/
  transducer.go              # Intent, Transducer interface, verb corpus path
  transducer_llm.go          # LLMTransducer, JSON extract, routing derivation
  classification_schema.go   # understanding JSON schema + schemaCapableClient
  classification_outcome.go  # ClassificationOutcome, publish/stop helpers
  classification_admission.go # shape-aware parseResponse
  understanding.go           # Understanding / Scope / Signals / Routing types
  understanding_adapter.go   # UnderstandingTransducer (canonical Transducer)
  semantic_classifier.go     # Vector classify + stores + SharedSemanticClassifier
  taxonomy.go                # TaxonomyEngine, SharedTaxonomy, ClassifyInput
  taxonomy_persistence.go    # TaxonomyStore DB hydration
  learning.go                # Critic / learned_exemplar extraction
  consolidation.go           # ConsolidationWorker async sleep-cycle
  client.go                  # Modularization marker
  client_types.go            # Provider configs, wire types, LLMClient alias
  client_factory.go          # DetectProvider, NewClientFrom*, tiering, worker
  client_schema.go           # Piggyback structured-output builders
  client_tool_helpers.go     # Shared tool-call helpers
  client_{zai,anthropic,openai,gemini,xai,openrouter,ollama}.go
  client_gemini_{files,streaming,tools}.go
  client_zai_{retry,streaming}.go
  claude_cli_client.go       # Claude Code CLI subprocess
  codex_cli_client.go        # Codex CLI
  codex_cli_probe.go         # Auth/health probe
  codex_exec_client.go       # Exec client alias
  tracing_client.go          # ReasoningTrace capture wrapper
  metrics.go                 # Process-wide LLMMetrics
  transport.go               # Shared HTTP transport (campaign parallelism)
  scanner_pool.go            # SSE scanner buffer pool
  utils.go / debug.go
```

### 3.2 Top non-test sources (line counts ≈ from prior inventory)

| Path | Lines | Purpose |
|------|------:|---------|
| `semantic_classifier.go` | ~1254 | Dual-store vector classify, hydrate, fact inject |
| `client_zai.go` | ~1041 | Z.AI chat + structured + tools |
| `transducer_llm.go` | ~949 | LLM-first understand + routing |
| `tracing_client.go` | ~946 | Trace wrapper + tool result paths |
| `client_gemini.go` | ~944 | Gemini complete/schema/thinking |
| `taxonomy.go` | ~799 | Mangle taxonomy engine |
| `understanding_adapter.go` | ~725 | Canonical Transducer impl |
| `client_anthropic.go` | ~686 | Anthropic messages + cache |
| `client_types.go` | ~624 | Configs + request/response DTOs |
| `transducer.go` | ~616 | Intent, corpus matching, interfaces |
| `codex_cli_client.go` | ~596 | Codex subprocess |
| `claude_cli_client.go` | ~576 | Claude CLI subprocess |
| `client_openai.go` | ~505 | OpenAI-compatible chat |
| `client_openrouter.go` | ~441 | OpenRouter multi-model |
| `client_factory.go` | ~425 | Factory + classification tier |
| `client_gemini_files.go` | ~403 | Files API / cache content |
| `client_gemini_tools.go` | ~400 | Function calling |
| `learning.go` | ~400 | Meta-cognitive pattern extract |

---

## 4. Transducer deep dive

### 4.1 Interfaces

Defined in `transducer.go`:

```text
Transducer
  ParseIntent(ctx, input) (Intent, error)
  ParseIntentWithContext(ctx, input, history) (Intent, error)
  ParseIntentWithGCD(ctx, input, history, maxRetries) (Intent, []string, error)
  ResolveFocus(ctx, reference, candidates) (FocusResolution, error)
  SetPromptAssembler(pa)
  SetStrategicContext(context)

TransducerWithKernel extends Transducer with kernel integration for routing.
```

Canonical constructor: `NewUnderstandingTransducer(client LLMClient) Transducer`.  
Always returns `*UnderstandingTransducer`; if the client implements `ThinkingProvider` with thinking enabled, the thinking methods are selected inside `LLMTransducer.methodPlan`.

### 4.2 `Intent` (kernel-facing)

| Field | Meaning |
|-------|---------|
| `Category` | `/query`, `/mutation`, `/instruction` |
| `Verb` | `/review`, `/fix`, `/explain`, `/assault`, … |
| `Target` / `Constraint` | Scope strings (sanitized for facts) |
| `Confidence` | 0.0–1.0 |
| `Response` | Surface NL (Piggyback-era / Understanding surface) |
| `MemoryOperations` | promote/forget ops |
| `Outcome` | Typed classification outcome; zero = no model classified this intent |
| `IsQuestion` | From Understanding signals / interrogative semantic types |

`Intent.ToFact()` builds:

```text
user_intent(/current_intent, Category, Verb, sanitize(Target), sanitize(Constraint))
```

`sanitizeFactArg` strips Mangle-significant characters and caps length (injection hardening; exercised in `break_test.go`).

### 4.3 `Understanding` (LLM-facing)

From `understanding.go`:

- **Core:** `PrimaryIntent`, `SemanticType`, `ActionType`, `Domain`, `Scope`, constraints, confidence  
- **Signals:** question / hypothetical / multi-step / negated / confirmation / urgency  
- **SuggestedApproach:** mode, primary/supporting shards, tools, context needs  
- **Routing:** harness-filled after `deriveRouting` (may override suggestions)  
- **SurfaceResponse:** user-visible text  

Envelope: `UnderstandingEnvelope{understanding, surface_response}`.

### 4.4 `ParseIntentWithContext` pipeline (`understanding_adapter.go`)

1. Lazy `initialize`: load JIT or embedded understanding prompt; construct `LLMTransducer`.  
2. Empty input → safe `/explain` intent.  
3. Truncate input > 50_000 chars.  
4. **No stability-bypass** — every turn classifies fresh (prior short-circuit removed; misclassified “thanks” as `/fix`).  
5. `SharedSemanticClassifier.Classify` (optional; failures non-fatal).  
6. `llmTransducer.Understand(...)` with history, matches, session ambient, strategic context.  
7. On error: return degraded `/explain` with **nil error** (contract); carry the typed cause in `Intent.Outcome`.  
8. Cache last understanding; `understandingToIntent` maps action→verb, semantic→category, carries `IsQuestion`. The intent's `Target` is `scope.target`, except that `scope.file` replaces it when the target is empty or abbreviates the file (the file's slash-normalized path ends with it, `abbreviatesFile`): a delegated task then names the file a tool can open. As built 2026-10-28, after "research problems.log" sent `read_file` after a file that does not exist while `scope.file` held the run's `.nerd/logs/<run>_problems.log`.

### 4.5 `LLMTransducer.Understand` (`transducer_llm.go`)

1. `BuildPrompt`: ambient workspace, strategic context, high-sim semantic exemplars (>0.8), last ≤5 history turns (incl. thought summaries), current request.  
2. `client.CompleteWithSystem(ctx, systemPrompt, fullPrompt)`.  
3. `parseResponse` via `ExtractCleanJSON` (last valid balanced JSON object; cap 1000 candidates).  
4. Accept envelope **or** bare Understanding; `normalizeLLMFields` lowercases vocab fields.  
5. `deriveRouting` (not discarded validation).  
6. Dense timing logs: prompt / LLM / parse / route bottleneck labels.

### 4.6 Routing derivation

With `RoutingKernel`:

| Query predicate | Purpose |
|-----------------|---------|
| `mode_from_semantic` / `mode_from_action` / `mode_from_domain` | Mode selection |
| `shard_affinity_action` / `shard_affinity_domain` | Primary + supporting shards (score ≥50 supports) |
| `context_affinity_*` | Context priorities |
| tool affinity queries | Tool priorities + blocked tools from constraints |

Signal override: `IsHypothetical` → mode `dream`.

If kernel implements `KernelAsserter`, assert per turn:

- `current_understanding(Semantic, Action, Domain, ScopeLevel)`  
- `llm_suggested_mode`, `derived_mode`, `derived_primary_shard`  
- `derived_context_priority`, `derived_tool_priority`  

Comments document consumption by `perception_routing.mg`, context compilation, JIT selection; facts retracted at turn start by chat `process.go`.

Without kernel: routing copies LLM `SuggestedApproach`.

### 4.7 Action → verb mapping (selected)

| action_type | verb |
|-------------|------|
| implement | `/create` |
| modify | `/fix` |
| refactor | `/refactor` |
| verify | `/test` |
| attack | `/assault` |
| review (+ security domain) | `/security` else `/review` |
| investigate (+ testing) | `/debug` else `/analyze` |
| chat | `/converse` |
| unknown | `/explain` (warn) |

Category: instruction semantic → `/instruction`; mutating actions → `/mutation`; else `/query`.

### 4.8 Gemini thinking path

`classification_schema.go` holds the flattened `understandingSchema` (Gemini max schema depth 6) with `CompleteWithSchema` when available.

### 4.9 Verb-corpus dual path (`transducer.go`)

`matchVerbFromCorpus`:

1. Regex candidates from `GetVerbCorpus()` (populated from SharedTaxonomy at init).  
2. Semantic classify → kernel facts (or seed fallback semantic facts).  
3. `SharedTaxonomy.ClassifyInput`.  
4. Default `/explain` @ 0.3 confidence.

Input to regex capped at 2000 chars (`maxRegexInputLen`).

---

## 5. Semantic classifier deep dive

### 5.1 Architecture

```
input
  → Embed (RETRIEVAL_QUERY / task-aware)
  → parallel Search: EmbeddedCorpusStore + LearnedCorpusStore
  → merge (learned boost +0.1, cap 1.0) + dedupe + MinSimilarity filter
  → inject semantic_match facts into core.Kernel
  → return []SemanticMatch for prompt exemplars / logs
```

### 5.2 Types & config

| Type | Role |
|------|------|
| `SemanticMatch` | text, verb, target, constraint, similarity, rank, source |
| `CorpusEntry` | corpus row |
| `EmbeddedCorpusStore` | baked intent definitions; optional SQLite cache |
| `LearnedCorpusStore` | dynamic patterns via store backend + autopoiesis |
| `SemanticConfig` | TopK=5, MinSimilarity=0.5, LearnedBoost=0.1, parallel=true |

### 5.3 Boot / hydrate

`NewSemanticClassifierFromConfig`:

- Builds `embedding.NewEngine` with `TaskType: RETRIEVAL_QUERY`.  
- On engine failure: returns classifier with nil stores/engine (**graceful degrade**).  
- Cache path: `.nerd/intent_embeddings.db` when taxonomy has workspace.  
- Hydrate from kernel intent definitions with **60s** timeout (`intentHydrateTimeout`), chunk size **32** (durable progress).  
- `InitSharedSemanticClassifier` / `CloseSharedSemanticClassifier` for process globals.

### 5.4 Classify limits

- Empty input → nil.  
- ClassifyWithoutInjection truncates at 32 KiB.  
- Embedding failures → empty matches (regex-only fallback), not hard error.  
- Parallel search uses `errgroup`; search errors warn only.

### 5.5 Learning loop

`learning.go` + `ConsolidationWorker`:

- The vocabulary critic proposes `learned_exemplar(...)` facts from visible task results and explicit user corrections. Legacy control fields and native thinking blocks are excluded.
- Async queue capacity 100; drops when full (never blocks chat).  
- Successful facts may call `SharedSemanticClassifier.AddLearnedPattern`.  
- Taxonomy persists learned rules to `.nerd/mangle/learned_taxonomy.mg` (not kernel `learned.mg`).

---

## 6. LLM clients deep dive

### 6.1 Interface surface

`LLMClient` is an alias of `types.LLMClient` (base: `Complete`, `CompleteWithSystem`).  
Concrete clients extend with optional capabilities:

| Capability | Typical methods | Providers (partial) |
|------------|-----------------|---------------------|
| Tools | `CompleteWithTools`, `CompleteWithToolResults` | most API clients |
| Streaming | `CompleteWithStreaming` / SSE callbacks | Gemini, ZAI, Claude CLI |
| Schema | `CompleteWithSchema`, `SchemaCapable` | Gemini, Claude CLI |
| Thinking | `ThinkingProvider` | Gemini |
| Semaphore | `DisableSemaphore` | ZAI (scheduler integration) |

Tool DTOs: package-local `ToolResult`; aliases for `ToolDefinition`, `ToolCall`, `LLMToolResponse`.

### 6.2 Factory & config precedence

```
.nerd/config.json (config is boss)
  engine: claude-cli | codex-cli | api
  provider + api keys + model + classification_model + reasoning_effort
  + gemini/ollama/worker/planner blocks
else env (order): ANTHROPIC → OPENAI → GEMINI → XAI → ZAI → OPENROUTER
```

Explicit provider without key → **error, no silent fallback** (`LoadConfigJSON`).

`NewClientFromConfig` engine switch before provider switch.  
`NewClassificationClientFromConfig`:

| Provider | Default classification model |
|----------|------------------------------|
| Anthropic | `claude-haiku-4-5` + system caching |
| Gemini | `gemini-3.1-flash-lite` |
| OpenAI | `gpt-4o-mini` |
| zai/xai/openrouter | only if `ClassificationModel` set; else nil → use main client |
| Meta/DashScope/Moonshot | OpenAI-compatible client; explicit model optional |
| CLI engines | nil (no tiering) |

**Critical:** main `Model` is **not** applied to classification — historical bug put large models on every-turn critical path.

`NewWorkerClientFromUserConfig`: secondary LLM for shards/spawn.

`NewPlannerClientFromUserConfig`: reasoning-intensive secondary slot.

For Meta, root and per-slot `reasoning_effort` accept `minimal` through
`xhigh` and model-dependent `max`. Main and classification requests use
their respective configured efforts. A shard profile can override the
serving slot's effort. Other OpenAI-compatible vendors omit the field.

`NewImageClientFromUserConfig`: Gemini image models (not ollama worker).

### 6.3 Provider notes

| Provider | File(s) | Distinguishing behavior |
|----------|---------|-------------------------|
| **Z.AI** | `client_zai.go`, retry, streaming | Semaphore, structured json_object, thinking budget types |
| **Anthropic** | `client_anthropic.go` | System prompt caching (`EnableSystemCaching`), tool_use blocks |
| **OpenAI** | `client_openai.go` | Chat completions + tools + stream options |
| **Gemini** | gemini + files/tools/streaming | Thinking levels, Google Search, URL context, files API, token count, **ErrLLMUnavailable** on durable 5xx |
| **xAI** | `client_xai.go` | API-key path |
| **OpenRouter** | `client_openrouter.go` | Multi-model proxy + site headers |
| **Ollama** | `client_ollama.go` | Local OpenAI-compat `/v1` |
| **Meta / DashScope / Moonshot** | `client_openai_compat.go` | Shared OpenAI-compatible transport. Meta sends configured standard and Contributor model IDs and validates reasoning for the effective model before dispatch. |
| **Claude CLI** | `claude_cli_client.go` | Subprocess, rate-limit typed errors, max turns |
| **Codex CLI** | `codex_cli_client.go`, probe, exec | Health probes map login/skill/rate failures |

### 6.4 Structured output / Piggyback schemas

`client_schema.go` parses **canonical** `articulation.PiggybackEnvelopeSchema` once (avoids schema drift).

| Builder | Enforcement style |
|---------|-------------------|
| `BuildZAIPiggybackEnvelopeSchema` | `json_object` only (prompt must carry schema) |
| `BuildOpenAIPiggybackEnvelopeSchema` | strict `json_schema` |
| `BuildGeminiPiggybackEnvelopeSchema` | raw schema map for responseJsonSchema |
| `BuildOpenRouterPiggybackEnvelopeSchema` | strict json_schema |

**Note:** classification uses **Understanding** contract, not Piggyback. JIT prompt validation **rejects** prompts containing `"control_packet"` or legacy `category/verb/target/constraint` fields.

### 6.5 Transport & streaming hygiene

- `transport.go`: process-wide `http.Transport` — MaxIdleConnsPerHost 64, MaxConnsPerHost 128, HTTP/2 preferred (campaign parallel LLM).  
- `scanner_pool.go`: 64 KiB pooled buffers for SSE scanners.  
- `utils.requiresJSONOutput`: prompt markers force JSON MIME/mode.

### 6.6 Tracing

`TracingLLMClient` wraps any `LLMClient`, sets shard context, stores `ReasoningTrace`, records `RecordLLMCall` metrics. Used so shard LLM traffic is attributable for learning/consolidation.

---

## 7. Taxonomy engine

`TaxonomyEngine` owns a dedicated `mangle.Engine` (not the Cortex kernel):

**Schema load order** (`taxonomySchemaFiles`):

1. `schemas_intent.mg`  
2. `core.DefaultIntentSchemaFiles()`  
3. `schemas_learning.mg` (fallback Decl if missing)  
4. `policy/taxonomy_qualifiers.mg`  
5. `policy/taxonomy_inference.mg`  

Schemas loaded **once** per engine (bug #18: prior per-call Reset+reload was hot-path cost).

Default verb data asserted as `verb_def` / `verb_synonym` / `verb_pattern`.  
Learned path: workspace `.nerd/mangle/learned_taxonomy.mg` only.  
`SetWorkspace` reloads learned file.  
`HydrateFromDB` via `TaxonomyStore`.  
`QueueForLearning` → ConsolidationWorker.

`SharedTaxonomy` init at package load; failures print CRITICAL but process continues with degraded corpus.

---

## 8. Integration map

| Consumer | How it uses perception |
|----------|------------------------|
| `cmd/nerd/chat` | Boots client + transducer; every user turn `ParseIntentWithContext` |
| `cmd/nerd` direct actions | May construct intents / clients for one-shot verbs |
| `cmd/nerd/cmd_auth.go` | Claude/Codex auth |
| `cmd/nerd/cmd_campaign.go` | LLM clients for campaign workers |
| `internal/session` | Executor holds Transducer / clients |
| `internal/core` / shards | Routing facts; TracingLLMClient for shard calls |
| `internal/articulation` | Piggyback types aliased; schema source of truth |
| `internal/embedding` | Query embeddings for SemanticClassifier |
| `internal/store` | Learned corpus backend |
| `internal/config` | Provider/engine/model keys |
| `tests/e2e/*perception*` | Contract, adversarial, stateful tests |
| `cmd/tools/verify_taxonomy` | Taxonomy verification tool |

### Downstream of Intent

```
Intent.ToFact → user_intent
  → policy derives next_action / permitted
  → VirtualStore executes
  → articulation emits surface
```

`IsQuestion` and routing facts influence whether work is delegated to shards vs answered directly (chat/session arbitration outside this package).

---

## 9. Safety surface (summary)

| Mechanism | Location |
|-----------|----------|
| Fact arg sanitization | `sanitizeFactArg` |
| Input length caps | 50k parse, 32k classify, 2k regex |
| Config is boss | no silent key fallback when provider set |
| Outage / auth / unreadable answer vs ambiguity | `Intent.Outcome` / `classification_outcome` |
| Queue drop not block | ConsolidationWorker |
| Double-stop safe | ConsolidationWorker `stopOnce` |
| Verb corpus concurrency | `verbCorpusMu` RWMutex |
| Mangle injection tests | `break_test.go` |

Constitutional `permitted(...)` is **kernel policy**, not enforced inside perception clients (clients will call whatever the harness requests).

---

## 10. Observability (summary)

- `logging.Perception` / `PerceptionDebug` / `PerceptionError` with stage timers.  
- Bottleneck labels: `LLM_API`, `PROMPT_BUILD`, `PARSE_ROUTE`.  
- `LLMMetrics` process map keyed `shardCategory:shardType`.  
- Interaction audit records for vocabulary learning from visible task results.
- Auth probes for CLI engines.

See [11-OBSERVABILITY.md](11-OBSERVABILITY.md).

---

## 11. Gaps pointer

Honest partials and non-gaps: [03-GAP-ANALYSIS.md](03-GAP-ANALYSIS.md).  
Prioritized backlog: [TODO.md](TODO.md).  
Open design questions: [OPEN-QUESTIONS.md](OPEN-QUESTIONS.md).

---

## 12. Verify commands

```powershell
go test ./internal/perception/...
go test ./tests/e2e/ -run 'Perception|Intent' -count=1
```

---

## 13. File role quick map (non-test)

| Area | Files |
|------|-------|
| Transduction | `transducer*.go`, `understanding*.go` |
| Semantic | `semantic_classifier.go` |
| Taxonomy / learn | `taxonomy*.go`, `learning.go`, `consolidation.go` |
| Clients | `client_*.go`, `claude_cli_*.go`, `codex_*.go` |
| Cross-cut | `tracing_client.go`, `metrics.go`, `transport.go`, `scanner_pool.go`, `debug.go`, `utils.go` |

---

**End of IMPLEMENTED_SPEC** — living document; update when public contracts or factory behavior change.


## Decoded retry accounting: bounded local candidate

**LOCALLY VERIFIED:** candidate `a6aaaf0f1cbc429dac34f57b3d92bba2486c8fca`
closes GAP-PERCEPTION-RETRY-USAGE at the decoded usage boundary.
`internal/perception/usage_track.go:75` marks missing token metadata unknown
before an empty report is dropped. Known counts and normal answer/retry behavior
are preserved. The existing reasoning-only retry now exercises the broker,
nested captures and tracker (`internal/perception/client_openai_compat_empty_retry_test.go:34`);
metadata-presence and known-zero controls are at
`internal/perception/client_openai_compat_empty_retry_test.go:107`.
The real-kernel mission control is at
`internal/campaign/recurse_mission_retry_usage_test.go:16`.

The focused controls and complete perception/broker/usage/campaign race suites
pass locally. The uncached full offline sqlite_vec suite, tagged build and vet
also pass. The test harness gives only session fixtures physical temporary
storage to avoid a pre-existing invalid `/tmp/.git`; other packages retain short
Chrome socket paths. VCS stamping and assertions are unchanged. Execution logs
remain outside the architecture corpus. Publication is pending the unavailable
required private-terms scanner. No live model, R7 qualification, universal
transport-failure accounting or billing guarantee follows.


## Accepted body-read uncertainty: bounded local candidate

**LOCALLY VERIFIED:** candidate `567d7926565626a24082a7416d11e4144fb03abe`
closes GAP-PERCEPTION-ACCEPTED-READ for HTTP 200 body-read errors in compatible
non-streaming chat. The error branch of
`internal/perception/client_openai_compat.go:545` notifies the existing
incomplete-usage observers before the unchanged retry/error path. Existing
broker capture preserves known totals as partial lower bounds, and mission
policy stops subsequent admission with `/unknown_spend`.

`internal/perception/accepted_body_usage_test.go:20` uses a deterministic
RoundTripper for clean, failed-read/recovered and canceled responses. It verifies
normal answers, known totals, nested uncertainty, receipt status, request counts
and body closure. `internal/campaign/recurse_mission_body_read_test.go:16` uses a
local truncated HTTP response and the real broker/meter/kernel; the saved
mission retains the known 2,000 micro-USD and uncertainty. Clean admission and
prior decoded-missing-usage controls pass. Focused repeated race controls,
complete broker/usage/campaign race suites, full offline tests, build and vet
pass locally. Execution artifacts remain outside the architecture corpus.

This is not universal transport or billing completeness. Pre-connect failures,
malformed replies, other adapters and streams need separate evidence; existing
phase-bound estimated limits remain soft. No permission, guard-source ownership
or recovery changes are part of the repair. Publication is pending the required
unavailable private-terms scan; no live R7 qualification follows.

## Mission request dispatch interlock

`internal/perception/usage_track.go:14` now interlocks the 30 perception HTTP
send sites with the caller's optional attempt scope. Mission-owned transport
loss marks usage unknown before retry dispatch; ordinary request behavior is
unchanged. The cancellation-ignoring transport control is
`internal/perception/attempt_dispatch_test.go:21`, and the production factory,
broker and direct TypeSafe controls are
`internal/campaign/recurse_mission_attempt_stop_test.go:46`. This closes the
bounded request-stop gap, not hard billing, pre-mission boot, CLI engine or
independent paid-tool coverage.

## Verb taxonomy boot cost

The shared verb taxonomy is built with one schema analysis and one fixpoint
(`Engine.LoadSchemaSources`, `internal/mangle/engine.go:380`); it ran 18
analyses and 414 full evaluations at package init before. `BenchmarkNewTaxonomyEngine`
(`internal/perception/taxonomy_boot_bench_test.go:47`) measures it: 1270 ms and
487 MB before, 50 ms and 30 MB after. Every `nerd` command pays this at init,
`nerd --help` included.

### Final classification and grounded answer identity

Classifications admit complete final roots through the existing bounded
method plan. Nested fragments, earlier examples followed by failed attempts,
and duplicate root or understanding members fail structural admission
(`internal/perception/classification_admission.go:40`,
`internal/perception/classification_outcome_test.go:504`).
Responses answer citations follow the visible assistant text across parts
and messages. The shared history encoder preserves identified whitespace
parts (`internal/perception/responses_reply.go:198`,
`internal/perception/responses_input.go:106`).

### OpenRouter attempt pacing

The shared dispatch path applies OpenRouter's per-client pacing before usage
admission and HTTP dispatch
(`internal/perception/usage_track.go:14`,
`internal/perception/client_openrouter.go:90`). Virtual-clock tests cover
mixed text/tool retry timing, differing transit times, and cancellation
without an attempt or usage uncertainty
(`internal/perception/client_openrouter_uplift_test.go:163`, `:205`).

The Meta workspace opt-out applies to explicit searches and runtime grounding toggles. Attachment checks the immutable setting at `internal/perception/client_meta_responses.go:248`. Discovery and runtime control use the same permission at `internal/perception/client_meta_responses.go:281`. The regression exercises all five client routes through local HTTP at `internal/perception/meta_paid_search_test.go:19`.
