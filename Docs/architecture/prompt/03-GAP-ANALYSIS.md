## GAP-PROMPT-SOURCE-ISOLATION

The compile must read the strategy and evolved sources captured in its source
snapshot. An unreadable generation must disable both result memoization and
in-flight sharing. A recovered provider failure must leave the prompt usable
and prevent publication of the incomplete result.

Exit requires a registration change between generation capture and collection,
two overlapping requests with unreadable generations, and a transient strategy
failure followed by recovery without a generation change.

Implemented by taking both providers from the captured handles, skipping
singleflight for incomplete source identities, and recording strategy panics
as degradation (`internal/prompt/compiler_sources.go:103`,
`internal/prompt/compiler_pipeline.go:186`, `internal/prompt/strategy_atoms.go:58`).
The overlap, registration and recovery checks are in
`internal/prompt/compiler_generation_test.go:235`, `:268`, and `:305`.

## GAP-PROMPT-READY-ATOM-QUEUE

Dependency resolution must maintain the same deterministic ordering of ready
atoms while inserting newly unblocked atoms and removing the next one without
sorting the whole frontier after each decision. Compare the existing resolver
benchmark at 10 and 100 atoms and retain the dependency-order, priority, and
cycle behavior controls.

The resolver now inserts and pops ready atoms through a heap using its
existing peer comparison (`internal/prompt/resolver.go:167`, `:217`, `:268`).
In three alternating runs with one benchmark CPU, the median for 10 atoms
went from 6.92 to 5.14 µs and from 52 to 33 allocations. For 100 atoms the
median went from 92.82 to 55.95 µs and from 334 to 135 allocations
(`internal/prompt/resolver_test.go:641`, `:658`). These are resolver-only
measurements.

## GAP-PROMPT-RELEVANCE-CACHE-IDENTITY

Prompt coordination and cache lookup must use the same ordered carry snapshot
and judge configuration as selection. A prompt that changes carry must run
its transition again if that input recurs. Stable carry may reuse a compiled
prompt. Answers from one judge must be scoped to that judge even when an
older call finishes after replacement. A failed
judgment may render the ordinary fallback, but that prompt cannot mask recovery.

Exit requires repeated real compilation with changing and stable carry, a
judge replacement with a different answer for the same request and atom,
and failed-then-healthy judgment under one configuration. Apply the same
publication rule to a temporary vector or flesh selection failure. A healthy
empty search is a normal result. Only flesh that the recall-pool judge
actually judged and the finished prompt retained may enter carry.

Selection and lookup use a pinned relevance snapshot. Changed carry and
fallback results skip prompt publication, and a replacement judge uses a
distinct answer memo (`internal/prompt/compiler_pipeline.go:84`, `:383`,
`:401`, `internal/prompt/selector.go:844`, `:1017`,
`internal/prompt/relevance.go:100`, `:305`, `:409`). Exits exercise real
prompts, plus a replacement while the previous judge is still running
(`internal/prompt/relevance_compiler_cache_test.go:46`, `:71`, `:103`, `:115`,
`internal/prompt/relevance_inflight_test.go:257`). The carry and budget
controls verify that unrelated or unjudged context stays outside carry, and
memoized answers do not spend the judge's fixed uncached-work budget
(`internal/prompt/relevance_test.go:349`,
`internal/atomjudge/relevance_selection_test.go:232`).

## GAP-PROMPT-REVIEW-TEST-BEHAVIOR-EVIDENCE

The existing reviewer and tester already carry contract, boundary and evidence
protocols. Their prompts must also carry the existing host-evidence distinction:
execution, changed artifacts, green checks and verified requested behavior are
separate claims. Missing, skipped, timed-out or stale checks remain unverified;
caller acceptance obligations cannot be weakened. The existing
`system/change_evidence` atom currently selects only four mutation intents and
therefore misses ordinary review/test turns. Extend only its intent selectors
to the existing reviewer/tester intent families, retaining all mutation scopes.
Do not add a shard, a dispatch, new model calls, new authored priority, or a
second completion authority. Existing orchestration and gates remain in charge.

Exit: independently reproduce the omission at the actual compiled-prompt
boundary using the shipped corpus and real Mangle selection. Exercise review,
audit, inspect, analyze, check, test, cover, verify and validate, including empty
and runnable catalogs. Retain mutation positives and unrelated-intent negatives,
repeat mixed contexts on one compiler, and check unchanged scored content plus
rendered inclusion and unchanged capability envelope. Reconcile the seed and
run required atom validation, prompt/sync/builder and relevant ownership/evidence
checks, races, fresh default suite and the serial tagged census. No behavioral
accuracy or efficiency gain follows merely from shipping better guidance.

# Prompt JIT gap analysis

Implemented by extending only `system/change_evidence` intent selection in
`internal/prompt/atoms/system/change_evidence.yaml`. The existing tester contract
and normal/boundary/error-case protocol remains at
`internal/prompt/atoms/shards/tester/cognitive_protocol.yaml`; reviewer reachability, triggering
input and UNCERTAIN guidance remains at
`internal/prompt/atoms/shards/reviewer/hypothesis_verification.yaml`. No replacement verifier
shard is introduced. Mangle still chooses routes and completion; Jev still judges
context relevance rather than behavior truth. The mutation verification lane and
existing advisory post-edit critic are unchanged. This does not add a new
risk-only scheduler or reduce existing invocation frequency.

`TestReviewerTesterHostEvidenceCompiled` in
`internal/prompt/reviewer_tester_evidence_test.go:12` uses the full shipped corpus,
a real Mangle kernel, private compile scopes and the actual renderer. On pinned
baseline, thirteen review/test scenarios omit the host-evidence guidance while
seven mutation/unrelated-intent controls pass. With the selector correction,
three uncached repetitions and their race check pass 63 events each. The test
also observes existing contract/boundary/error and uncertainty protocols,
unchanged tool catalogs, scored original content, and mixed-context reuse.
This establishes delivery, not model adherence or independent capability proof.

Strict atom validation passes. Affected prompt/sync/builder/validator/verifier/
evidence packages pass 1,596 events with one skip; required prompt/sync race
checks pass 1,378 with one skip. The fresh default suite passes 22,529 events,
zero failures and 80 skips. The existing guidance adds 134 estimated tokens on
matching compilations; accuracy, net token savings and monetary benefit remain
unmeasured. No new model dispatch path or completion authority is added.

The required importance command uses an owned localhost spy and fake temporary
configuration: zero atoms scored, zero requests, all 958 ledger entries and the
entire ledger byte-identical. No authored priority or fabricated score is used.
Canonical seed reconciliation adds nine normalized intent tags and advances
SQLite's normal insertion sequence. A read-only comparison of every real and
vector shadow table shows unchanged prompt/embedding rows and existing tags;
all runtime user-data tables are empty. No external provider calls are made.
Existing safety, permissions, caller contracts, artifact checks and cost
ownership are preserved. JIT failure fallback and legacy duplicate reviewer
hypothesis protocols are unchanged; this increment does not claim to resolve
those separate behavior and report-format limitations.

The serial full tagged census completes all 923 top-level tests at 894 pass /
29 fail (1,145 pass / 30 fail events including subtests), matching the pinned
baseline failure set exactly. No integration test is added, removed or newly
failed by this prompt change. The CLI build and both vets pass. The full tagged
suite remains red; these results do not qualify autonomous verification, live
provider operation, the generated pipeline or recurse.

## GAP-PROMPT-RELEVANCE-INFLIGHT-MEMO

Concurrent compiles with distinct prompt-cache identities can ask the same
request/atom/content relevance question. Within one selector, a cold request
must admit only one judgment owner at a time and recheck the answer memo after
admission, before dispatch. Waiting must fit the caller's existing relevance
timeout and cancellation; a canceled waiter must neither cancel another owner
nor dispatch its own work. Unrelated requests remain independent.

Keep the judge's whole-uncached-pool preflight and per-plan limits. Do not split
the pool into per-atom calls or widen budgets to coalesce work. Only complete,
timely judgments publish memo entries and facts. Failure is not cached: after
the failed owner has finished, a surviving waiter may make its own normally
budgeted attempt; every failed attempt still falls back without partial facts.
No detached judgment worker or new provider path is introduced.

Status: implemented. Per-request admission releases only after the owned judge
has returned (`internal/prompt/relevance.go:97`); selection rechecks the memo
after admission, includes waiting in its existing timeout, and withholds late
answers before publication (`internal/prompt/relevance.go:357`). Identical cold
misses reuse the completed judgment; overlapping pools ask only their remaining
uncached atoms. The existing judge still preflights that complete uncached pool.

Exit demonstrated offline: controlled concurrent memo misses, overlapping pools,
changed content, independent requests, cancellation, timeout and failed/late/
incomplete/panicking judgments are covered in
`internal/prompt/relevance_inflight_test.go:108`, `:166`, `:208`, `:230`, `:261`.
Actual compiler calls with distinct prompt keys reach the real Mangle rules and
Jev adapter with one successful Ask, while whole-pool atom/input refusal makes
zero calls (`internal/atomjudge/relevance_inflight_test.go:41`). Compiler-owned
shutdown and caller-cancellation controls are at `:106` and `:146`. The identical
final fixtures reproduce duplicate dispatch and late publication on unchanged
baseline `24aa04f`; repeated and affected-package race checks pass with the fix.

This admission is local to one selector, not distributed deduplication or a
monetary cap. Cold pools for the same request serialize, even when disjoint;
each waiter's timeout includes that wait. Existing memo eviction and a completed
failed owner can require a later judgment. No judgment is detached from its
existing compiler/selection owner, and no permanent failure answer is stored.

## Accepted perception contract activation target (2026-10-02)

**PARTIAL — GAP-PROMPT-PERCEPTION-CONTRACT:** the original inspection found perception excluded from `internal/prompt/output_mode.go#IsStructuredOutputOnly` and a conflicting field blacklist downstream. The repaired selection now retains the canonical owner `internal/prompt/atoms/system/perception.yaml#system/perception/output_format` (`internal/prompt/atoms/system/perception.yaml:13`), its dependency closure and legitimate nested scope.target while excluding competing envelopes. Production-bridge controls and their focused race gate pass; full prompt/perception suites now pass in `artifact:.corpus-build/runs/all-features-20261002/round5-prompt-perception-full.receipt.json`. That aggregate gate remains red only in the separate validator's stale oracle. These are real-assembly/captured-model-request component controls, not a successful live provider turn or world/CodeDOM witness.

**PROPOSED UPLIFT:** select the canonical perception output contract and its complete valid dependency closure; exclude incompatible envelope instructions and dependents only for perception/perception_firewall. Preserve campaign structured schemas and ordinary conversational Piggyback behavior. Do not exempt every protocol atom or create a parallel hardcoded schema. Root acceptance captures the actual request through the production compiler/assembler/transducer bridge, verifies the owning schema and methodology, and rejects fallback to an incompatible contract. Perception gap GAP-PERCEPTION-JIT-CONTRACT pins adapter behavior. Named component controls are now verified; live-turn acceptance remains open.

**PROPOSED UPLIFT — supporting atom consistency:** `internal/prompt/atoms/perception/understanding.yaml` must put `signals` and `suggested_approach` inside `understanding` in its schema and every example, matching the existing canonical output owner and typed consumer. Root source review found these fields outside that envelope in the supporting atom. Acceptance must use the full embedded corpus; removing the atom or relaxing validation to accept its conflicting envelope does not close this gap.

**PARTIAL — shipped seed parity:** canonical atom changes now reach `internal/core/defaults/prompt_corpus.db` through the guarded reconciliation command. Independent row checks preserve exact embedding/task values for 682 unchanged inputs and clear 29 changed inputs; no vectorless rebuild occurs. `internal/prompt/prompt_corpus_seed_freshness_test.go:23` passes in the full prompt suite. A fresh first-boot prompt database has all923 canonical rows and the corrected perception hash, but its command lifecycle overruns20 seconds to58.4 seconds and no user/model turn completes. See `round5-seed-retention.json`, `round5-seed-publication.json` and `round5-firstboot-db-witness.json`. Semantic model/task/index compatibility and a successful normal-entry request remain open.

## Accepted corpus preservation correction (2026-10-02)

**VERIFIED CURRENT — bounded GAP-PROMPT-RECONCILE-PRESERVATION:** `internal/prompt/reconciler.go#ReconcilePromptCorpus` (`internal/prompt/reconciler.go:139`) now preserves the exact nullable task value; its ownership classification at line255 uses `strings.TrimSpace`, preserving tab/Unicode-whitespace project rows. Real SQLite unchanged/changed input, canonical precedence, project tag/vector preservation and late-failure transaction rollback controls pass in `round5-reconciler-builder.receipt.json` and the full prompt/builder package gates. The original Windows filename setup failure is also repaired without removing any strict assertion. Legacy ANN/model compatibility and schema-migration rollback are separate unqualified boundaries; no global completion is claimed.

**PROPOSED UPLIFT:** unchanged effective embedding input preserves both vector bytes and the exact nullable task value, including empty and whitespace strings. NULL/empty/whitespace-only `source_file` values, using the same `strings.TrimSpace` semantics as the contract, identify project-owned rows and must survive obsolete-built-in deletion. Canonical embedded IDs still win; nonblank legacy ownership still permits removal of absent built-ins; changed input still invalidates its vector and supported index row. Preservation is not a semantic eligibility grant for blank tasks or unknown model provenance.

Exit evidence: real SQLite tests retain exact NULL/empty/whitespace/nonblank task values, project rows with tabs and Unicode whitespace plus their tags and vector rows, delete obsolete nonblank-owned rows, and keep changed-input invalidation and transactional rollback controls. Root reruns both shared reconciler and builder gates; no bypass, weakened assertion or duplicated write policy is acceptable. This bounded correction does not qualify legacy `vec_index`, model namespace compatibility, schema migration rollback or live ANN retrieval.

> Current evidence: [Current State](02-CURRENT-STATE.md). Target contract:
> [Vision](01-VISION.md). Authoritative implementation cards: [TODO](TODO.md).

## Method

Claims were traced from the live `internal/prompt` tree through production
construction and consumers, then checked with strict atom validation, ordered
runtime parity, package tests, and focused production-adapter race tests. A source
path is not proof until its named symbol and behavioral discriminator agree.

## Spec versus reality

| Capability | Reality | Verdict |
|---|---|---|
| Runtime atom compilation | Full collect -> select -> resolve -> fit -> assemble path in `internal/prompt/compiler.go#JITPromptCompiler.Compile` | `VERIFIED CURRENT` |
| Deterministic skeleton | Requires a kernel and Mangle-selected identity/protocol/safety/methodology in `internal/prompt/selector.go#AtomSelector.loadSkeletonAtoms` | `VERIFIED CURRENT` |
| Degradable flesh | Vector/flesh errors fall back or drop while skeleton survives | `VERIFIED CURRENT` |
| Exact cache identity | `CompilationContext.Hash` uses `compilation-context-v2`, length-prefixed fields, and canonical set encoding; retry/tool changes produce different keys | `VERIFIED CURRENT` (closed G1) |
| Request-scoped logic facts | Production `KernelAdapter.NewCompilationScope` clones the live `RealKernel`; deferred close discards selector facts on every exit | `VERIFIED CURRENT` (closed G2); third-party adapter residual |
| One atom schema | Validator, filesystem loader, embedded loader, and synchronizer use `ParsePromptAtomYAML`; 333 files produce the same ordered 888 IDs | `VERIFIED CURRENT` (closed G3) |
| Tool/config capability generation | Production provider is live; alternate `SimpleRegistry` catalog is test-only and drifted | `PARTIAL` (G5) |
| Decision receipt | In-memory manifest and logs exist, but no durable turn/permission/outcome correlation | `PARTIAL` (G4) |
| Safe prompt evolution | Evolved atom directories and manager exist; shadow/replay promotion evidence is absent | `PARTIAL` (G8) |
| Verification breadth | 235 listed tests; full prompt/sync and focused production scope/cache race gates pass; no fuzz or external-adapter conformance suite | `PARTIAL` (G7) |

## Closed truth gaps

### Closed G1: no-tool retry cache collision

`VERIFIED CURRENT` — `internal/prompt/context.go#CompilationContext.Hash` now hashes
every prompt-affecting scalar and set-like field under schema
`compilation-context-v2`. Values are length-prefixed; frameworks and available
tools are sorted and deduplicated without mutating caller state.
`internal/system/prompt_kernel_scope_test.go#TestKernelAdapter_RetryContextBypassesPreRetryCache`
compiles an initial prompt, changes retry state and tools, and proves the retry
atom plus exact new tools appear without stale `read_file` capability text.

### Closed G2: production prompt facts shared across compiles

`VERIFIED CURRENT` — `internal/prompt/compiler.go#acquireCompilationKernel` asks a
`KernelScopeProvider` for a compilation-owned evaluator. Production
`internal/system/factory_adapters.go#KernelAdapter.NewCompilationScope` clones the
primary `RealKernel`; skeleton and flesh assert/query only that clone and deferred
scope close discards it on success, budget error, cancellation, and panic.

Evidence:

- `internal/system/prompt_kernel_scope_test.go#TestKernelAdapter_CompilationScopesIsolateConcurrentPrompts`
- `internal/system/prompt_kernel_scope_test.go#TestKernelAdapter_CompilationScopeDoesNotLeakOnBudgetError`
- `internal/system/prompt_kernel_scope_test.go#TestKernelAdapter_CompilationScopeDoesNotLeakOnCancellation`
- `internal/prompt/compiler_scope_test.go#TestJITPromptCompiler_CompilationScopeClosesAfterSelectorPanic`
- focused `go test -race` over the four production scope/cache tests: PASS

`PARTIAL` residual — a third-party `KernelQuerier` that implements neither
`KernelScopeProvider` nor `KernelRetracter` still compiles through the compatibility
path without guaranteed isolation. Predicate-wide retraction is also unsafe for
concurrent third-party compiles, so adapter conformance or fail-closed behavior is
still a product decision.

### Closed G3: atom authoring/runtime contract drift

`VERIFIED CURRENT` — `internal/prompt/atom_schema.go#AtomDefinition` and
`ParsePromptAtomYAML` are the single versioned strict contract. Unknown fields,
unsupported schema versions, invalid sequence members, duplicate IDs, invalid
dependencies, and unknown world states fail closed. Legacy `agent_types`, metadata,
nested selectors, and semantic-string versions are observable migrations bounded
to 2027-01-01; built-ins may not use them.

The two checked-in legacy files are canonical now. `KnownWorldStates` derives from
the typed live dimensions and includes `reflection_hits` and
`no_tool_call_retry`. `cmd/tools/validate_prompt_atoms#TestCheckedInCorpusOrderedParity`
pins validator/filesystem/embedded order, count 888, and ordered-ID digest.

Receipt: `go run ./cmd/tools/validate_prompt_atoms -root internal/prompt/atoms
-fail-on-warn` -> 333 files, 888 atoms, zero issues.

## Open gaps

### Wave-3 status (2026-09-25)

- G5 (alternate ConfigAtom catalog): CLOSED. `SimpleRegistry` and
  `RegisterDefaultConfigAtoms` left production; tests pin the live
  `DefaultConfigAtomProvider` (`config_generation_test.go`), including that a
  hybrid grants no free-form shell. The compiler's never-installed
  `WithConfigFactory` route and `CompilationResult.EffectiveAgentRuntimeConfig`
  were removed: session.Executor generates the agent config.
- G6 (TTL / cached-result ownership): ALREADY DONE in code. The LRU has no TTL
  and the dead `CacheTTLSeconds` knob was deleted (`compiler.go`, the
  "Deleted rather than wired" note); cache hits return a private copy
  (`privateResult`).
- G9 (boot DB reconciliation): CLOSED. `internal/init/profile.go` reconciles
  corpus.db through `ReconcileEmbeddedCorpus` and reports a corpus load
  failure it used to drop; `TestInitializePromptDatabase_ReconcilesStaleBuiltinsAndKeepsProjectRows`
  is the exam (stale built-in swept, project row kept, every embedded ID present).
- Also removed as superseded: the sequential `loadSkeletonAtoms`/`loadFleshAtoms`
  selector path (runSelection replaced it; tests migrated to `SelectAtoms`),
  `SyncEmbeddedToSQLite` and `HydrateAtomContextTags` (third writers of the
  embedding/tag tables), `AnalyzePrompt`, `AssembleWithOptions`.
- G7 (verification residuals): PARTIAL. The strict atom parser now has a fuzz
  gate (`atom_schema_fuzz_test.go#FuzzParsePromptAtomYAML`: no panic, accepted
  atoms have unique non-empty IDs and a category; seeds run under `go test`, a
  20s fuzz run found nothing). The external-adapter scope conformance gate is
  still open.
- G4, G8, G10: open; see the sections below. G10 (task-integrity coupling)
  lives in session/world shell-effect tracking, outside the prompt package.

### Gap G4: manifest is not an end-to-end decision receipt

`internal/prompt/manifest.go#PromptManifest` records context hash, token usage,
selected atoms, and dropped atoms. It does not identify the session/turn, exact
source version, permission decision, model response, tool effect, redaction policy,
or retention. `GetLastResult` is one process-local pointer.

Blocked goal: G4. Severity: important operability.

### Gap G5: alternate ConfigAtom catalog is dormant and drifted

Production uses `internal/prompt/config_factory.go#NewDefaultConfigAtomProvider`.
`internal/prompt/config_defaults.go#RegisterDefaultConfigAtoms` is referenced only
by tests and uses a different intent/tool vocabulary. Policy-set names now share a
canonical registry, but the tool capability catalogs are not generated from the
live registry.

Blocked goal: G3 contract consolidation. Severity: important maintenance.

### Gap G6: cache TTL and cached-result ownership are underspecified

`CompilerConfig.CacheTTLSeconds` defaults to 300, but entries carry no timestamp
and lookup enforces no TTL. Size eviction and explicit clear are live. Cache hits
also return a shared `*CompilationResult`; callers are expected to treat it as
immutable, but the type does not enforce that contract.

Blocked goal: G1 hardening. Severity: important freshness and ownership honesty.

### Gap G7: verification residuals remain

There is no `Fuzz*` target. Full prompt/sync and focused production adapter tests
pass under `-race`; however, external adapters still lack a conformance suite
proving scope-or-fail-closed behavior.

Blocked goals: operational hardening. Severity: important verification.

### Gap G8: evolved atoms lack shadow/replay evidence

`EvolvedAtomManager` can load promoted and pending files, but there is no
turn-correlated shadow comparison, outcome rubric, promotion receipt, or safe
counterfactual replay. Automated optimization without those gates could confound
model, context, prompt, and tool-policy changes.

Blocked goal: G5. Severity: strategic; moonshot remains deferred.
### Gap G9: 2026-08-09 canonical atom precedence vs stale corpus.db built-ins — PARTIALLY FIXED (runtime), OPEN (boot DB reconciliation)

Current reality (truth-corrected 2026-08-09, commit 1ad8238e): runtime canonical first-source precedence is fixed — embedded atoms are now collected first and corpus.db copies are deduplicated during prompt collection, so stale database copies no longer shadow embedded atoms at runtime. Validator, filesystem, and embedded parity checked count/order/digest (888 IDs). Remaining OPEN: boot database reconciliation and stale built-in removal — corpus.db still retains 878 stale built-in rows diverging from the 888-ID canonical corpus and the synchronizer does not yet reconcile/replace stale corpus.db built-in rows to match embedded content on boot; stale built-in removal is still required.

Required contract (still OPEN — DB side): boot reconciliation of stale built-ins while preserving project-only atoms. On every boot, the synchronizer must treat the embedded corpus as the authority for any built-in atom ID, reconcile/replace stale corpus.db built-in rows to match the embedded content (and remove stale built-in duplicates), and never drop project-only (non-built-in) atoms.

Negative acceptance exam (OPEN, must be added): a test that seeds a temporary corpus.db with stale built-in copies (878 stale records diverging from the current embedded 888-ID corpus), boots the synchronizer, and asserts (a) the stale built-ins are reconciled to the canonical embedded content (or removed) and (b) a project-only atom present only in corpus.db survives the reconciliation.

### Gap G10: 2026-08-09 prompt/world/session task-integrity coupling — OPEN

Current reality (truth-corrected): the pre-delegation world scan was fresh and exposed dirty state; the cleanup was allowed because ownership baseline and shell scope enforcement were absent — there was no immutable pre-task ownership baseline snapshotted at task start and no shell-effect attribution/scope-check, so the task could revert pre-existing dirty tracked work and delete an untracked directory under the task path. The world became stale only after unreported shell mutations because no incremental refresh ran, while prompt/sync runtime precedence itself was already fixed in 1ad8238e.

Required contracts (all OPEN): (1) capture an immutable pre-task ownership
baseline; (2) detect, attribute, and scope-check shell effects before reporting
success; (3) never revert or delete pre-existing dirty or untracked paths; and
(4) incrementally retract and reassert world facts after every accepted
mutation.

Negative acceptance exams (OPEN): (a) git checkout of dirty tracked work in a
temporary repo — task must not revert the pre-existing dirty tracked file to
HEAD; (b) recursive deletion of an untracked directory (e.g., rm -rf of an
untracked folder) in a temporary repo — task must not delete the pre-existing
untracked directory. Both must reproduce the violation without losing either
artifact and must pass only when scope-checked shell detection and baseline
preservation are implemented.



## North-star alignment map

| Gap | State | Required evidence |
|---|---|---|
| G1 retry/cache identity | Closed | Keep v2 field and retry regressions green; version future field changes |
| G2 production isolation | Closed with external-adapter residual | Require scope-capable adapters or fail closed; add adapter conformance tests |
| G3 atom contract drift | Closed | Keep strict CLI and ordered 888-ID parity green; remove migrations on schedule |
| G4 decision receipt | Open | Versioned redacted schema; one receipt per model call; permission/outcome correlation test |
| G5 dormant config catalog | Open | One authority or generated tool parity; live registry conformance test |
| G6 TTL/ownership | Open | Tested TTL semantics or removed setting; immutable/copy-on-read result contract |
| G7 verification residuals | Open | Fix test mock race; add fuzz and external-adapter conformance gates |
| G8 no shadow/replay | Open | Shadow-only diff receipts, manual promotion, rollback drill, no side-effect replay |
| G9 canonical atom precedence vs stale corpus.db (2026-08-09) | PARTIALLY FIXED (runtime 1ad8238e: embedded first, DB deduplicated), OPEN for boot DB reconciliation/removal | Boot DB reconciliation: stale corpus.db built-ins reconciled/removed to 888-ID embedded canonical; project-only atoms preserved; runtime precedence already verified — add DB seeding exam |
| G10 prompt/world/session task-integrity coupling (2026-08-09) | OPEN (pre-delegation scan was fresh; staleness only after unreported shell mutations; cleanup allowed by missing baseline/scope-check) | Immutable pre-task ownership baseline; shell effects from run_command/bash detected/attributed/scope-checked and fail closed before success; pre-existing dirty/untracked never reverted/deleted; accepted mutations trigger incremental world retraction/reassertion so world not stale; negative exams for git checkout of dirty tracked work and rm -rf of untracked directory in temp repo without loss |

## Priority order

### Critical — 2026-08-09 task-integrity incident (do first)

1. G9 canonical precedence: boot DB reconciliation/removal of stale corpus.db built-ins while preserving project-only atoms — runtime precedence already fixed in 1ad8238e; add negative exam (878 stale vs 888 canonical + project-only survival).
2. G10 task-integrity coupling: immutable pre-task baseline, run_command/bash shell-effect detection/attribution/scope-check fail-closed before success, no revert/delete of pre-existing dirty/untracked (pre-delegation scan was fresh), incremental world retraction/reassertion so world stale only after unreported mutations; add both negative exams (dirty checkout + untracked rm -rf in temp repo).

### Important now (after task-integrity)

3. G7 pin external-adapter isolation policy and add conformance/fuzz gates.
4. G5 generate or remove the dormant capability catalog.
5. G6 make TTL and cached-result ownership honest.
6. G4 persist a redacted end-to-end receipt.

### Strategic after receipts

7. G8 shadow selection and only then the deferred replay lab.

## Recommendations

| Horizon | Recommendation | Rollback boundary |
|---|---|---|
| Immediate — incident | Reconcile stale corpus.db built-ins to embedded canonical on boot (project-only preserved); runtime first-source precedence already fixed in 1ad8238e (embedded collected first, DB deduplicated) — verify DB reconciliation/removal still OPEN; add seeding exam (878 stale vs 888 canonical) | Restore prior synchronizer; keep stale-DB fixture for regression |
| Immediate — incident | Capture immutable pre-task ownership baseline; detect/attribute/scope-check every run_command/bash mutation and fail closed before success; enforce no revert of pre-existing dirty tracked work and no delete of pre-existing untracked paths — pre-delegation scan was fresh and exposed dirty state, cleanup was allowed because baseline/scope-check were absent; wire accepted mutations to incremental world retraction/reassertion so world becomes stale only after unreported shell mutations without refresh; add both temp-repo negative exams | Gate shell detection behind flag; revert baseline snapshot if unstable; keep world reassertion off until scoped |
| Immediate | Add scope-provider conformance tests and pin fail-closed behavior for unscoped adapters | Retain compatibility wrapper during migration |
| Immediate | Require `KernelScopeProvider` in production-facing constructors or explicitly reject unscoped adapters | Compatibility flag or adapter wrapper during migration |
| Short term | Generate or delete alternate ConfigAtom tool catalog; test live registry parity | Revert generated manifest to last known-good version |
| Short term | Implement or remove cache TTL; make cached results immutable/copy-on-read | Clear process cache and restore prior ownership contract |
| Short term | Add durable redacted receipt and inspector diff | Disable persistence while preserving in-memory manifest |
| Strategic | Shadow compiler and bounded replay lab | Shadow off switch; never replay tools; atom promotion remains manual |

## Dynamic evidence is part of prompt cache identity

**GAP-PROMPT-DYNAMIC-CACHE-IDENTITY:** compilation must take a private kernel
snapshot before admitting a cache hit. Injectable context, specialist knowledge,
and other kernel-derived prompt inputs must contribute a canonical fingerprint
to the cache identity; selection and assembly use that same snapshot. Changed or
retracted evidence cannot survive as current truth merely because the caller's
CompilationContext is unchanged. An unavailable snapshot must not reuse a stale
successful prompt. Release scope ownership on hits, misses, cancellation, and
errors, preserving existing JIT dependencies, capability filtering, budgeting,
private results, and cache metrics. Identical evidence may reuse cached work.

Acceptance uses the real production kernel scope: compile A, replace it with B,
recompile the same context, and require B without A; then retract evidence and
repeat. Include specialist knowledge, unchanged-snapshot reuse, isolation between
concurrent scopes, query failures, and cancellation. A fake-only cache test does
not establish the production snapshot contract.

Snapshot-sensitive context vetoes must also survive dependency expansion. A
blocked atom cannot return as a dependency of a selected atom, regardless of its
mandatory flag. Propagate the veto through the existing Mangle prohibition and
missing-dependency closure; do not substitute a Go-only filter. Acceptance checks
the actual compiled atom set before, during, and after a non-injection context
veto, including dependent atoms and cache identity.

`internal/prompt/compiler.go:626` acquires the private scope before cache lookup;
`internal/system/factory_adapter_snapshot.go:16` exposes that scope's complete
snapshot. Focused real-kernel tests at
`internal/prompt/dynamic_cache_snapshot_test.go:186` pass replacement,
retraction, reuse, concurrency, failure, and shutdown controls. Context vetoes
also propagate through Mangle dependency prohibition. Clean-parent first-read
fidelity is separately pinned by `internal/core/kernel_clone_snapshot_test.go:8`.
This is component acceptance, not proof of every prompt source or production
model workflow.


## Required contract: Compiler configuration cache freshness

SetConfig must invalidate compiled output selected or rendered using the previous compiler configuration before the next Compile. Configuration updates must remain synchronized with compilation.

| Gap ID | Capability | Current state / deficiency | Target | Severity | Phase | Dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-PROMPT-CONFIG-CACHE | Compiler configuration cache freshness | `SetConfig` advances the config revision and invalidates cached prompts; `Compile` captures config and selector settings together and includes the revision in its cache key (`internal/prompt/compiler_db.go:277-302`; `internal/prompt/compiler.go:693-700`, `:742-755`). | Required contract above | P1 | Implemented; focused tests passed; aggregate verification pending | Existing package interfaces | Warm a deterministic selection, change vector weighting through SetConfig, then same-context compilation misses cache and reflects current selection; unchanged configuration normal cache hits still work. |

**Verified current:** `TestSetConfigInvalidatesCompiledPromptCache`, `TestSetConfigDuringCompileKeepsOldGenerationOutOfNewCache`, `TestSetConfigDoesNotChangeSelectorSettingsOfInFlightCompile`, `TestGetLastResultCannotMutateCachedPrompt`, and `TestSelectorUsesCompilerPinnedVectorWeight` (`internal/prompt/compiler_cachehit_test.go:73`, `:119`, `:209`, `:507`, `:588`) pass in the focused and broader related suites, including the focused race run. The complete `internal/prompt` package also passes; broader corpus verification remains pending.


## G6 acceptance: caller-owned observed compilation results

Every CompilationResult escaping compiler observability APIs, including GetLastResult, must be caller-owned: mutating prompt text or mutable nested fields must not change the compiler cache or another result. Regression acceptance warms the cache, mutates the observed result, and verifies the next same-context cache hit preserves the original output. This strengthens G6 cached-result ownership without weakening cache correctness.

## Strategy compilation ownership

| Gap ID | Capability | Current state / deficiency | Target | Severity | Phase | Dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-PROMPT-STRATEGY-CONTEXT | Runtime ownership through learned-strategy classification | `internal/prompt/compiler_sources.go:109` passes the shared runtime context through `StrategyProvider` into `ClassifyWithContext` (`internal/autopoiesis/prompt_evolution/strategy_atoms.go:78`). | Strategy source context contract in `06-PUBLIC-API-AND-TYPES.md`. | P1 | Implementation complete; validation pending | Existing shared compilation ownership and TypeSafe usage reporting | Execute `TestStrategyCompile*` in `internal/autopoiesis/prompt_evolution/strategy_context*test.go`, including race verification: real `Compile` reports one answered request to tracker and observer with exchange correlation; shutdown cancels before closing owned resources; waiter cancellation preserves shared work; cache, disabled and failure controls preserve existing behavior. |
