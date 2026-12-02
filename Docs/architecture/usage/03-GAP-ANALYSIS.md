# usage — Gap Analysis

> Last verified: **2026-07-13**; rows marked † re-verified **2026-10-27** against source (see Docs/audits/detailed-usage-wiring-and-verified-efficiency.md, As built).

## Spec vs reality matrix

| Capability | Vision / type surface | Reality in code | Priority |
|------------|----------------------|-----------------|----------|
| Aggregate token totals | Required | **Implemented** (`TotalProject`, `By*`) | — |
| Persist across process restarts | Required | **Implemented** (`Load`/`Save`/`usage.json`) | — |
| Context ambient attach | Required | **Implemented** (`NewContext`/`FromContext`) | — |
| Shard/session attribution | Required | **Implemented** (`WithShardContext` + Track) | — |
| Meter all LLM engines † | Required for trustworthy totals | **Implemented** — every provider adapter reports through `perception.reportUsage` → `usage.RecordFromContext` | — |
| Meter streaming completions † | Vision | **Implemented** — each stream reports once per attempt, before its terminal result | — |
| Raw event history † | Type `UsageEvent` + `UsageData.Events` | **Implemented** — bounded ring behind `WithEventLog` | — |
| Cost estimation † | `TokenCounts.Cost` | **Implemented** — `EstimateCostDetailed` with cache read/write rates; unpriced spend counted in `UnpricedTokens` | — |
| By-shard-name map † | Comment in Track | **Implemented** — `ByShardName` | — |
| UI shows BySession | Stats has map | **UI omits** session table | P2 |
| Atomic file write † | Durability vision | **Implemented** — temp file, fsync, `atomicfile.Replace` | — |
| Debounce correctness | Vision: no lost dirty | Dirty clear race possible | P1 |
| Logging on Load/Save fail | Comment “would log” | **No logging package use** | P2 |
| Cache/reasoning sub-counts with presence † | Accurate token economics | **Implemented** — `types.UsageMetadata` (`Known`, `Partial`), carried to tracker and broker receipt alike; cross-process merge keeps them | — |
| Mangle budget facts | Optional future | **None** (correct non-gap if non-goal) | — |
| Multi-process lock | Fleet vision | **None** | P3 |
| Export CLI verb | Operator vision | No dedicated cobra dump in usage package (UI only) | P3 |

## Priority narratives

### P0 — Incomplete producer coverage (resolved †)

The original finding — one production `Track` site, totals biased toward Z.AI — no longer holds. Every adapter now builds one normalized report per billed attempt and delivers it to both the tracker and the in-flight broker observer. The rationale stands: a producer that skips the report makes operator totals silently wrong, which `TestStreamConformance` and the usage-tracking tests now catch per provider.

### P1 — Persistence races / durability

1. **Dirty re-arm**: while `dirty==true`, additional `Track` calls do not schedule a new timer. After `Save` completes, `dirty` is cleared. A `Track` that lands after the marshal snapshot but before `dirty=false` can leave newer aggregates unsaved until a later Track when dirty is false.  
2. **Non-atomic write**: `os.WriteFile` can leave truncated JSON on crash.  
3. **Unused `autoSaveTimer`**: cannot cancel on process exit; no explicit flush API beyond `Save()`.

### P2 — Incomplete product surface on existing types

Types already advertise Events and Cost. Leaving them empty forever confuses readers and invites “delete unused” mistakes. Either implement bounded event ring + price table **or** document as reserved and keep wiring audit notes.

### P3 — Attribution polish

Shard **name** is read from context but not aggregated. Session table is tracked but not rendered in the TUI page.

## Non-gaps (do not “fix” these)

| Observation | Why it is not a bug |
|-------------|---------------------|
| No Mangle Decl / policy | Package is a sensor, not executive |
| Nil `FromContext` no-op | Intentional ambient pattern |
| Corrupt JSON at boot still returns tracker | Soft-fail keeps agent usable |
| Negative tokens mathematically allowed in `Add` | Documented by tests as mathematical completeness; providers should not send negatives |
| String context keys for shard metadata | Fragile but intentionally shared contract between shards and Track |

## Gap → document pointers

| Gap | See |
|-----|-----|
| Wiring producers | [08-WIRING-AND-INTEGRATION.md](08-WIRING-AND-INTEGRATION.md) |
| Failure modes | [12-FAILURE-MODES.md](12-FAILURE-MODES.md) |
| Backlog | [TODO.md](TODO.md) |
| Design forks | [OPEN-QUESTIONS.md](OPEN-QUESTIONS.md) |

## Required contract: versioned TypeSafe cost estimation

A TypeSafe response naming the documented `jev-1.14.0` must be priced at
$0.042 per million input tokens, with zero output cost, under a reproducible
price version. Source: [TypeSafe models](https://docs.typesafe.ai/models),
verified 2026-10-31. Configured aliases remain unchanged: the response model
identifies the answering version. Moving aliases, missing version identity and
undocumented future versions remain unpriced and must stop mission admission.
Partial/missing usage retains its existing fail-closed behavior. This estimate
is not an invoice or a hard provider billing cap.

| Gap ID | Deficiency | Target | Status | Exit criteria |
|---|---|---|---|---|
| GAP-USAGE-TYPESAFE-PRICE | Jev 1.14 responses have no recorded price, so mission spend becomes unknown. | The versioned estimation contract above. | Closed for the documented exact-version estimate | Pricing and real TypeSafe-client-to-mission fixtures retain reported counts and one versioned charge, admit known below-budget usage, stop known over-budget usage, and refuse alias/future/absent identity. |

Verified by `internal/usage/typesafe_pricing_test.go:8`,
`internal/usage/typesafe_pricing_test.go:25` and
`internal/campaign/recurse_mission_typesafe_price_test.go:28`. Near-match suffixes
are refused as unknown; existing prefix and operator-override behavior remains.

## Price-version hash write lint

The new exact-mode hash marker must add no unchecked-write finding while
preserving the price-version bytes and existing prefix digests. The FNV hash
writer cannot fail; explicitly discard its write result. Exit: the existing
price/mission regressions pass and the usage errcheck report returns to its
pre-existing findings only, without suppressing or changing the linter.

## Mission attempt uncertainty stop

An explicit mission must close its request scope when an admitted attempt has unknown or unpriced spend. Later provider dispatches, including retries and direct judgments, must be refused; already admitted requests receive cancellation. The scope belongs to the caller context, survives nested observer captures and cannot stop another mission or ordinary non-mission requests. Counts reported by already admitted work remain accounted exactly once. Mangle retains the final mission stop judgment and durable state; the scope supplies cancellation and a monotone dispatch interlock, not an alternative policy engine or dollar quota.

| Gap ID | Deficiency | Target | Status | Exit criteria |
|---|---|---|---|---|
| GAP-USAGE-MISSION-ATTEMPT | Unknown is retained but a transport may retry before phase admission. | Context-owned uncertainty stop at each provider dispatch. | Closed locally for detected uncertainty | Offline consumed-request/lost-response fixtures refuse the second mission attempt across transports and direct TypeSafe; unpriced reports close the scope; known reports survive; independent scopes and ordinary retries remain operational under race checks. |

Admission linearizes before dispatch. Already admitted concurrent work may have reached the provider and cancellation cannot prove it was free. Historical missing billing remains unknown. This requirement does not establish per-provider dollar reservations, a hard billing ceiling or complete attribution of optional tools.

The local controls are `internal/campaign/recurse_mission_attempt_stop_test.go:46`,
`internal/campaign/recurse_mission_attempt_stop_test.go:204`,
`internal/campaign/recurse_mission_attempt_stop_test.go:236` and
`internal/usage/attempt_scope_test.go:47`. Historical missing bills, boot before
mission scope installation, CLI engines, independently owned paid tools and
hard per-provider reservations remain outside this bounded result.

## Durable accounting across retries and session retention

| Gap ID | Status | Exit criteria |
|---|---|---|
| GAP-USAGE-RETRY-MERGE | Implemented. The lock is required and the baseline advances after atomic replacement. An explicit Save satisfies the pending flush. | Blocked lock, failed serialization then retry, and immediate follow-up Flush leave peer contributions counted once and avoid unnecessary replacement (`internal/usage/crossprocess_test.go:130` and `internal/usage/durability_test.go:299`). |
| GAP-USAGE-SESSION-PRUNE-MERGE | Implemented. Per-session contributions come from new reports. Retention applies to the merged map and all categories survive folding. | Two writers each crossing the retention boundary leave the session breakdown bounded, with input, output, cached reads and writes, reasoning, incomplete reports and estimated cost reconciled to the project totals (`internal/usage/crossprocess_test.go:188`). |
| GAP-USAGE-ZERO-PARTIAL | Implemented. An interrupted report with a zero lower bound remains a partial report in durable accounting. | The same zero-count partial report reaches the observer, the durable incomplete-report count and the optional event log (`internal/usage/report_test.go:87`). |
| GAP-USAGE-CORRUPT-SNAPSHOT | Implemented. Recovery retains the original bytes at `usage.json.corrupt` before restoring known counts. A different existing backup blocks replacement until the operator moves it aside. | The recovery and conflict regressions check that corrupted peer bytes remain available and a retry preserves pending usage exactly once (`internal/usage/crossprocess_test.go:233`). |
