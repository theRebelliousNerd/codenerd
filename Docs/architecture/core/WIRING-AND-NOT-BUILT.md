# core: wiring and what is NOT built

## GAP-CORE-REPEATED-QUERY-VARIABLE

Query, QueryCallback, and TraceQuery must enforce equality for repeated
named variables on typed store and external rows. Verify a diagonal relation
with a same-spelling Name/String distractor, separate anonymous underscores,
and the leading question mark query syntax.

Implemented in `internal/core/kernel_query.go:294`. The stored, live provider
and Cortex ownership witnesses are `internal/core/trace_classification_test.go:169`,
`internal/core/query_differential_test.go:284`, and
`internal/core/cortex_kernel_inspect_test.go:97`.

## GAP-CORE-RECORDED-TRACE

The production trace must replace first-argument and predicate-wide premise
matching with recorded support for each exact result atom. Exit requires a
multi-column join with irrelevant same-prefix rows and an alternate rule that
did not fire, a mixed base/derived predicate, and a staged write that cannot
change the premises of a query reading the previous fixpoint.

Implemented through `RealKernel.TraceQuery` (`internal/core/trace.go:18`) and
its Cortex entry point (`internal/core/cortex_kernel_inspect.go:21`).
`internal/core/trace_classification_test.go:52` exercises the competing rule and
same-prefix join rows. The typed mixed predicate, staged write, zero-arity rule
and live provider cases are in the same test file. The Explain epoch regression
is at `internal/core/kernel_proof_slice_test.go:228`. Both Explain entry points
use typed witness verification from `internal/mangle/proof_identity.go:22`.
The collision and alternative-proof witnesses are in
`internal/core/kernel_proof_slice_test.go:244`.

Raw and bounded explanations require one ground atom
(`internal/core/kernel_provenance.go:100`). Replay refuses a dependency on
live external input (`internal/core/kernel_proof_slice.go:113`).
The malformed goal and stale-provider regressions are in
`internal/core/kernel_proof_slice_test.go:288` and
`internal/core/kernel_proof_slice_test.go:301`.

## GAP-CORE-EDB-ALIAS-SUPPORT

| Capability | Current state | Target state | Severity | Phase | Blocking dependencies | Exit criteria |
|---|---|---|---|---|---|---|
| Preserve distinct atoms with retained support during batched retraction | The extensional delta records each removed atom by Mangle equality and restores it when a retained EDB row supports it (`internal/core/kernel_edb_delta.go:152`, `:162`). Both DRed and cone evaluation call this path (`internal/core/kernel_eval_dred.go:504`, `internal/core/kernel_cone_store.go:39`). | Incremental evaluation and retained support in `Docs/architecture/core/INTERNALS.md`. | P1 | Closed, focused verification passed | Existing incremental evaluator and Mangle atom equality | `TestDRedBatchRetractionPreservesDistinctAliasSupport` verifies both typed derived rows survive a single DRed evaluation and agree with a full fixpoint (`internal/core/kernel_eval_dred_adversarial_test.go:488`). |

## GAP-CORE-DELEGATION-EVIDENCE-AUTHORITY

Delegation evidence currency, attempt acceptance, judge-round decisions and
rubric ownership are host measurements or Mangle conclusions. Models may not
supply those heads through either control packets or learned programs. Keep the
shared `hostWitnessPredicates` protection complete for the delegation-judgment
schema, before any caller allowlist or prefix can apply. Preserve trusted host
assertions, ordinary observations and legitimate narrowing learning.

Exit: reproduce any admitted forged conclusion through the real public filter
and the production learned-rule loader, then observe its actual Mangle effect.
Use correct declared arities, test default and permissive/prefix/exact policies,
reject before persistence and cover boot-time healing. Preserve current pass,
unknown, superseded, insufficient-evidence and grounded-defect controls plus
unrelated observations and narrowing rules. Add no risk policy that lets model
relevance or confidence grant verification. No provider calls are required.
Distinguish a permissive-filter contract defect from exposure in the default
session allowlist; inspect the shared learned-rule entry separately.


The current shared hard block now includes the thirteen omitted heads. A
read-only source audit restores the entire old production file after removing
only that additive block: every existing protection remains. The same set feeds
`learnedHostOnlyHeads`, so hot-load validation and boot healing use it too.

`internal/core/delegation_evidence_authority_test.go` pins all nineteen declared
judgment-family heads to correct-arity examples. The default observation policy
already refuses them; permissive, prefix and exact policies on pinned baseline
admit thirteen. More seriously, the production learned-rule loader persists a
rule that changes an actual `/unverified` attempt from `/escalate` to `/accept`.
A second admitted rule changes exhausted evidence rounds from `/unverifiable`
to `/acquire_evidence`; boot also reloads the acceptance rule. These are local
real-kernel, persistence and boot witnesses, not live model exploitation.

The fix refuses both rules before persistence and keeps their prior derived
moves. Boot comments out the authority rule while retaining and executing a
legitimate narrowing rule. Trusted host current-pass, unknown, superseded,
insufficient-evidence and grounded-defect dispositions remain valid; ordinary
observations still pass. The exact baseline controls yield ten pass / seventeen
fail events, while the fixed controls pass all 27. Three uncached repetitions
pass 81; affected suites pass 4,144 with five skips; relevant repeated races pass
429. The fresh default suite passes 22,556 events with zero failures and 80 skips.
No Mangle policy, threshold, new judge call, risk-only scheduler or completion
authority is introduced. Other 1,527 production Go files and all 212 logic files
remain byte-identical. A separate source-derived repair-validation entry that
uses `HotLoadRule` still requires its own offline investigation; this fix does
not establish all-ingress safety, autonomous verification or recurse readiness.

The final serial tagged census completes all 923 top-level tests at 894 pass /
29 fail (1,145 pass / 30 fail events), exactly the pinned baseline failure set.
No integration cases are added, removed or newly failed. The CLI build and both
vets pass. No model/provider mission or deployment was run. The separate repair
entry remains an unconfirmed follow-up, not an additional completed fix.

## Accepted prompt-seed synchronization obligation (2026-10-02)

**PARTIAL:** `internal/core/defaults/prompt_corpus.db` is the canonical prompt corpus's shipped first-boot consumable. GAP-PROMPT-PERCEPTION-CONTRACT cannot close with corrected YAML and stale seed content. Root reconciliation now preserves 682 exact unchanged-input vector/task values and invalidates 29 changed-input vectors, rather than discarding all vectors (`artifact:.corpus-build/runs/all-features-20261002/round5-seed-retention.json`). `round5-seed-publication.json` records generated-asset publication and a preserved backup; no Git publication occurred. The seed freshness test (`internal/prompt/prompt_corpus_seed_freshness_test.go:23`) and full prompt/perception/sync/builder suites pass in `round5-prompt-perception-full.receipt.json`; that combined gate remains red only in the validator's stale 917-ID oracle. A fresh sqlite_vec binary creates a 923-row first-boot prompt database with the corrected perception hash (`round5-firstboot-db-witness.json`), but its 20-second idle deadline exits after 58.4 seconds (`round5-firstboot-idle.receipt.json`). This proves seed synchronization, not successful boot lifecycle, a completed model turn, world/CodeDOM consumption or semantic namespace/ANN compatibility. No schema/policy, active user database or protected-file edits are authorized here.

Re-verified 2026-09-25 (lane A build-out) against the working tree; first
written 2026-09-21 against `3463477` from `kernel_facts.go`, `kernel_eval.go`,
`kernel_provenance.go`, `kernel_validation.go`, `kernel_sysfacts.go`,
`virtual_store.go`, `virtual_store_routing.go`, and the boot-guard audit in
`Docs/journeys/01-docs-audit.md`. Each item of the 2026-09-21 list is kept
below with what the code does today.

## Wired and reachable

- Action routing evaluates the boot guard first
  (`virtual_store_routing.go:41-47`), then Dreamer simulation, constitution,
  allowlists, and validators. Default is deny: nothing routes until policy
  derives `permitted`.
- **Two boot guards, and the router's names itself.** `VirtualStore`'s guard
  (`DisableBootGuard` / `IsBootGuardActive`, `virtual_store.go:395-408`)
  refuses with `boot guard active: action routing blocked until first user
  interaction` (`virtual_store_routing.go:46`), so a denied route does say
  which gate denied it. Every cortex host releases it at boot
  (`internal/system/factory.go:1420`), and the one-shot CLI paths release it
  again explicitly. The sibling `ExecutivePolicyShard` guard is released only
  by chat, on the first input (`cmd/nerd/chat/process.go:135`, via
  `ShardManager.DisableExecutiveBootGuard`). Outside chat it stays engaged and
  the executive suppresses the actions it derives
  (`internal/shards/system/executive.go:583-585`, debug log); those hosts query
  and route `next_action` themselves (`cmd/nerd/cmd_instruction.go`), so the
  executive is passive there rather than silently broken.
- The fact path is one chain: `Assert` validates (`ValidateFact`),
  canonicalizes (`canonFact`), dedups (`addFactIfNewLockedErr`), and every atom
  that reaches the store passes Decl-directed coercion
  (`coerceAtomToDeclLocked`, `kernel_fact_decl.go:46`); `rebuildProgram` then
  `evaluate` derive consequences; `Query` reads them back.
- **Numbers are coerced at the source boundary, not by convention.** An
  integral float in a `/number` slot is narrowed to `int64`; a fractional,
  NaN, infinite or out-of-range one is refused for that fact, with the
  predicate and argument named (`kernel_fact_decl.go:46-98`), instead of
  aborting the fixpoint.
- `Explain` is reachable: chat `/explain` turns provenance on, forces a
  re-evaluation and asks for proofs
  (`cmd/nerd/chat/commands_handlers_misc.go:100-116`); `CortexKernel`
  enables it on every shard (`cortex_kernel_inspect.go:88`).
- Kernel lifecycle helpers have production callers: `Reset`
  (`cmd/nerd/chat/commands_handlers_files.go:23`, `cmd/nerd/cmd_campaign.go:1066`,
  `internal/system/factory_adapters.go:404`) and `Clone`
  (`internal/core/dreamer.go:295`, `internal/system/factory_adapters.go:99`,
  `internal/init/jit_integration.go:138`, `shadow_mode.go`).
- **Learned rules cannot widen `permitted` or write a host witness.**
  `RealKernel.ValidateLearnedRule` (`kernel_validation.go:20`) validates with
  the protection its program derives now (`learnedHeadProtectionLocked`,
  `kernel_validation.go:79`): the grant path (`mangle.GrantPathOf`) and
  `hostWitnessPredicates` (`mangle_updates.go:271`), the one set the
  control-packet gate `predicateAllowed` (`mangle_updates.go:307`) also
  refuses. The boot heal of `learned.mg` (`validateLearnedRulesContent`) uses
  the same protection. See `Docs/architecture/mangle/WIRING-AND-NOT-BUILT.md`.
- Git state reaches policy through `UpdateSystemFacts` / `parseGitStatus`
  (`kernel_sysfacts.go`).
- **A Cortex read visits every shard that can add rows to it.** The derivation
  map (`derivation_map.go`) tracks, per derived predicate, which shards' own
  facts can add rows beyond the copy every shard derives alike, and which can
  only cut rows (`localFixpoint`, polarity flips through negation).
  `QueryTargets` for a rule that fires everywhere is the catch-all plus the
  adding shards (`ruleReadShards`), and `Consumes` gives each adding shard the
  shared inputs its local rows join with (`sharedForLocal`).
  `should_include_context` now reads the world shard, where `modified` lives
  (`internal/system/domain_cortex_context_test.go`); so do
  `injectable_context` (the JIT compiler's read) and `has_block_commit`. Reads
  a shard can only shrink (`delegate_task` through `!has_capability`) stay on
  the catch-all.

## Exists but nothing in production calls

- `Clear` (`kernel_eval.go:407`) does exactly what `Reset` (`:415`) does and
  has no production caller. Declined: removing the duplicate is a maintainer
  call.
- `GetStartupValidationResult` (`kernel_validation.go:517`): no consumer. It
  re-reads `learned.mg` and re-validates it (now with the grant path and host
  witnesses) without healing. Declined: the boot heal already reports every
  invalid rule at Warn and comments it out on disk, and choosing a surface for
  the summary (status line, `check-mangle`) is a UI decision.

## Assumed by the design, not done by the code

- `rebuildProgram` concatenates schemas, policy and learned rules and does not
  resolve conflicting `Decl`s by precedence. By design: Mangle's analyzer
  rejects a predicate declared twice, so the kernel fails closed at boot (with
  the debug dump) rather than picking a winner, and the embedded corpus is
  pinned by `TestSchemas_NoPredicateIsDeclaredTwice` and
  `TestPolicy_DeclsDoNotCollideWithSchemas`
  (`internal/core/defaults/schema_duplicate_decl_test.go:54`, `:101`).

## Deliberately not built

- No metrics exporter among the kernel symbols: counters exist where the
  subsystems keep them (routing, sharding, scheduling), but nothing in the
  `kernel_*.go` surface exports them to an external telemetry system.
- No runtime rule repair: `healLearnedRules` (`kernel_validation.go:107`) runs
  once at load. A rule that degrades mid-run is not re-validated or healed;
  a new one is validated at admission (`HotLoadLearnedRule`), grant path
  included.

## Closed in this pass (2026-09-25)

## Accepted verification target (2026-10-02)

**PROPOSED UPLIFT — GAP-CORE-PYTEST-ARGV:** the governed Python action route must preserve literal selectors and true subprocess verdicts through `internal/core/virtual_store_python.go#VirtualStore.handlePythonRunPytest` (`internal/core/virtual_store_python.go:285`) and the existing real-kernel route witness `internal/core/virtual_store_python_test.go#routeSWEBench` (`internal/core/virtual_store_python_test.go:217`). The test-only runtime `internal/core/fake_container_runtime_test.go#fakeContainerRuntime.ExecInContainer` at line 110 currently recognizes only the former shell invocation; root tests in artifact:.corpus-build/runs/all-features-20261002/wave1-python-wiring.log demonstrate that this mismatch fabricates passing results after the typed driver repair. Update the test double to recognize the literal invocation and capture argument boundaries, preserving the existing false-result and bad-instance non-resolution assertions. Add a governed real-kernel selector witness in planned:internal/core/virtual_store_python_argv_test.go. Do not change production authorization or widen permissions. Test-double parity and a route receipt do not replace a live-container negative sentinel and selected-test gate.

## Required generated-tool executive route

**GAP-CORE-GENERATED-EXECUTION:** session-generated calls must pass through a
typed VirtualStore route retaining the existing pending authorization tuple until
execution finishes. Preserve named action, target, canonical arguments, CallID,
and AuthorizationID; do not translate them to `/exec_tool` or issue a second
`next_action`. Verify registered host identity and protocol before dispatch.
Absent bridge, unknown protocol, conflicting duplicate identity, and payload
mutation refuse before an effect. Identical live duplicates share one outcome.

The route dispatches through the factory adapter, runs the real interactive
result validator, and returns a typed receipt including process start, partial
output, backend/validation errors, and durable learning acknowledgment. It must
not fabricate host acceptance or widen permissions to make generated names fit.
Acceptance couples real boot/Process, a literal effect, reopened learning data,
exact authorization controls, no-double-route controls, and cancellation/drain.

## First-read snapshot fidelity

**GAP-CORE-CLONE-FIRST-SNAPSHOT:** a clone of an already evaluated parent must
materialize its fresh fact store before its first read, even when no new fact
has been asserted. Copying the parent's clean dirty flag into an empty store
cannot establish snapshot fidelity. QueryAll and ordinary reads must preserve
the parent's declared and derived evidence while subsequent private mutations
remain isolated. Acceptance starts with a clean parent and reads the clone
before any assertion; the production prompt adapter exercises the same path.

## Historical closure table

| Item (2026-09-21 wording) | Verdict | Evidence |
|---|---|---|
| `Explain` unpopulated in normal runs | stale | chat `/explain`, `commands_handlers_misc.go:100-116` |
| `Clear` / `Reset` / `Clone` no production caller | stale for `Reset`, `Clone`; `Clear` is a duplicate (declined) | callers above |
| Numbers int64 "by convention plus scrubbing" | stale | `coerceAtomToDeclLocked`, `kernel_fact_decl.go:46` |
| Host silence when a guard is never released; no guard diagnostics | stale for `VirtualStore` (its error names the guard; every cortex boot releases it); the executive guard is passive outside chat by design | `virtual_store_routing.go:46`, `factory.go:1420` |
| Learned rules could promote into the grant path and host witnesses | built | `internal/core/learned_grant_path_test.go` |
| (handed over by lane B) The Cortex read a predicate that fires everywhere from the catch-all alone, so rows local to another shard were lost: no modified file reached `should_include_context` | fixed: locality-aware `QueryTargets` and `Consumes` | `TestDomainCortex_AModifiedFileIsIncludedInContext`, `TestDerivationMap_AnEverywhereRuleOverLocalFactsIsReadWhereTheyAre` |


## Required contract: Typed query constants

RealKernel.Query and QueryCallback must preserve Mangle Name versus String identity when filtering. /alice and a quoted string with the same spelling are distinct terms; wildcard queries retain both. No predicate or permission semantics may be widened.

| Gap ID | Capability | Current state / deficiency | Target | Severity | Phase | Dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-CORE-TYPED-QUERY | Typed query constants | `RealKernel.Query` and `QueryCallback` preserve parsed AST literal identity while selecting rows (`internal/core/kernel_query.go:22`, `:197`). | Required contract above | P1 | Implemented; focused tests passed; aggregate verification pending | Existing package interfaces | Real-kernel mixed Name/String facts under an Any declaration return exactly one correctly typed row for each literal through both APIs and both rows for wildcard. |

**Verified current:** `TestKernelQueryPatternPreservesLiteralType` (`internal/core/kernel_query_literal_type_test.go:13`) and `TestQueryPatternPreservesMangleLiteralIdentity` (`internal/core/kernel_query_test.go:152`) pass with the query-arity and differential controls. Public `Fact.Args` still represents Mangle names and strings as Go strings, so this closes selection semantics without changing result-shape compatibility.


## Required contract: Dispatched action failure observations

After executive permission gates pass and dispatch begins, handler failure must preserve the original error and execution_error and emit one correlated execution_result with success false plus completion/event/summary observations and duration. Denials before dispatch must not fabricate execution.

| Gap ID | Capability | Current state / deficiency | Target | Severity | Phase | Dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-CORE-FAILED-ACTION-OBSERVATION | Dispatched action failure observations | `VirtualStore.RouteActionResult` publishes correlated failed completion observations for dispatched handler errors (`internal/core/virtual_store_routing.go:35`). | Required contract above | P1 | Implemented; focused tests passed; aggregate verification pending | Existing package interfaces | Real-kernel permitted handler-error round trip proves failed correlated outcome and event/summary visibility, no success/effect, and unchanged default-deny controls. |

**Verified current:** `TestRouteActionResult_DispatchedHandlerErrorHasCorrelatedFailureObservations` (`internal/core/virtual_store_routing_observations_test.go:17`) passes with default-deny and failure-path controls in the focused core route suite.


## Required contract: Executive conclusion scanner query roots

The conclusion-consumption audit must recognize real production query dataflow
without treating unrelated literals as consumers. Follow function-local query
strings created by `:=`, `var`, or assignment, including `fmt.Sprintf` templates,
into registered kernel `Query` calls. Recognize the existing finite
`queryScopedBrowserFacts` wrapper only as a registered query wrapper whose
finite predicates are extracted from the actual `browserPredicateSpecs` map
literal; do not add hard-coded browser predicate roots or accept broad package
string literals.

Preserve rule-body closure and the checked-in baseline's budget. Tests must
prove a function-local query and the map-backed wrapper make their real
predicates live, while an unrelated literal and a genuinely dormant rule head
remain unconsumed. Genuine dormant conclusions stay visible until a real
production consumer is wired; the scanner must not whitelist them.

| Gap ID | Capability | Current state / deficiency | Target | Severity | Phase | Dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-CORE-CONCLUSION-SCANNER-READS | Detect production query roots in conclusion audit | `goQueryRoots` propagates function-local query strings through query-shaped calls and invalidates unknown assignments (`internal/core/defaults/executive_conclusions_test.go:209-265`, `queryRootsInFunction` at `:268-429`, `goQueryRoots` at `:547-615`). The registered finite wrapper derives roots only from the live `browserPredicateSpecs` map after confirming the wrapper queries the kernel and has a production callsite (`finiteWrapperRoots`, `:462-544`). The strict inventory still reports genuinely dormant heads; this audit change does not mark them consumed. | Required contract above. | P1 | Implemented; focused tests passed; aggregate verification pending | Existing conclusion inventory; browser and MCP readers remain their source owners | `TestConclusionScanner` proves local `:=`/`var`/assignment Sprintf queries and the actual map-backed wrapper are roots, unrelated literals are not, rule-body closure remains intact, and a dormant head stays visible. The strict inventory gate reports only the currently genuine unconsumed heads; no false roots or hard-coded browser predicates are introduced. |

**Verified current:** `TestConclusionScannerTracksFunctionLocalQueryAssignments`, `TestConclusionScannerFiniteWrapperRootsPreserveDormantHeads`, and `TestConclusionScannerUsesCurrentBrowserAllowlistAndMCPLocalQuery` (`internal/core/defaults/executive_conclusions_scanner_test.go:28`, `:51`, `:89`) pass. The production browser root is `progressive_observe.go`'s current-session `action_candidate` query (`internal/browser/progressive_observe.go:405-435`); MCP selection reaches `mcp_tool_selected` through `JITToolCompiler.mangleSelect` (`internal/mcp/compiler.go:198-218`). `TestExecutiveConclusionsAreConsumed` still reports ten genuinely dormant heads after the 26 proven-consumed baseline entries were removed; those conclusions remain visible for their owners to wire, rather than being added as scanner roots.
