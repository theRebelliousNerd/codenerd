# retrieval — Gap Analysis

## GAP-RETRIEVAL-TIER3-MEMBERSHIP

Import expansion must use the same workspace membership authority as mention
resolution and keyword scans. An existing import target does not establish
membership: explicit world exclusions, Git ignores and reserved directories
must still reject it. Apply membership before spending Tier-3 capacity and
before Go's per-package file cap; excluded small files must not crowd out
eligible package sources. Refuse import expansion if membership is unavailable.
Retain language resolution, deterministic package ordering, duplicate suppression
and existing budgets. Membership is independent of relevance: valid neighbors
remain Tier-3 EDB evidence at score 50, while the kernel alone decides whether
they enter the rendered brief at the configured relevance floor.

Exit: real filesystem fixtures through BuildContext and the production
TaskRetriever/SeedIssueFacts/kernel/RenderBrief path show no excluded neighbor
in asserted tier facts at either the default or lowered floor. Valid neighbors
survive, including behind more than three excluded smaller Go files. Controls
cover all four supported language families and cancellation/empty capacity.
Status: implemented for Go, Python, TypeScript/JavaScript and Rust import
expansion. `expandImportGraph` obtains one refreshed membership before expansion
(`internal/retrieval/tiered_context.go:451`), and the shared resolver checks
seeds and targets before selection (`:506`). Go admits the package directory
before listing it and filters source files before its three-file cap
(`internal/retrieval/go_imports.go:167`). Production-path regressions inspect
real kernel facts and rendered briefs at both relevance floors
(`internal/retrieval/tier3_membership_test.go:79`), with a tight tier budget
(`:130`), Git ignores, explicit tracked exclusions and unavailable-authority
controls (`internal/retrieval/tier3_membership_controls_test.go:16`, `:56`).
This closes membership admission for Tier 3; it does not add new import
resolution features, change relevance policy or establish resolver-level
mid-operation cancellation or Tier-3 completeness reporting.

> Last verified: **2026-07-13**
> Method: vision (§01) × current state (§02) × wiring evidence

> **Status, 2026-09-25.** This matrix predates the wiring. Every row is closed
> or decided: search runs in the chat seed and, since `216b818`, on every
> session-executor turn the kernel wants it for; ranked candidates and all four
> tiers reach the EDB; T1 mentions resolve under the workspace; T3 covers Go,
> Python, TS/JS and Rust (`25ec827`); T4 takes the embedding engine; binary and
> large files are skipped; the ripgrep backend and metrics exist; the dead T2
> call is gone; `SparseRetriever.mu` guards the invalidation cursor;
> `issue_context` is asserted. The per-workDir inverted index (P2.8) is
> declined without a measurement. See `TODO.md` for the per-item evidence.

## 1. Spec vs reality matrix

| Capability | Vision | Reality | Gap severity |
|------------|--------|---------|--------------|
| Keyword extraction from issues | Required | Implemented + chat-seeded | **None** (quality can improve) |
| Sparse FS keyword search | Required | Implemented | **Wiring** (not called in agent loop) |
| Ranked candidates → EDB | Required | Decls exist; no producer from search | **High** |
| Tiered context T1 | Required | Builder + partial seed of mentioned files | **Medium** (seed skips resolve-under-workDir) |
| Tiered context T2–T4 → EDB | Required | Builder only in tests | **High** |
| Multi-lang import expand | Target | Python only | **Medium** |
| Embedding T4 | Target | Placeholder heuristic | **High** (for hybrid RAG) |
| Boot integration | Required | Constructs retriever only | **High** |
| Observability metrics | Target | Printf-style Context logs | **Low–Medium** |
| Index / incremental scan | Scale target | Full walk each keyword | **Medium** |
| Binary/large-file skip | Safety | Not implemented | **Medium** |
| Comment accuracy (ripgrep) | Hygiene | Stale | **Low** |
| Dead T2 empty FindRelevantFiles | Hygiene | Present | **Low** |
| Use of `SparseRetriever.mu` | Internal consistency | Field unused | **Low** |
| Assert `issue_context` summary | Schema | Not produced | **Low–Medium** |

## 2. Prioritized remediation

### P0 — Make retrieval executive-visible

1. **Wire search into seed or session executor**  
   After `ExtractKeywords`, run `FindRelevantFiles` or `BuildContext` under timeout; assert:
   - `keyword_hit` / `candidate_file`
   - `tiered_context_file` for T2–T4 (with real resolved paths)
   - optional `issue_context` summary  
   Call sites: `cmd/nerd/chat/process_seed.go` and/or clean-loop session path.

2. **Resolve dormant `Model.Retriever`**  
   Either (a) use it for the wire above, or (b) remove field + boot construction with wiring audit note. Prefer (a).

### P1 — Quality & hybrid

3. Fix `searchKeywordFiles` to drop empty `FindRelevantFiles(ctx, "", …)`.  
4. Implement embedding-backed T4 when `embedding.Engine` available (inject, don’t hard-import if possible).  
5. Add Go import graph expander for T3.  
6. Cap max file size / skip binary sniff.

### P2 — Scale & polish

7. Optional: real `rg` subprocess backend behind interface (justify or delete `parseRipgrepOutput`).  
8. Per-workDir inverted index / mtime cache for multi-turn sessions.  
9. Structured metrics (cache hit rate, files walked, elapsed).  
10. Align comments/tests naming with native scan.

## 3. Non-gaps (do not “fix” these)

| Observation | Why not a gap |
|-------------|----------------|
| No Mangle files inside package | By design — pure transduction library |
| No VirtualStore routes | Retrieval is not an action executor |
| No prompt atoms in package | JIT atoms live under `internal/prompt/` |
| Default scanner is non-SIMD | Correct default; SIMD optional |
| Integration tests behind build tag | Intentional cost control |

## 4. Wiring-audit caution

Before deleting any “unused” type (`TieredContextBuilder`, `parseRipgrepOutput`, `Model.Retriever`):

1. Grep chat boot, process_seed, schemas, context compressor, campaign/SWE paths.
2. Prefer completing the producer pipeline over deletion.
3. Schemas already expect richer facts than producers emit — that is a **wire gap**, not dead schema.

## 5. Dependency gaps (cross-package)

| Peer | Gap |
|------|-----|
| `internal/context` | Consumes facts that sparse search never asserts |
| `internal/embedding` | No interface handoff for T4 |
| `internal/session` | Clean loop does not call retrieval package |
| `cmd/nerd/chat` | Seed uses extract only |

## 6. Risk if gaps remain

- Agent “knows” mentioned files from text but **does not evidence** other relevant files via search.
- Operators believe sparse retriever is active (boot log line) when it is idle.
- Activation engine underfed → weaker issue-aware context selection.


## Required contract: Same-second cache invalidation

Every distinct file_written fact must invalidate cached keyword hits even when multiple writes share the Unix-second timestamp. Exact duplicate replay remains idempotent. Event identity must include path/hash/content identity rather than relying solely on time.

| Gap ID | Capability | Current state / deficiency | Target | Severity | Phase | Dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-RETRIEVAL-EVENT-IDENTITY | Same-second cache invalidation | `SparseRetriever.InvalidateFromKernel` tracks unseen write identities at the timestamp boundary and serializes cursor advancement (`internal/retrieval/invalidation.go:92`). | Required contract above | P1 | Implemented; focused tests passed; aggregate verification pending | Existing package interfaces | Real-kernel equal-timestamp different-hash events each invalidate a repopulated cache; exact duplicate event replay does not invalidate again. |

**Verified current:** `TestInvalidateFromKernel_WhenAnotherWriteSharesTheTimestamp_ShouldDropCachedHits` (`internal/retrieval/wiring_test.go:68`) passes with replay-idempotence controls in the full retrieval package suite.

## Required contract: Go module declaration identity

Tier 3 must resolve the workspace module's decoded semantic path identically for
ordinary, double-quoted and parenthesized `module` declarations. Parse the root
`go.mod` with the existing `golang.org/x/mod/modfile` grammar parser, using lax
parsing to tolerate unrelated future directives. A missing, unreadable or invalid
manifest supplies no module identity. Preserve the per-builder cache, local-only
import resolution, package/file caps, cancellation and deduplication. This does
not add dependency, nested-module or `go.work` resolution.

Go measures the path and import neighbors; Mangle still determines retrieval
admission and brief selection. Import neighbors retain score 50. At the default
brief floor 60 they remain retrieval evidence without becoming brief entries;
an explicit floor 50 admits them through the existing policy.

| Gap ID | Deficiency | Target and exit criterion | State |
|---|---|---|---|
| GAP-RETRIEVAL-MODULE-IDENTITY | The former single-token regex retained quotes or captured `(` and lost same-module neighbors. | Equivalent declaration spellings yield the same selected neighbor and `tiered_context_file`; a real session turn receives the neighbor at floor 50 and excludes it at floor 60. Missing/malformed, external, stdlib and cache controls hold. | Implemented; focused verification and race checks passed. |

| Gap ID | Capability | Current state / deficiency | Target | Severity | Phase | Dependencies | Exit criteria |
|---|---|---|---|---|---|---|---|
| GAP-RETRIEVAL-DELTA-GENERATION | Coherent keyword cache maintenance | A native delta could modify a replacement entry and pending entries stayed readable (`bcd905a2:internal/retrieval/keyword_cache.go:148`). | Keyword cache generation contract in [Internal Architecture](05-INTERNAL-ARCHITECTURE.md#keyword-cache-generation-contract) | P1 | Closed with package verification | Existing keyword outcome policy | Deterministic tests prove pending entries miss, obsolete deltas cannot overwrite replacements, and an invalidated search emits no previous-generation hits. |
| GAP-RETRIEVAL-KEYWORD-SOURCE-IDENTITY | Exact path identity and source coordinates | Delta matching used case-insensitive suffix aliases and the scanner reported folded-string offsets as original byte offsets (`bcd905a2:internal/retrieval/invalidation.go:48`, `bcd905a2:internal/retrieval/scan_native.go:157`). | [Keyword source identity](05-INTERNAL-ARCHITECTURE.md#keyword-source-identity) | P1 | Closed with package verification | Native scanner and shared cache | Native searches retain unrelated hits after same-suffix or case-distinct edits and return the original line, context and byte column around length-changing Unicode folds. |

Coverage includes pending reads, same-key replacement in the same domain, a
new domain, and a real-kernel caveat for superseded scan evidence
(`internal/retrieval/invalidation_test.go:325`, `:377`). Native scan regressions
cover nested paths, case distinctions, and original byte columns
(`internal/retrieval/invalidation_test.go:426`,
`internal/retrieval/sparse_search_test.go:219`). The case-alias control runs
when the fixture volume uses case-insensitive lookup
(`internal/retrieval/invalidation_test.go:472`).
