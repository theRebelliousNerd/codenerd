# 03 — Gap Analysis (perception)

| Gap | Current deficiency | Exit criterion | Status |
|---|---|---|---|
| GAP-PERCEPTION-META-MODELS | The client previously admitted only Contributor model IDs. | Chat Completions and Responses send the selected standard or Contributor model unchanged, and reject incompatible reasoning before sending. | Verified by `TestMetaClientSendsSelectedModelAndEffort` and `TestMetaClientValidatesEffortAgainstEffectiveModel` (`internal/perception/client_meta_model_test.go:11`). |

## Compatible streaming setup uncertainty

GAP-PERCEPTION-COMPAT-STREAM-LOSS is closed locally in
`85da34c28503eb5637994ef010db0cd35d67270d`.
`internal/perception/client_openai_compat.go:824` notifies incomplete observers
after a Chat streaming setup transport error, before retry/cancellation. A
recovered stream retains its complete answer and token/cache counts while its
broker bill stays partial. A local endpoint consumes the inference request
before closing without headers in
`internal/perception/compat_stream_lost_response_test.go:23`. Clean completion,
typed cancellation, exhaustion, HTTP 400 and one midstream EOF/no-replay
control pass. The production single-key factory/real-kernel mission control in
`internal/campaign/recurse_mission_compat_stream_loss_test.go:23` retains known
spend and persists `/unknown_spend`; clean and known-budget controls remain
distinct. Other stream setup loops, malformed events, missing terminal usage,
non-200 billing and hard limits remain separate obligations. Publication awaits
the required private-terms scanner; no live qualification follows.

## Cross-provider lost-response uncertainty

GAP-PERCEPTION-CROSS-LOSS is closed locally in
`33bf57d2731bde876270dfe635b4efa4177be869`. Compatible Chat
(`internal/perception/client_openai_compat.go:545`), shared non-streaming
Responses (`internal/perception/responses_transport.go:57`) and grounded search
(`internal/perception/client_openai_compat_grounding.go:239`) notify existing
incomplete observers after transport errors, before retry/cancellation.
Known counts survive and missing cost stays unknown without inventing a bill.
Actual-server broker controls are in
`internal/perception/cross_provider_lost_response_test.go:17`; the three
production single-key factory/real-kernel mission paths are controlled in
`internal/campaign/recurse_mission_cross_loss_test.go:23`. They preserve clean
success, cancellation, retry bounds and known-budget stops while persisting
`/unknown_spend` after recovery. Existing sanitizer and shared OpenAI controls
pass. This covers three non-streaming funnels; non-200 billing, other transport
loops and hard billing limits remain separate. Publication awaits the required
private-terms scanner; no live qualification follows.

## Anthropic lost-response uncertainty

GAP-PERCEPTION-ANTHROPIC-LOST-RESPONSE is closed locally in
`271336b1b43d9feeda0450ae1b76fdac00caf617`.
`internal/perception/anthropic_transport.go:147` notifies incomplete observers
after a Messages transport error, before retry or cancellation returns. The
endpoint may have received the request and lost its response; later success
cannot establish that the first exchange was free. This conservative boundary
preserves known reports and does not invent charges. A local HTTP server reads
the complete inference body then closes without headers in
`internal/perception/anthropic_lost_response_test.go:52`; chat, tools, stream,
cancellation and retry-limit controls preserve their behavior. Counted
continuation parts remain present in
`internal/perception/anthropic_lost_response_test.go:143`. The production
single-key factory, broker and real-kernel mission control is
`internal/campaign/recurse_mission_lost_response_test.go:21`: known spend is
retained, unknown stops admission, and clean/known-budget controls remain
distinct. Non-200 billing classification, other provider transports and hard
billing bounds remain separate obligations. Publication awaits the required
private-terms scanner; no live rung result follows.

## Anthropic decoded-attempt accounting

GAP-PERCEPTION-ANTHROPIC-ATTEMPTS is closed locally in
`ac50802fe1441b05d1530c76df6d31868596d14f`.
`internal/perception/anthropic_transport.go:257` observes each decoded
non-streaming HTTP 200 attempt before envelope validation. Incomplete retries
and paused turns retain their counts even if later work fails. Missing usage
and send/read/decode failures retain uncertainty through enclosing observers.
Callers do not report the accepted exchange aggregate again. Accepted response
content/usage, continuation admission, retry/cancellation and streaming retain
their existing behavior. Offline broker/tracker and continuation/error controls
are in `internal/perception/anthropic_attempt_usage_test.go:54` and
`internal/perception/anthropic_attempt_usage_test.go:146`; the real-kernel
unknown-spend and over-budget stops are exercised in
`internal/campaign/recurse_mission_anthropic_usage_test.go:20`.
Recovered non-200 replies hidden inside sendMessages and server-tool per-use fees
remain separate accounting obligations. All-zero Anthropic usage retains the
existing conservative unknown interpretation. Publication awaits the required
private-terms scanner. No hard billing guarantee or live rung result follows.

## Accepted response body-read uncertainty

GAP-PERCEPTION-ACCEPTED-READ is closed locally in
`567d7926565626a24082a7416d11e4144fb03abe` for compatible non-streaming chat.
`internal/perception/client_openai_compat.go:545` marks an unreadable HTTP 200
attempt unknown before continuing the existing retry/error path. A later report
cannot resolve that uncertainty. Known counts, typed cancellation, request
counts and body cleanup pass the offline transport controls at
`internal/perception/accepted_body_usage_test.go:20`. Real-kernel mission
admission stops and persists `/unknown_spend` in
`internal/campaign/recurse_mission_body_read_test.go:16`; clean responses remain
admitted. Repeated race and full offline checks pass locally. Publication awaits
the required private-terms scan. Pre-connect failures, malformed replies, other
transports and streams remain separate accounting obligations; no billing or
hard spend guarantee follows.

## Retry usage uncertainty

| Gap ID | Capability | Current state | Target state | Severity | Phase | Blocking dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-PERCEPTION-RETRY-USAGE | Account for every completed provider attempt | Decoded boundary closed locally in `a6aaaf0f1cbc429dac34f57b3d92bba2486c8fca`: `internal/perception/usage_track.go:75` notifies incomplete captures before dropping empty usage | Preserve reported counts and notify enclosing incomplete observers for each attempt without token metadata | P0 | Locally verified; publication pending | Required private-terms scan unavailable | Reasoning-only retry, known-zero/presence controls and real-kernel mission admission pass; fully reported retries remain admitted; transport failures and malformed replies remain outside this bounded result |

The required contract is in `09-SAFETY-AND-INVARIANTS.md`, under retry usage
uncertainty. A successful answer is not evidence that every billed attempt was
accounted for. This gap does not authorize changing model selection, retry
limits, or mission policy.

## Accepted cold-classifier lifetime target (2026-10-02)

**VERIFIED CURRENT — bounded implementation/live slice:** strict constructor ownership/cancellation, cache preservation/retry, optional fallback and shared admission controls plus focused race pass (`artifact:.corpus-build/runs/all-features-20261002/round6-coldboot-corrected.receipt.json`, `round6-coldboot-race.receipt.json`). Fresh normal-entry timeout20s now exits21.6602s and preserves448 cache rows with integrity OK, before later prompt initialization. This supersedes the contextless production constructor observation below. The learned-store backend constructor still has contextless SQL and requires a separate store-owned spec/packet; complete suites, global isolation and model-turn/world-model proof remain open.

**PARTIAL — GAP-PERCEPTION-BOOT-CONTEXT:** `transducer.go#InitPerceptionLayer`, `semantic_classifier.go#InitSemanticClassifier` and `#NewSemanticClassifierFromConfig` lose the calling boot context; cold hydration uses a Background-derived cap. The root normal-entry 20-second probe continued hydration and exited after 58.4495 seconds. Evidence: `artifact:.corpus-build/runs/all-features-20261002/02-execution/handoff-5.json`.

**PROPOSED UPLIFT:** introduce context-aware construction and keep compatibility wrappers. Derive optional hydration limits from the caller. Parent cancellation aborts construction and prevents shared-classifier publication; an optional local cap/service failure with a live parent may retain existing degraded behavior. Cache admission/traversal, SQL operations and embedding requests observe cancellation. Close constructor-owned handles on failure, preserve completed cache writes, and permit a later healthy retry. Do not introduce a detached hydration goroutine, change routing/permissions or discard the cache. Exit: real blocked embedding HTTP cancellation, typed parent cancellation, local-cap/outage fallback, partial-cache reopening/retry, constructor ownership and shared-publication controls, plus the system normal-entry discriminator. Shared-context isolation remains separately open.

## Accepted JIT envelope target (2026-10-02)

**PARTIAL — GAP-PERCEPTION-JIT-CONTRACT:** `internal/perception/understanding_adapter.go#UnderstandingTransducer.getSystemPrompt` compiles perception at line 117 but `#isValidUnderstandingPromptContract` at line 135 rejects any occurrence of legacy field names, including legitimate nested scope.target from `internal/prompt/atoms/system/perception.yaml#system/perception/output_format`. Root inspected the source; artifact:.corpus-build/runs/all-features-20261002/03-prompt/handoff-2.json records the normal-entry fallback observation. The July narrative below is historical and is not current implementation evidence.

**PROPOSED UPLIFT:** the actual perception model request uses the canonical UnderstandingEnvelope JIT atoms, retains legitimate nested fields and methodology, and excludes competing Piggyback envelopes. Validate the owning output schema rather than blacklisting words anywhere in the complete prompt. Expose bounded fallback cause/actual contract diagnostics without leaking full prompts. Preserve intentional fallback on genuinely missing, malformed or conflicting contracts. Root tests require actual production assembly and captured model requests plus missing/conflicting negative controls; a mocked valid string or successful compile alone cannot close the gap. No routing/permission changes or new control fields are part of this packet. Companion GAP-PROMPT-PERCEPTION-CONTRACT owns atom selection. Accepted, not yet implemented or verified.

The dependency contract also requires `perception/understanding.yaml` schema and examples to nest `signals` and `suggested_approach` under `understanding`. These fields remain meaningful typed input, not extra top-level envelopes. Capture a real full-corpus request and validate that shape without weakening missing/malformed/conflicting controls.

**VERIFIED CURRENT — bounded production-bridge receipt:** `artifact:.corpus-build/runs/all-features-20261002/round4-perception.receipt.json` records a passing `TestPerceptionJIT_` gate on the modified checkout. Real compiler/assembler/transducer request captures cover canonical perception/firewall contracts, dependency closure, missing/malformed/conflicting fallback, planner campaign phases and ordinary conversational Piggyback. Fixtures use the production campaign context shape; no control assertion was weakened. This supersedes the accepted-not-implemented sentence for these named behaviors only. Full-package, shipped-seed parity, fresh binary and live provider/world-model consumption remain separate unclosed obligations.

Focused production-bridge race controls also pass in `artifact:.corpus-build/runs/all-features-20261002/round4-world-perception-race.receipt.json`; this is not full-package race or live-provider qualification. The subsequent shared reconciler correction requires fresh gates before claiming its dependent paths qualified.

> Last verified: **2026-07-13**
> Compare vision/north star vs **actual code** in `internal/perception/`.

## Spec vs reality matrix

| Aspiration | Reality | Gap? |
|------------|---------|------|
| LLM describes, harness decides | `deriveRouting` + Intent facts; LLM suggestions overridable | **Non-gap** |
| Fast path classification | `NewClassificationClientFromConfig` | **Non-gap** (watch nil fallback to main model) |
| Semantic + Mangle grounding | Dual stores + inject + taxonomy | **Partial** when embed boot fails |
| JIT classification prompts | Assembler + contract check + embedded fallback | **Partial** (string snippet contract) |
| Uniform LLMClient capabilities | Base interface thin; tools/stream/schema optional | **Gap** (callers type-assert) |
| Full field vocabulary validation | `validate()` exists but unused on hot Understand path | **Gap / intentional dead code** |
| Piggyback for intent | UnderstandingEnvelope is classification contract | **Non-gap** (evolution; Piggyback for emission) |
| Never block chat on learning | ConsolidationWorker drop-on-full | **Non-gap** |
| Honest outage messaging | `Intent.Outcome` + `perception_outcome.mg` notice | **Non-gap** (provider failure classes are shared across adapters) |
| Multi-workspace taxonomy isolation | Shared globals + SetWorkspace | **Partial** |
| Provider README accuracy | Operator README somewhat stale | **Doc gap** (package README, not arch corpus) |
| Complete e2e for every provider | Mock-heavy + gated live | **Partial** |
| Nil provider construction | `NewClientFromConfig` rejects nil with a tested error | **Closed 2026-07-13** |

## Priority ranking

### P0 — correctness / safety

| Item | Notes |
|------|-------|
| Ensure all durable 5xx paths wrap `ErrLLMUnavailable` | Gemini does; audit ZAI/OpenAI/Anthropic/CLI |
| Keep fact sanitization on every ToFact path | Covered for Intent; watch new fact writers |
| Config-is-boss no silent provider swap | Already in factory; preserve under new engines |

### P1 — product latency / quality

| Item | Notes |
|------|-------|
| Always wire classification client in boot | Avoid accidental main-model classification |
| Ensure SharedSemanticClassifier init when embeddings available | Silent nil loses neuro-symbolic path |
| Align JIT understanding atoms with `isValidUnderstandingPromptContract` | Prevent silent fallback |

### P2 — architecture cleanliness

| Item | Notes |
|------|-------|
| Capability interface matrix (ToolsClient, SchemaClient, StreamClient) | Reduce type asserts |
| Remove or re-enable `validate()` with clear policy | Dead code confuses readers |
| Unify dual classification paths documentation in runtime | When is corpus path still called? |

### P3 — polish

| Item | Notes |
|------|-------|
| Refresh `internal/perception/README.md` defaults | Match factory models |
| Metrics export beyond process map | Hook observability package |
| Multi-workspace SharedTaxonomy isolation | Tests vs concurrent workspaces |

## Wave-3 closures (2026-09-25)

- P0 "all durable 5xx paths wrap ErrLLMUnavailable": superseded by the shared
  provider-failure contract (`provider_failure.go`), which classifies every
  HTTP adapter's failures; the degraded turn reads the class.
- P2 "remove or re-enable `validate()`": removed from Go; the vocabulary check
  is a kernel derivation (`perception_routing.mg` `understanding_vocab_miss`),
  consumed by `RealKernelRouter.VocabularyMisses` onto `Routing.VocabularyMisses`.
- P2 "when is the corpus path still called?": `matchVerbFromCorpus` is reached
  only by `DebugTaxonomy` (cmd/tools/verify_taxonomy); the regex NLU helpers,
  `DualPayloadTransducer`, the pull-style `ShardTraceStore` and the second
  `MangleRoutingKernel` adapter were removed as superseded.
- Factory: OpenAI-compatible vendors dispatch from the vendor table alone.

## Explicit non-gaps

- “No code exists” — **false**; large mature package.  
- “Only regex NLU” — **false**; LLM-first is canonical.  
- “No multi-provider” — **false**; seven API + three engines.  
- “Learning blocks OODA” — **false**; async worker with drop.  
- “Constitutional deny inside HTTP client” — **not required** by north star; kernel owns permitted.

## Debt register (honest)

1. Dual mental model: Understanding vs VerbEntry taxonomy.  
2. Optional interfaces explosion without formal capability discovery.  
3. Global singleton classifiers complicate pure DI.  
4. Live tests depend on secrets / network; CI may skip real coverage.

The authoritative implementation contracts for these gaps are the feature cards
in [TODO](TODO.md). In particular, outage normalization is not closed merely by
Gemini's sentinel, and optional Go interfaces are not yet a typed capability or
workspace-ownership contract.

See [TODO.md](TODO.md) for actionable backlog.

### Learned-corpus startup context reaches SQL

The cold-bootstrap cancellation requirement includes the actual writable learned
corpus, not just the wrapper in `semantic_classifier.go`. Its context-aware
constructor must call a context-aware store backend through readiness, profile,
and schema operations. Couple GAP-STORE-LEARNED-CONSTRUCTOR-CONTEXT to this route:
parent cancellation escapes optional degradation, closes owned resources, and
does not publish a successful classifier. Prove actual blocked SQL cancellation,
drain, preserved existing data, and successful retry alongside existing coldboot
and optional-outage controls.


## Required contract: CLI provider failure identity

ClassifyProviderFailure must recognize wrapped RateLimitError as rate_limited and retryable for Claude and Codex CLI adapters, including streaming error paths. Caller cancellation identity takes precedence. User-facing failures must redact raw stderr, body and credentials.

| Gap ID | Capability | Current state / deficiency | Target | Severity | Phase | Dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-PERCEPTION-CLI-RATE-LIMIT | CLI provider failure identity | `ClassifyProviderFailure` recognizes wrapped rate-limit errors after cancellation precedence checks (`internal/perception/provider_failure.go:61`). | Required contract above | P1 | Implemented; focused tests passed; aggregate verification pending | Existing package interfaces | Portable fake CLI production-entry tests prove rate_limited classification, retryability, cancellation identity and safe messages for both adapters; HTTP conformance remains green. |

**Verified current:** `TestCLIProviderFailureConformance` (`internal/perception/provider_failure_conformance_test.go:143`) and `TestClassifyProviderFailure_WrappedRateLimitAndCancellationPrecedence` (`:231`) pass with the shared HTTP and degraded-intent controls in the focused provider-failure suite.


## Required contract: Taxonomy and intent behavior oracles

Taxonomy behavior tests must fail on constructor, worker, corpus-loading, or Mangle inference errors. Use the real verb corpus and assert the exact `/fix` and `/test` outcomes for their representative inputs; do not substitute local candidates or accept any nonempty result, and do not invent confidence thresholds. The `Intent.ToFact` real-kernel round trip must compare the exact typed `user_intent/5` row: ID, category, and verb retain Mangle name identity, while target and constraint remain quoted string values. Hostile punctuation in either string must stay one value and must not create executable facts. Preserve the current taxonomy and transducer behavior while making the tests fail on incorrect or skipped outcomes.

| Gap ID | Capability | Current state / deficiency | Target | Severity | Phase | Dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-PERCEPTION-BEHAVIOR-ORACLES | Taxonomy and intent behavior oracles | `TestTaxonomyEngine_ClassifyInput_Simple` now requires the real corpus and exact `/fix`/`/test` outcomes (`internal/perception/taxonomy_test.go:156`); `TestIntent_ToFactKernelRoundTrip` checks exact typed arguments and the quoted-string kernel round trip (`internal/perception/transducer_uplift_test.go:27`). | Required contract above | P1 | Implemented; focused tests passed; aggregate verification pending | Existing taxonomy corpus and `Intent.ToFact` contract (`internal/perception/transducer.go:301`) | Real-corpus `/fix` and `/test` assertions fail on constructor/worker/inference errors; typed exact-row kernel round trip preserves target/constraint strings and hostile punctuation without creating extra executable facts. |

**Verified current:** `TestTaxonomyEngine_ClassifyInput_Simple` and `TestIntent_ToFactKernelRoundTrip` pass in the focused behavior-oracle gate and the full `internal/perception/...` suite. Exact typed `user_intent/5` arguments preserve target and constraint as strings; hostile punctuation remains a quoted value and creates no additional executable fact. Aggregate corpus verification remains pending.

## Mission request stop contract

Each perception HTTP dispatch must consult the caller-owned uncertainty scope immediately before each attempt, including streaming setup, continuation, grounding and retries. A mission transport error whose request may have been received must mark usage unknown before retry admission. Ordinary callers keep their existing retry behavior. This is the transport side of GAP-USAGE-MISSION-ATTEMPT; the local-server, no-dispatch transport and concurrency controls establish this bounded gap locally. See `internal/campaign/recurse_mission_attempt_stop_test.go:46` and `internal/perception/attempt_dispatch_test.go:21`. Ordinary accounting fixtures remain in force.

| Gap | Former behavior | Required exit | State |
|---|---|---|---|
| GAP-PERCEPTION-BOUNDED-PROMPT-INPUT | Direct calls and several optional metadata fields bypassed classification bounds; the history selector copied evicted turns. | Large request and metadata inputs emit bounded prompts with explicit elisions; the existing full-newest rule and history notices hold. | Closed with focused verification |
| GAP-PERCEPTION-TAXONOMY-RELATION-PROJECTION | Projection queried every relation for every verb and swallowed relation/store errors. | Projection groups the same definitions and witnesses using one read per relation; persistent hydration failure returns an error before scoring. | Closed with focused verification |
| GAP-PERCEPTION-RESPONSES-EVIDENCE-IDENTITY | Grounded answer joins and trims text while citation offsets remained part-local and could name commentary. Whitespace-only parts could disappear on replay. | A grounded provider call preserves Unicode answer anchors across parts and messages. Identified assistant parts replay in order. | Closed with focused verification |
| GAP-PERCEPTION-CLASSIFICATION-ROOT | Classification used a tolerant extractor that could promote a complete child or old example after the final root failed. | The normal classification entry point rejects malformed outer envelopes and incomplete final attempts while admitting a complete final answer after preamble and rejecting duplicate root or understanding members. | Closed with focused verification |
| GAP-PERCEPTION-LAST-UNDERSTANDING | A failed classification left the preceding successful understanding as debug evidence for the latest call. | An admitted turn followed by an invalid response leaves no current debug understanding. | Closed with focused verification |

| Gap | Former behavior | Required exit | State |
|---|---|---|---|
| GAP-PERCEPTION-OPENROUTER-SPACING | Text and stream reserved time before building requests, and tools and retries bypassed spacing. The test measured remote arrival time. | Controlled transport tests prove mixed-mode spacing, retry coverage and cancellation without consuming a slot. | Closed with focused verification |

| GAP-PERCEPTION-META-SEARCH-SPEND | Explicit searches bypass the ordinary grounding switch. | A caller can disable paid searches on all Meta routes. Explicit search sends zero requests, runtime toggles respect the setting, and ordinary inference succeeds. | Closed by the five-role transport test in `internal/perception/meta_paid_search_test.go:19`. |
