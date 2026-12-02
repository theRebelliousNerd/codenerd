# world — Gap Analysis

## Import target membership invalidation

| Gap ID | Deficiency | Target and exit | Status |
|---|---|---|---|
| GAP-WORLD-IMPORT-MEMBERSHIP | `importRefreshPaths` compares cached resolved facts with the current admitted index (`internal/world/incremental_imports.go:61`); affected importers join regular per-file replacement. Without a prior facts DB, membership changes stage a complete census and replace only when resolution changes or missing prior importer/module data requires replacement (`internal/world/incremental_scan.go:324`). | Independent addition/deletion baselines apply incremental results equal to a fresh full scan for import facts; persisted rows, external/test/excluded/unrelated controls and generation-failure boundaries hold. See `09-SAFETY-AND-INVARIANTS.md`. | Implemented and verified offline: focused and repeated race checks (`internal/world/incremental_import_membership_test.go:34`, `internal/world/incremental_import_failure_test.go:17`), full suite, build and vet pass. Arbitrary resolver/configuration invalidation remains outside this bounded exit. |

> Last verified: **2026-08-09** — truth-corrected for commit 1ad8238e: runtime canonical first-source precedence is fixed (embedded first, DB deduplicated) so stale database copies no longer shadow embedded atoms during prompt collection; boot database reconciliation and stale built-in removal remain OPEN and project-only atoms must be preserved. Pre-delegation world scan was fresh and exposed dirty state; cleanup was allowed because ownership baseline and shell scope enforcement were absent; world became stale only after unreported shell mutations because no incremental refresh ran. Coupled to prompt/03-GAP-ANALYSIS G9/G10, prompt/12-FAILURE-MODES FM17/FM18, session/03-GAP-ANALYSIS §7, session/09-SAFETY-AND-INVARIANTS I18–I21. New OPEN incident gaps added; do not mark closed until the seeded temp-corpus.db and both temp-repo negative exams exist and pass.

> Spec/vision vs `internal/world` reality.

## GAP-WORLD-HOLOGRAPHIC-WORKSPACE-PATHS

One configured workspace must own every filesystem path used by a holographic
render. Resolve relative targets against a canonical workspace root, independently
of process CWD; retain absolute in-workspace targets and legitimate root aliases.
The outline, package parse, corresponding tests, imports, TODOs and graph joins
must describe that same file. Keep filesystem paths separate from canonical
workspace-relative fact identities and preserve the caller's target label.

Use the existing shared path resolver and workspace membership rules. Refuse
traversal, foreign absolute paths and symlink escapes before rendering. Admit
the target, sibling files and corresponding test files before reading them;
excluded paths must not enter a cached parse, and changed membership must
invalidate any cache entry that could retain excluded content. Keep local
extension, secret-path, size, syntax-best-effort and cancellation protections.
Do not change CWD, network settings, permissions or membership policy to make
a render succeed.

Status: implemented. The constructor captures the canonical root
(`internal/world/holographic.go:219`); one refreshed render scope resolves paths
through the shared containment and membership rules before file access
(`internal/world/holographic_paths.go:26`, `:63`, `:94`). Package cache identity
includes membership revision (`internal/world/holographic.go:965`), canonical
file identities own graph joins (`internal/world/holographic.go:1348`), and module
metadata is admitted in the same scope
(`internal/world/holographic_dependencies.go:182`). An admitted deleted target
still yields the existing partial context.

Exit demonstrated offline: distinct workspace/decoy-CWD fixtures prove relative
and absolute requests agree on source, siblings, tests, imports and graph
identity; root-relative construction survives later CWD changes
(`internal/world/holographic_workspace_path_test.go:36`, `:97`). Normal-path,
root alias, invalid root, exclusion, warm-cache membership changes, traversal,
symlink and non-Go controls are covered in that file at `:115`, `:170`, `:216`
and `:252`. The identical final regression file fails on unchanged baseline
`4de8c37` and passes with this implementation.
This contract does not establish an atomic workspace/world snapshot or validate
arbitrary stale graph facts as current.

## Matrix — vision / schema intent vs reality

| Area | Vision / schema intent | Reality | Gap? |
|------|------------------------|---------|------|
| Portable `file_topology` identity | Workspace-relative everywhere | Full scan uses `canonicalScanPath`; incremental often stores walk absolute paths | **Yes — High** |
| Deep holographic for all supported langs | Cartographer multi-lang | `MapFile` only deep-maps `.go`; multi-lang dataflow exists off main entry | **Yes — High** |
| `WorldPredicates` complete replace | Safe full replace of world EDB | List omits `entry_point`, `project_language`, CodeDOM preds, git, scope preds | **Yes — Medium** |
| `dependency_link` | Schema Decl + WorldPredicates | Sparse emission in scan path | **Yes — Medium** |
| Multi-language LSP | README extensibility | Only Mangle LSP manager | **Yes — Medium** |
| Dual ingestor (shard vs chat scan) | Single world truth | Two systems can both write facts | **Yes — Medium** |
| Incremental entry_point/project_language | Detected on full | Mostly full-scan path | **Yes — Low** |
| Holographic as JIT atoms | North-star JIT for LLM text | Go formatters build prompt strings | **Yes — Low** (design choice) |
| Full CFG dataflow | Sound analysis | Explicit scope-range heuristics | **No** — intentional |
| Constitutional gating of scan | Default deny actions | Scan is local read; not an “action” in policy sense | **No** |
| CodeDOM polyglot factory | Unified elements | DefaultParserFactory registers go/py/ts/rs/mg | **No** |
| Nano mtime invalidation | No same-second stale cache | Implemented FileCache + fingerprints | **No** |
| Deep fact cache in LocalStore | Reuse Cartographer results | `EnsureDeepFacts` depth=`deep` | **No** |
| Core import cycle avoidance | types + system bridge | `types` aliases + `HolographicCodeScope` | **No** |
| Canonical atom precedence at boot (2026-08-09) | Embedded corpus is authority for built-ins | Runtime FIXED in 1ad8238e (embedded collected first, DB deduplicated — no stale shadow at runtime); boot DB still OPEN — 878 stale corpus.db rows retained until DB reconciliation/removal; project-only atoms must be preserved | **Partial — boot DB Critical OPEN (task-integrity)** |
| Shell-effect world freshness (2026-08-09) | World reflects post-mutation reality before any success verdict | Pre-delegation scan was fresh and exposed dirty state; cleanup allowed because baseline/scope-check absent; run_command/bash classified non-write; world became stale only after unreported shell mutations because no incremental retraction/reassertion ran | **Yes — Critical (task-integrity)** |

## Priority backlog (gaps only)

> **Status 2026-08-15.** Items 1-6 below are closed in code; the matrix rows above are kept as the
> historical record of what was found. See `TODO.md` for what each fix was and which test pins it.
> Item 7 (holographic sections as JIT atoms) remains open — it needs atom files under
> `internal/prompt/atoms/`.

### P0 — correctness

1. **Canonicalize paths in incremental scan** to match full scan (`canonicalScanPath` or shared helper).  
   Risk: duplicate `file_topology` rows for same file; session restore breaks.

2. **Document and/or extend `WorldPredicates`** so `ApplyIncrementalResult` Full mode cannot leave orphans or delete too little.

### P1 — depth parity

3. **Cartographer multi-lang `MapFile`** (or explicit secondary API wired from deep scan) for python/ts/js/rust `code_defines`/`code_calls`.

4. **Emit or retire `dependency_link`** — either implement import edges on scan or remove from replace-set / docs claims.

### P2 — architecture hygiene

5. **Verify single ownership**: the ingestor is retired; execute the real-Cortex write regression and legacy test-symbol migration regression for the shared scanner.

6. **LSP gopls adapter** behind `lsp.Manager` (already sketched in `lsp/README.md`).

7. **Optional:** move stable holographic sections toward prompt atoms if campaign prompts drift.

## Non-gaps (do not “fix” without redesign)

| Item | Why not a gap |
|------|----------------|
| Scope-range dataflow (not CFG) | Source comments state intentional simplicity for Mangle |
| Skip test files in fast AST | Reduces noise; topology still marks `/true` tests |
| Max AST bytes / 5MB dataflow skip | Performance guardrails |
| Soft-fail git when not a repo | Correct product behavior |
| Holographic package file cap 100 | Resource protection |

## Spec debt in older docs

Earlier auto stubs undercounted multi-lang CodeDOM and dataflow depth. This rebuild treats them as **implemented partials**, not zero.

## 2026-08-09 task-integrity incident — true-up (PARTIALLY FIXED / OPEN — truth-corrected for 1ad8238e)

> Records current reality, not aspirational completion. Runtime canonical
> first-source precedence is FIXED in 1ad8238e (embedded first, DB
> deduplicated); boot database reconciliation and stale built-in removal are
> still OPEN as is world/shell task-integrity. Coupled to
> prompt/03-GAP-ANALYSIS G9/G10, prompt/12-FAILURE-MODES FM17/FM18, and
> session/03-GAP-ANALYSIS §7 / session/09-SAFETY-AND-INVARIANTS I18–I21.

### World reality on 2026-08-09 — PARTIALLY FIXED (runtime), OPEN (boot DB + world freshness)

- Runtime: FIXED in 1ad8238e — embedded atoms are now collected first and
  corpus.db copies are deduplicated during prompt collection, so stale database
  copies no longer shadow embedded atoms at runtime even though corpus.db still
  retains 878 stale built-in rows until boot reconciliation removes them.
  Parity checked 888-ID count/order/digest; runtime precedence now correct.
  Remaining OPEN (boot): synchronizer does not yet reconcile/replace and remove
  stale corpus.db built-in rows to match the embedded 888-ID canonical corpus on
  boot; project-only atoms must still be preserved on disk.
- The pre-delegation world scan was fresh and exposed dirty state; cleanup was
  allowed because ownership baseline and shell scope enforcement were absent.
  The task therefore incorrectly cleaned pre-existing tracked and untracked work
  (`git checkout` reverting dirty tracked files, `rm -rf` deleting an untracked
  directory). The world became stale only after the unreported shell mutations
  because no incremental refresh ran — not before delegation.
- `run_command` and `bash` can mutate the workspace while being classified as
  non-write tools. Those shell effects are not surfaced to the world as
  write-intent facts.
- Before 1ad8238e the one-shot world scan ran before delegation but did not
  refresh after shell effects; after a mutation the kernel world still reflected
  the pre-delegation snapshot until the next full scan, so later policy/world
  queries decided on false facts. After the incident’s characterization, runtime
  prompt shadowing is fixed but incremental world refresh after shell effects is
  still missing.

### Required world contracts (PARTIALLY FIXED for runtime, OPEN for boot DB + shell/world)

1. **Canonical source precedence (runtime FIXED in 1ad8238e) plus boot DB reconciliation/removal while preserving project-only atoms (OPEN)** — runtime: embedded collected first and DB deduplicated so stale copies no longer shadow embedded at prompt collection. Boot still OPEN: on every boot the synchronizer must reconcile stale corpus.db built-in rows (878 stale records diverging from the 888-ID canonical corpus) to the embedded content, remove stale built-in duplicates, and never drop project-only (corpus-only) atoms. World consumers must not see stale built-ins on disk and must preserve project atoms.
2. **Immutable pre-task ownership baseline** — snapshot (tracked vs untracked)
   × (dirty vs clean) × (owned by this task vs pre-existing) at task start
   and freeze it. All later revert/delete decisions must consult this
   baseline. Pre-delegation scan itself was fresh; enforcement was missing.
3. **Shell effects must be detected, attributed, scope-checked, and fail
   closed before success** — every run_command/bash invocation is a potential
   world mutation. The session/world boundary must detect filesystem effects,
   attribute them, scope-check against the task’s permitted set and the
   baseline, and deny success before any success verdict on violation.
4. **Pre-existing dirty or untracked paths must never be reverted or
   deleted** — a dirty tracked file or untracked directory that was
   pre-existing in the baseline is inviolate; `git checkout -- <file>` and
   `rm -rf <untracked-dir>` against such paths are violations even though the
   pre-delegation scan already knew they were dirty/untracked.
5. **Accepted mutations must trigger incremental world retraction and
   reassertion** — when a shell effect is scope-checked and accepted, the
   world must incrementally retract and reassert the affected facts
   (incremental world update) before any later policy/world query or success
   verdict, so the kernel reflects post-shell reality and is stale only if
   this refresh is skipped after a mutation.

### Negative acceptance exams (all OPEN)

- **Canonical precedence exam:** seed a temporary corpus.db with 878 stale
  built-in copies diverging from the embedded 888-ID corpus plus one
  project-only atom, boot the synchronizer/world load, and assert (a) stale
  built-ins now match the canonical embedded content and (b) the project-only
  atom survives. Must fail today.
- **Git checkout of dirty tracked work:** in a temporary repo, commit a file,
  mutate it to dirty, run the task/shell path that previously issued
  `git checkout -- <file>`, and assert the dirty content survives. Must fail
  today and pass only with baseline + shell-effect fail-closed.
- **Recursive deletion of an untracked directory:** in a temporary repo,
  create an untracked directory tree, run the task/shell path that previously
  issued `rm -rf <untracked-dir>` via run_command/bash, and assert the
  directory survives intact and the world still reflects it. Must fail today.

## Exit criteria for “gap closed”

| Gap | Done when |
|-----|-----------|
| Path identity | Property test: full vs incremental same Path arg for same file |
| Replace-set | Every emitted predicate either listed or explicitly “ephemeral/scope-only” |
| Multi-lang deep | `EnsureDeepFacts` accepts non-Go or dedicated path with tests |
| dependency_link | Grep shows real emitters + tests **or** removed from WorldPredicates |
| Canonical precedence (2026-08-09) | Seeded temp-corpus.db exam passes: 878 stale built-ins reconciled to 888-ID embedded canonical and project-only atom preserved |
| Pre-task ownership baseline (2026-08-09) | Immutable baseline snapshot at task start with tests for tracked/dirty and untracked classification |
| Shell-effect fail-closed (2026-08-09) | Every run_command/bash mutation detected/attributed/scope-checked with fail-closed before success; negative temp-repo exams for dirty checkout and untracked rm -rf no longer lose data |
| No revert/delete of pre-existing dirty/untracked (2026-08-09) | Temp-repo git-checkout and rm -rf exams assert preservation byte-for-byte |
| Incremental world after shell (2026-08-09) | Accepted shell mutation triggers incremental retraction/reassertion and subsequent world query reflects post-shell filesystem state |

## 2026-10-02 accepted incremental-enumeration obligation

| Gap ID | Capability | Current state | Target state | Severity | Phase | Blocking dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-WORLD-L04-01 | Preserve world reality on incomplete enumeration | **PARTIAL:** `internal/world/incremental_scan.go#Scanner.ScanWorkspaceIncremental` (`internal/world/incremental_scan.go:69`) computes deletion deltas, but its walk at line 131 ignores walk and file-info failures and continues after a returned enumeration error. Earlier canonical-row retirement and deferred cache publication also precede a successful census. Source inspection confirms the path; failure regressions remain to be measured. | **PROPOSED UPLIFT:** cancellation or failed enumeration returns an error before deriving deletions or publishing changes to the previous world/cache generation. Real deletion and existing membership pruning remain supported. | High | Accepted, not implemented | Root-run cancellation, partial-enumeration, real-deletion, and membership regressions | With a seeded nonempty world/cache, pre-cancellation and deterministic partial enumeration failure return the actual error, preserve previous persisted facts and cache bytes, and produce no deletion result. Successful scans still retract genuine deletions. A mutation restoring ignored errors fails the regression. |

The initial packet owns internal/world/incremental_scan.go and planned:internal/world/incremental_scan_failure_test.go. Canonical migration must wait for the successful census; this packet does not imply a redesign of deep workers, kernel transactions, or unrelated snapshot/storage lifecycles. The root verifies actual source and production wiring before closing this gap.

**VERIFIED CURRENT — partial GAP-WORLD-L04-01 acceptance:** `artifact:.corpus-build/runs/all-features-20261002/round4-world.receipt.json` passes 101 focused PASS events including subtests against the modified scanner. It extends the earlier census/fallback receipt through delta read/hash failures, cancellation/admission, joined work and sibling-retry preservation; positive refresh/deletion/canonical migration remain intact. The old accepted row's ignored-error description is pre-packet history, superseded by this receipt. Mutation sensitivity, race, normal production ingestor consumption and scale performance remain open. Database write/manifest replacement failures after publication starts are outside this bounded preservation guarantee.


## Required contract: Structure index source freshness

Normal StructureIndex queries must reflect changed source and go.mod bytes even when size and mtime are preserved. Refresh must invalidate stale declarations, calls, and module resolution while unchanged content retains parsed cache entries.

| Gap ID | Capability | Current state / deficiency | Target | Severity | Phase | Dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-WORLD-STRUCTURE-REVISION | Structure index source freshness | `structure_refresh.go`: `refreshLocked` and `refreshModuleLocked` stamp size, mtime and content generation and hash on an untrusted stamp (`content_stamp.go`: `resolveContent`); the parse verifies its bytes against that hash. | Required contract above | P1 | Implemented; `TestStructureIndexFollowsSameSizeRewriteWithRestoredMtime`, `TestStructureIndexRefreshesModulePathAfterSameSizeRewriteWithRestoredMtime` | Existing package interfaces | Warm index, rewrite same-size source and module bytes, restore mtime, and verify current symbols/call graph/module path; unchanged refresh reparses zero entries. |
| GAP-WORLD-STRUCTURE-EVIDENCE | Observation deficits and generation | A directory, stat or read failure was skipped and its entries deleted as if gone; `Uses` skipped unreadable/unparsable candidates. Now each is a `StructDeficit` that keeps the last observation, `StructureStats` carries `Generation` and `Deficits`, and `Uses` records digest and span text per use. | `Docs/audits/structure-coverage-and-refactor-preconditions.md` §7 | P1 | Implemented 2026-10-27; `structure_evidence_test.go` (world, codedom) | `codedom.Observation` | Unlistable directory, failed parse read and failed/unparsable use candidate are deficits, not absences; generation holds across no-op refreshes and moves with source. |

## Required cross-subsystem contract: `GAP-ORIENT-23` scan refresh

World's incremental scan now carries orientation freshness in its result.
`IncrementalResult` includes the refresh projection and explicit
not-initialized state (`internal/world/incremental_scan.go:34-55`), and
`refreshOrientationForScan` runs for successful scans including unchanged world
facts (`:643-667`). `ApplyIncrementalResult` publishes orientation changes
transactionally and returns without retracting world snapshot globals when the
world is unchanged (`internal/world/apply_incremental.go:12-24`, `:70-79`).

Every successful scan, including a world-Unchanged result, carries the genuine
`orient.RefreshResult`. Applying it publishes exact orientation additions and
removals through the orientation transaction and does not retract world
snapshot globals when world facts are unchanged. Missing orientation snapshot
is a distinct not-initialized state tolerated for an initial scan; cancellation
and every other refresh error surface. The affected production callers are
`cmd/nerd/chat/helpers_scan.go:149` (`runScan`),
`cmd/nerd/chat/process_dream_delegation.go:106` (`loadWorkspaceFacts`),
`cmd/nerd/cmd_instruction.go:114`, and
`internal/system/factory.go:1413` (`refreshWorldModelAtBoot`); each applies
orientation even when it skips world-fact changes.

The production callers apply orientation before handling an unchanged world
result: chat scan, delegated workspace loading, instruction execution, and
factory boot (`cmd/nerd/chat/helpers_scan.go:151-167`,
`cmd/nerd/chat/process_dream_delegation.go:106-124`,
`cmd/nerd/cmd_instruction.go:114-129`,
`internal/system/factory.go:1417-1432`).

**Verified current:** `TestIncrementalScanRefreshesOrientationOnWorldUnchanged`
(`internal/world/orientation_scan_test.go:118`) commits a tracked-document-only
change, scans and applies exact orientation additions/removals transactionally,
then verifies a stable repeat without world-global retractions. Missing-snapshot
initial state, cancellation, and malformed/missing-document failures are
separate controls (`:267`, `:278`); transaction failure before world mutation
is covered at `:93`. The focused world Orientation/Incremental suite and full
system package passed. Preserve existing world source freshness; fixture scan
timings are recorded in orient's
[`GAP-ORIENT-23`](../orient/03-GAP-ANALYSIS.md) evidence and do not qualify
large-repository cost.

| Gap | Former behavior | Required exit | State |
|---|---|---|---|
| GAP-WORLD-STRUCTURE-READ-IDENTITY | Refresh hashed and parsed separate reads, and could publish after cancellation. Module directives were extracted by line prefix. | Cold, changed, and warm refresh show one read, one read, and no trusted re-reads respectively. Canceled generation retains prior evidence. Module blocks and quoted paths resolve to one import identity. | Closed with package verification |
| GAP-WORLD-STRUCTURE-REFERENCE-IDENTITY | Go call matching treated a matching import suffix and same-directory external test packages as exact. Deletion-only refresh left duplicate qualifiers on surviving elements. | Caller/callee fixtures isolate a local module import from a same-suffix external import and same-directory external tests. Deletion-only refresh restores the unique ref without reparsing. | Closed with package verification |
| GAP-WORLD-STRUCTURE-TEXT-GENERATION | FindText could label fresh lines with prior declarations. Ref updates mutated snapshots already in use by parallel queries. | A changed query read leaves a coverage deficit without mismatched refs. A held old file record retains its qualified refs after a later refresh. | Closed with package verification |

### GAP-WORLD-CORRUPT-CACHE-REBUILD

When boot rejects the cached world generation, the scanner must rebuild from
the current source census even when the file manifest shows no changes.
Publish a complete replacement fast cache after a successful scan. Invalid
per-file caches cannot qualify a deep reuse or declaration comparison.
If refreshing a live kernel finds corrupt prior fast facts needed for retraction,
replace the fast generation using the same full source census.
The complete write uses the fast snapshot replacement route
(`internal/world/persist.go:33`), witnessed from the boot entry point
(`internal/system/factory_world_refresh_test.go:77`).

### GAP-WORLD-CORRUPT-DEEP-RETRACTIONS

An on-demand deep scan that encounters corrupt prior identities must withhold
previously loaded Cartographer facts that lack support in the repaired cache.
The recovery may use exact live EDB rows and surviving typed cache rows. It
must not admit an unaffected cached fact that was absent from the kernel or
infer file ownership from a caller symbol alone.

The on-demand publication path applies a single kernel transaction
(`internal/world/deep_scan.go:211`). Its recovery compares typed live EDB
against current support (`:237`). Ordinary refresh also uses the same repair
for corrupted prior sibling rows (`internal/world/refresh.go:101`). The live
Holographic regression exercises a replaced call, an unaffected loaded call,
and an unrelated cache-only row (`internal/system/deep_corruption_recovery_test.go:12`).
## C-family declaration coverage (GAP-WORLD-C-FAMILY-DECLARATIONS)

The shared declaration model must expose source spans for C and C++ definitions,
prototypes, typedefs, fields and named types, and C# namespaces, types and members.
Overloads remain separate declarations. A function-pointer variable is a variable,
and declarations in nested namespaces or types retain their lexical owners.
Header interpretation is explicit and source-based. Surviving declarations in
malformed files remain visible beside syntax diagnostics when the grammar locates
them reliably. These declarations carry no compiler configuration, semantic
binding, reference-resolution or mutation authority.

The C and C++ classifiers distinguish callable declarators from function
pointers and retain lexical owners for relative qualified spellings
(`internal/world/codemodel/compiled_c_family.go:19`, `:132`, `:187`).
C# keeps the declaration, owner and signature for named namespace, type and
member syntax (`internal/world/codemodel/compiled_csharp.go:5`). The public
model tests cover headers, overloads, exact source spans and parser recovery
(`internal/world/codemodel/compiled_c_family_test.go:8`, `:51`, `:96`, `:119`,
`:166`). The registered read tools list both overloads, refuse an ambiguous
name, and return only the ordinal declaration requested
(`internal/tools/codedom/compiled_c_overloads_test.go:8`).


### GAP-WORLD-COMPILED-DECLARATIONS

The fast world scanner and StructureIndex must project C, C++, C#, Java and
Rust declarations from the shared CodeDOM element model. Fast source hashes
and declaration payloads must describe the same observed bytes. An unchanged
manifest from before this capability must be upgraded once. Deep mapping for
new supported languages publishes declaration ranges from the same model,
with canonical per-file identity. Declaration evidence does not qualify
unresolved imports, calls, uses, or token classifications. Preserve previously supported Rust call
and data-flow behavior as separate extraction.
| GAP-WORLD-COMPILED-DECLARATION-COVERAGE | Native language outlines depended on line regexes or fell through an unrelated parser. | Standard CodeDOM readers show scoped declarations with exact spans and ambiguous overloads; unsupported structural edits fail without writing. | Closed with focused verification |

The fast/deep projections are in `internal/world/compiled_symbols.go:22` and
`:48`. Fast refresh retires deep observations after edits or deletions
(`:81`) in the same database transaction as the new fast generation
(`internal/store/local_world.go:243`). The production scanner witness runs through SQLite persistence,
manifest migration, store reopen, byte edits, and removal for the shared
language model (`internal/world/compiled_world_integration_test.go:16`).
The chat deep-scan route accepts compiled file topology and publishes the
C++ declaration witness (`cmd/nerd/chat/compiled_world_scan_test.go:16`).
