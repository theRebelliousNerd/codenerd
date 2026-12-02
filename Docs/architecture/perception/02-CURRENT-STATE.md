# 02 — Current State (perception)

## Bounded compatible streaming setup uncertainty

Local repair `85da34c28503eb5637994ef010db0cd35d67270d` closes the Chat streaming
setup transport-error gap (`internal/perception/client_openai_compat.go:824`).
Recovery keeps the complete answer and known token/cache counts, while broker
receipts remain partial and mission admission stops unknown spend. Actual
endpoint/broker and production-factory mission controls are in
`internal/perception/compat_stream_lost_response_test.go:23` and
`internal/campaign/recurse_mission_compat_stream_loss_test.go:23`. Clean,
cancellation, exhaustion, HTTP 400 and one midstream EOF/no-replay control pass.
This does not establish exhaustive streaming accounting or a billing cap;
publication requires the unavailable private-terms scanner.

## Bounded compatible and Responses transport uncertainty

Local repair `33bf57d2731bde876270dfe635b4efa4177be869` preserves uncertainty
after transport errors in compatible Chat, shared non-streaming Responses and
explicit grounded search. Known successful counts remain present; recovered
lost responses produce partial broker receipts and stop mission admission via
`/unknown_spend`. Actual endpoint-receipt and production single-key factory
controls are in `internal/perception/cross_provider_lost_response_test.go:17`
and `internal/campaign/recurse_mission_cross_loss_test.go:23`. Clean success,
typed cancellation, retry limits, grounded sanitization and shared OpenAI
controls pass. This does not classify non-200 billing or hard billing limits;
publication requires the unavailable private-terms scanner.

## Bounded Anthropic lost-response uncertainty

Local repair `271336b1b43d9feeda0450ae1b76fdac00caf617` notifies incomplete
observers at the Messages transport-error boundary
(`internal/perception/anthropic_transport.go:147`), so a recovered request with
a lost response cannot leave its bill falsely certain. Known successful usage
survives; chat, tools, stream setup and continuation recovery produce partial
broker receipts. The real single-key factory/mission control in
`internal/campaign/recurse_mission_lost_response_test.go:21` stops unknown spend
and preserves clean admission and the known-spend stop. Notification is
conservative even when a transport failure preceded connection. Non-200 status
billing, other provider transports and hard billing limits remain unclassified.
Publication awaits the required private-terms scanner; no live qualification.

## Bounded Anthropic usage accounting

Local candidate `ac50802fe1441b05d1530c76df6d31868596d14f` reports decoded
non-streaming Messages attempts before validating their envelopes, including
discarded incomplete retries and paused turns
(`internal/perception/anthropic_transport.go:257`). Missing usage and later
send/read/decode failures remain unknown; known counts survive. The accepted
response aggregate is returned without a second observation. Broker/tracker
controls cover all four non-streaming surfaces, and real-kernel mission controls
stop unknown or over-budget spend while admitting a clean call. This closes
GAP-PERCEPTION-ANTHROPIC-ATTEMPTS locally; recovered non-200 replies, per-use fees,
hard billing bounds and live recurse qualification remain separate. Publication
requires the unavailable private-terms scanner.

## Bounded current evidence (2026-10-02)

**VERIFIED CURRENT — constructor lifetime:** `internal/perception/transducer.go#InitPerceptionLayerWithContext` (line405) and `semantic_classifier.go#NewSemanticClassifierFromConfigWithContext` (line173) carry boot context into embedding, cache traversal/SQL and hydration. Shared-classifier admission is caller-aware; canceled constructors close owned resources and never publish partial classifiers. Root strict constructor/cache preservation controls and focused race pass in `artifact:.corpus-build/runs/all-features-20261002/round6-coldboot-corrected.receipt.json` and `round6-coldboot-race.receipt.json`. A real normal-entry cold20s probe exits21.6602s, retains448 cache rows with integrity OK and stops before the later prompt corpus (`round6-firstboot-idle.receipt.json`, `round6-firstboot-cache-witness.json`). This is not model-turn/world/CodeDOM acceptance or a universal database/shutdown deadline.

**VERIFIED CURRENT — seed/production-bridge freshness:** full prompt/sync/perception/builder packages pass within `round5-prompt-perception-full.receipt.json`, whose aggregate failure was solely the stale validator golden; the independently refreshed strict validator passes in `round6-broker-auditor.receipt.json`. Reconciled seed rows and preservation are qualified by `round5-seed-retention.json`. These newer receipts supersede the older seed-parity-red sentence for the named seed and tests, not model namespace/ANN eligibility or provider/model-turn consumption.

**VERIFIED CURRENT:** `internal/perception/perception_jit_contract_test.go#TestPerceptionJIT_ProductionBridgeUsesCanonicalContract` (`internal/perception/perception_jit_contract_test.go:196`) captures the actual production transducer request with the real compiler and full embedded atom corpus. Firewall closure, invalid-contract fallback and campaign/conversation controls also pass in `artifact:.corpus-build/runs/all-features-20261002/round4-perception.receipt.json` (10 PASS events including subtests). This is focused component evidence, not a live-provider or fresh-binary witness. Shipped seed parity remains red; the July inventory below is historical, not newly reverified.

> Last verified: **2026-07-13**  
> Source of truth: `internal/perception/`

## Inventory summary

| Metric | Approx value |
|--------|--------------|
| Package root non-test `.go` | ~50 |
| Package root `*_test.go` | ~48 |
| Local `.mg` | 0 (consumes embedded core + policy) |
| Package README | `internal/perception/README.md` (operator notes; some defaults stale vs code) |
| Shared globals | `SharedTaxonomy`, `SharedSemanticClassifier` |

## Functional areas (status)

| Area | Hot files | Status |
|------|-----------|--------|
| LLM-first transduction | `understanding_adapter.go`, `transducer_llm.go` | Live, primary |
| Understanding schema and schema-capable client | `classification_schema.go` | Live; the one `LLMTransducer` reads the capability in `methodPlan` |
| Verb corpus / regex | `transducer.go` | Live dual path |
| Semantic vector classify | `semantic_classifier.go` | Live if embed engine boots |
| Taxonomy Mangle | `taxonomy.go`, `taxonomy_persistence.go` | Live SharedTaxonomy |
| Learning / sleep cycle | `learning.go`, `consolidation.go` | Live async worker |
| Client factory | `client_factory.go` | Live |
| Provider clients | `client_*.go` | Live |
| CLI engines | `claude_cli_client.go`, `codex_*.go` | Live |
| Tracing / metrics | `tracing_client.go`, `metrics.go` | Live |
| Transport pooling | `transport.go`, `scanner_pool.go` | Live |

## Exported / package-visible hotspots

### Construction

- `NewUnderstandingTransducer`, `NewLLMTransducer` (one transducer type; a thinking client selects the thinking methods inside `LLMTransducer.methodPlan`)
- `NewSemanticClassifier`, `NewSemanticClassifierFromConfig`, `InitSharedSemanticClassifier`
- `NewTaxonomyEngine`, package `init` → `SharedTaxonomy`
- `NewClientFromEnv`, `NewClientFromConfig`, `NewClassificationClientFromConfig`
- `NewWorkerClientFromUserConfig`, `NewPlannerClientFromUserConfig`, `NewImageClientFromUserConfig`
- `NewTracingLLMClient`, `NewClaudeCodeCLIClient`, `NewCodexExecClient`

### Kernel-facing

- `Intent.ToFact`, `FocusResolution.ToFact`
- `sanitizeFactArg`
- Semantic inject path inside `SemanticClassifier.Classify`
- `LLMTransducer.assertRoutingFacts` via `KernelAsserter`

### Types of record

- `Intent`, `Understanding`, `UnderstandingEnvelope`, `Routing`, `Signals`, `Scope`
- `SemanticMatch`, `SemanticConfig`, `CorpusEntry`
- `ProviderConfig`, provider configs, request/response DTOs
- `ReasoningTrace`, `LLMMetrics`
- `RateLimitError` (Claude CLI)

## Test surface (package)

| Kind | Examples |
|------|----------|
| Unit / factory | `client_factory_test.go`, `*_test.go` per client |
| Classifier / taxonomy | `semantic_classifier_test.go`, `taxonomy_test.go` |
| Transducer | `transducer_*_test.go`, `understanding_adapter_*_test.go` |
| Adversarial / break | `break_test.go` (JSON extract, injection, UTF-8, races) |
| Transient LLM | `understanding_adapter_transient_test.go` |
| Benchmarks | `benchmark_test.go` |
| Assault verb | `assault_verb_test.go` |
| Live (gated) | `*_live_test.go`, `xai_torture_test.go`, `zai_live_test.go` |

## Known behavioral realities (not bugs by default)

1. `ParseIntentWithContext` returns **nil error** with degraded Intent on LLM failure.  
2. Semantic path is **optional enhancement** when classifier/engine nil.  
3. Classification client may be **nil** → callers use main client.  
4. `validate()` on Understanding vocabulary is **not** on the success hot path (comments: dead work removed).  
5. Package README default models may lag factory code.
6. An explicit Meta `reasoning_effort` is validated at client construction and
   overrides unhinted/high-reasoning/balanced/high-speed contexts. The same root
   value reaches main + classification; worker/planner use their slot values.

## Verified repair receipt

`VERIFIED CURRENT` — `internal/perception/client_factory.go#NewClientFromConfig`
now returns an explicit error for a nil `ProviderConfig`; the previous unconditional
`config.Engine` dereference could panic during malformed boot wiring.
`internal/perception/client_factory_test.go#TestNewClientFromConfig_NilConfig`
proves the fail-closed contract. Focused test and the full
`go test -count=1 -timeout=240s ./internal/perception/...` gate passed on
2026-07-13.

## Line-count leaders

See [IMPLEMENTED_SPEC.md](IMPLEMENTED_SPEC.md) §3.2.

## How this sits in the monorepo

Heavy importers: `cmd/nerd/chat`, `cmd/nerd` commands, `internal/session`, e2e tests.  
Heavy callees: `config`, `core`, `embedding`, `logging`, `types`, `articulation` (aliases/schema), `store`, `mangle`, `sqlpragmas`.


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


## Accepted read-error accounting

Local candidate `567d7926565626a24082a7416d11e4144fb03abe` observes unreadable
HTTP 200 bodies before the compatible-chat retry continues. Known reports are
preserved, receipts become partial, and the next mission admission stops unknown
spend. The bounded transport/mission controls and complete offline checks pass;
see GAP-PERCEPTION-ACCEPTED-READ and IMPLEMENTED_SPEC.md for evidence and limits.
No broader provider, billing, permission or live-rung guarantee is claimed.

## Mission-owned dispatch refusal

`internal/perception/usage_track.go:14` is the shared interlock used at all 30
HTTP dispatch sites in perception, including retry/stream setup and provider
file/cache operations. It checks the optional mission attempt scope immediately
before entering the HTTP client and reports ambiguous mission transport loss
before the caller retries. Ordinary requests retain their previous HTTP and
retry behavior. Direct TypeSafe checks the same context contract before its own
client dispatch. `internal/perception/attempt_dispatch_test.go:21` uses a transport
that ignores cancellation to prove refusal before dispatch; the cross-provider
mission and ordinary retry controls live in
`internal/campaign/recurse_mission_attempt_stop_test.go:46`. This does not cover
pre-mission boot, independently owned tools or CLI-internal retries, and does
not establish a billing reservation or a general network sandbox.

### Classification and Responses evidence

The prompt builder bounds raw requests and optional classification fields.
Its history selection keeps a suffix of whole visible turns
(`internal/perception/transducer_llm.go:351`, `:483`). Classification reads
the final root and refuses duplicate decoded members. An invalid response
retires the latest debug understanding
(`internal/perception/classification_admission.go:40`, `:92`,
`internal/perception/understanding_adapter.go:770`). Taxonomy projection groups
witnesses by verb and stages durable reads before replacing classification
facts (`internal/perception/taxonomy.go:333`, `:441`).
