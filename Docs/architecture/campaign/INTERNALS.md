# campaign internals — how planning, gating, and execution work

**Question answered here:** by what mechanism does a goal become verified phases?
(What the package *is* → [README.md](README.md). What is wired vs not built →
[WIRING-AND-NOT-BUILT.md](WIRING-AND-NOT-BUILT.md).)

**Verified 2026-09-20 against the working tree at `refs/heads/main`.**

## 1. Decompose: goal → plan (LLM proposes, kernel disposes)

Doors plan through `Orchestrator.Decompose` (`internal/campaign/orchestrator_planning.go`),
which runs the orchestrator's own `Decomposer.Decompose` on the planning client
(`OrchestratorConfig.PlanningLLMClient`). It takes a `DecomposeRequest` (goal,
source paths, campaign type, hints, budgets) and runs: intelligence gathering
(Step 0, the config's gatherer stamped with `campaign.intelligence`; its report
goes into the planner prompt) → source-document ingest and layer taxonomy →
requirement extraction → LLM plan proposal → campaign build → Mangle
validation → refinement. Every LLM call prefers grounded completion with
fallback to direct completion. Empty goals, nil kernels, and blank source
paths are rejected up front.

A plan the model leaves empty does not fail: it is synthesised as a generic
three-task scaffold and marked `Campaign.PlanDegraded`
(`internal/campaign/types.go:186`) so resumed runs and the CLI can tell a real
plan from a placeholder.

## 2. Kernel transduction: structs → facts

The kernel never sees Go structs. `Campaign.ToFacts`, `Phase.ToFacts`,
`Task.ToFacts` (`internal/campaign/types.go:496`, `:555`, `:618`) project the
plan into Mangle atoms, and plan updates reload them through `syncCampaignFacts`
(`internal/campaign/campaign_fact_sync.go:10`). Task identity in the fact layer pins
`Task.WriteSet` (`internal/campaign/types.go:308`) — the canonical file paths a
task may mutate — with the `Task.DeterministicWriteSet` helper
(`internal/campaign/types.go:730`).

Scheduling queries the kernel's `eligible_task` rows and joins them to the
active phase in one scan. The host preserves phase order and maps duplicate
fact rows to one membership decision, retaining each matching task instance.
Dense results use bounded initial capacity. An empty result allocates no
task slice. The missing-state check queries `campaign_task` only when the
phase has pending rows that could have been omitted during reload
(`internal/campaign/orchestrator_phases.go:145`).

## 3. Risk preflight: Go measures, kernel decides, Go enforces

`Orchestrator.runRiskPreflight` (`internal/campaign/risk_scoring.go:233`)
measures; the rules in `campaign_rules.mg` §13 grade; Go enforces the verdict.
The contract is recorded where it is enforced
(`internal/campaign/risk_gate_contract.go:14`):

- Protected surfaces — `internal/core`, `internal/mangle`, `internal/campaign`,
  `internal/perception`, `internal/articulation`
  (`internal/campaign/risk_scoring.go:19`) — turn blocked gates into hard stops.
- Gate modes are `/auto` / `/force_allow` / `/force_block`
  (`internal/campaign/risk_scoring.go:28`); per-gate toggles are
  `/auto` / `/enabled` / `/disabled` (`:36`); gates are
  `/northstar` / `/edge` / `/advisory` (`:46`) with outcomes
  `/passed` / `/blocked` / `/skipped` (`:54`).
- Hard blocks return a `*RiskBlockedError` (`:88`) wrapping the sentinel
  `ErrRiskGateBlocked` (`internal/campaign/risk_gate_contract.go:73`,
  surfaced through `Error`/`Unwrap` at `:93`–`:100`);
  `FormatRiskBlock` renders the full gate report for CLI and chat (`:120`).
- If the kernel rules are not loaded, a Go mirror grades the same contract
  rather than treating "no rules" as "no blocks"
  (`internal/campaign/risk_gate_contract.go:303`).

## 4. Checkpoints: verification that fails closed

`CheckpointRunner.Run` (`internal/campaign/checkpoint.go:72`) dispatches on the
phase's `VerificationMethod` (`/tests_pass`, `/builds`, `/manual_review`,
`/shard_validation`, `/nemesis_gauntlet`, `/none` —
`internal/campaign/types.go:137`):

- `runTestsCheckpoint` (`internal/campaign/checkpoint.go:109`) detects the
  project test command, forces JSON output for Go, and treats any non-zero exit
  as failure — including build breakage with zero tests counted.
- `runManualReviewCheckpoint` (`:246`) **escalates**: there is no human in
  non-interactive mode, so it delegates to shard validation and prefixes the
  details to keep the escalation visible. It never reports "reviewed".
- `runShardValidationCheckpoint` (`:260`) and
  `runNemesisGauntletCheckpoint` (`:348`) fail closed with no task executor,
  retract stale `checkpoint_verdict` facts before spawning (so a task shard
  cannot pre-approve its own phase), and accept only a well-formed
  `checkpoint_verdict/4` for the phase — prose is inert.
- Two deliberate passes-by-design: `/none` returns pass (`:90`), and an
  *unknown* method logs and skips (`:93`) — see WIRING-AND-NOT-BUILT.md.

## 5. Replan and rolling-wave refinement

`Replanner.Replan` (`internal/campaign/replan.go`) gathers failed/blocked
tasks and triggers, asks the planning client for fixes on a cloned campaign
(cycle-checked), bumps `RevisionNumber`, reloads kernel facts, and retracts the
`replan_trigger` facts it planned from. `ReplanForNewRequirement` (reached from
chat `/campaign add` via `Orchestrator.HandleNewRequirement`) adds tasks with a
per-phase duplicate guard and records a `/new_requirement` trigger. `RefineNextPhase`
(`:417`) progressively elaborates the upcoming phase. Bounds that stop infinite
loops: `Phase.CheckpointFailures` (`internal/campaign/types.go:260`) caps the
fail→replan→re-check loop, and `Task.ReplannedAtCap` (`:335`) limits
attempt-cap replanning to once per task per campaign.

## 6. Context and durability

`ContextPager` (`internal/campaign/context_pager.go:18`,
`NewContextPager` at `:37`) pages phase context against the token budget with
prefetch and compression. Persistence is snapshot
(`internal/campaign/orchestrator_lifecycle.go:132` — temp file,
checksum-verify, rename with restore-on-failure) plus the append-only journal
(`internal/campaign/orchestrator_journal.go`). Operators verify and replay
through `journal_ops.go` (`VerifyCampaignJournal` at `:208`,
`ReplayCampaignJournal` at `:293`). On completion `Run` sweeps workspace-root
files the campaign created but never declared
(`sweepUndeclaredRootWrites`,
`internal/campaign/orchestrator_execution.go:198`), bounded by the
`Campaign.RootBaseline` snapshot (`internal/campaign/types.go:197`).

## Failed attempts, retries and the document fallback (as built 2026-10-29)

A failed attempt is rolled back in two steps: `undoAttemptWrites`
(`internal/campaign/orchestrator_attempt_writes.go`) first undoes the attempt's
recorded writes (`observation.Return.Writes`) outside the snapshot, each only
while the path still holds what the attempt left; then
`rollbackTaskExecutionSnapshot` restores the declared write set. Leases are
released last. Another writer's files are kept and named. A retry's input
carries "=== THE PREVIOUS ATTEMPT AT THIS TASK FAILED ===" followed by the error
(`withPreviousAttempt`, `orchestrator_task_handlers.go`). The document fallback
lives in `orchestrator_document_fallback.go`: it writes the reply as generated and
unwraps it only when the whole reply is one fenced block (`unwrapReplyFence`).
The VirtualStore never rewrites content (`handleWriteFile`,
`internal/core/virtual_store_file_actions.go`).

## Shard agents and tool-create tasks (as built 2026-10-29)

`spawnTask` asks `internal/experts.Select` with the task's declared files (artifacts and write set, globs
excluded) (`internal/campaign/orchestrator_experts.go`). The turn's `TaskRequest.Target` is the task's primary
file, so the session executor's compile derives the same experts and carries their knowledge. An advising agent
is consulted before the turn and its advice, or that it failed or gave none, is appended to the turn's input
(event `specialist_consulted`); an executing agent owns the turn through the compile and keeps the task's verb,
tools and gates (event `specialist_executes`). `campaign_rules.mg` holds no specialist rules of its own; the ones
that joined `shard_can_handle` were deleted. Tool-create tasks (`orchestrator_tool_create.go`) read
`tool_generation_block_reason` (`policy/autopoiesis.mg`): `/provided` resolves the task at once to the
registered tool that provides the capability, `/dangerous` fails it with the reason; otherwise the task waits
for `tool_registered` or `has_capability`, ends with an error on `tool_generation_failed`, and fails after 30
minutes.

## Error-free work in recurse (as built 2026-10-29)

With `RecurseCycleConfig.MeasureGates` (`internal/campaign/recurse_error_free.go`), `refreshGates` measures in full
before the first visit and after `FullGateMeasureEvery` cycles, and groups the baseline into `gates.FindingGroups`:
every finding of one check, from one gate (vet, staticcheck, golangci_lint), in one package. Each group is a
finding of its package's node and is asserted as `recurse_ef_group(ID, Gate, Check, Files)`; `policy/recurse.mg`
ranks single-file groups with lint findings, multi-file groups at 6, and excludes U1000 and unused
(`recurse_finding_excluded`). The attempt carries the findings and what should hold as evidence, and
`gates.WitnessArgv` (the gate over the package with only that check) as the campaign's acceptance witness. After
the attempt the ratchet runs the witness itself (`gates.RunWitness`), measures the lint gates scoped to the touched
packages, compares against `Snapshot.RestrictTo` of the baseline, and on keep lays the result over the baseline
(`Snapshot.Overlay`). Campaign tasks consult shard agents only through the session executor (`expert_spawn`);
`orchestrator_experts.go` records the selection as events (`specialist_executes`, `specialist_consulted`).

## Recurse gate continuity and candidate admission

A measured workspace finding attributed to a node must reach the recurse policy
with its original gate identity. Kind and language classify checks; they do not
prove that a node measurement subsumes a workspace obligation. Until a producer
supplies a coverage witness, keep both findings independently eligible. Existing
stall, refusal, ranking and ratchet rules continue to apply. This deliberately
trades possible duplicate remediation for complete admission of independent work.

The attempt's admitted command, passing exits and declared environment must reach
both campaign acceptance and task `run_check`. Copy mutable inputs at each handoff.
Environment values are runtime configuration, excluded from attempt JSON, mission
requests, campaign snapshots and kernel facts. Runtime contracts bind the workspace;
a restored recurse campaign whose contract is unavailable must stop before execution,
including legacy snapshots, rather than substitute an empty environment. In-process
campaign clones retain a private copy. Start a new measured recurse invocation to
obtain a fresh contract; old observations are never relabeled with a new declaration.

Task receipts retain the actual exit and the pass set used by that invocation.
The kernel derives pass membership for each receipt; the latest receipt after the
last write settles `/check`, and progress uses that same derived membership. Omitted
exit lists retain zero-only behavior. An execution error cannot mint a pass. Test
coverage, permissions, campaign risk preflight and outer ratchet remain independent.

Implementation and authored regression evidence are indexed in the As built
sections of `Docs/audits/recurse-gate-contract-continuity.md` and
`Docs/audits/recurse-gate-subsumption.md`. Runtime verification remains required.

## Edge-case detector reads one file's rows

`EdgeCaseDetector.queryDependencies` and `queryComplexity`
(`internal/campaign/edge_case_detector.go:316`, `:412`) ask the kernel only for
the analysed file's rows through `core.BoundRows`, keyed by the file's canonical
path (`identity`, `:460`). A file's dependents are the `import_unit` importers
of its `file_unit`, plus the raw `pkg:` rows for a Go source file; importers in
the file's own directory do not count. The earlier form copied the whole
`dependency_link` and `cyclomatic_complexity` relations on every run, matched
files by base name, and found no dependents for any Go file
(`TestEdgeCaseDetector_GoFileDependentsComeFromPackageImports`,
`TestEdgeCaseDetector_SameBaseNameFilesDoNotShareDependents`,
`TestEdgeCaseDetector_AsksOnlyForTheFilesRows`).

### Test checkpoint counts

Plain test reports preserve explicit numeric outcomes, including mixed and zero
counts. Go verbose markers identify individual tests. A passing test checkpoint requires a successful process, at least one reported passing test, and no reported failure. A quiet, empty or skip-only run leaves the checkpoint unverified. A fresh, complete Jest report takes precedence over text output and retains suite-level failures.

A successful Go package summary without individual test results supplies no test count. When a runner names only some reported failures, campaign repair summaries retain both the reported count and the available names.

### Recurse measurement availability

An unavailable census logs its acquisition error. When a measured guard loses
its after value, the ratchet receives an explicit missing measurement. Loss of
a test-count guard blocks adoption, and loss of a coverage guard blocks an
improvement. Partial output cannot establish the minimum of a coverage report.
The journal identifies measurements that became unavailable.
