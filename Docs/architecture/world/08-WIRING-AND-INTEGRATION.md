# world — Wiring and Integration

> Last verified: **2026-07-13**  
> How world is registered and called. No invented routes.

## Boot / system factory

`internal/system/factory.go` constructs:

```go
world.NewScannerWithConfig(world.ScannerConfig{ ... })
```

Scanner lives on boot context for components that need workspace topology.

## HolographicCodeScope bridge

`internal/system/holographic_code_scope.go`:

- Wraps `world.NewFileScope(projectRoot)`
- On `Open`/`Refresh`, calls `world.EnsureDeepFacts` when LocalStore available
- Retracts/loads deep facts into `core.Kernel`
- Implements CodeScope surface VirtualStore expects **without** `core` importing `world`

This is the primary wiring for **deep holographic EDB** during scoped code work.

## Chat session

| File | Wire |
|------|------|
| `session_boot.go` | Builds `world.NewScanner()` for session |
| `helpers_scan.go` | Incremental scan → `ApplyIncrementalResult`; deep Go facts via `EnsureDeepFacts` |
| `process_sync.go` | After edits, apply incremental |
| `process_dream_delegation.go` | Apply incremental post dream work |
| `model_types.go` | Fields `scanner *world.Scanner` |

Steady-state fact freshness for chat **depends on these helpers**, not continuous FS watches inside world itself.

## Init & CLI scan

| File | Wire |
|------|------|
| `internal/init/initializer.go` | Holds `*world.Scanner`, scans during init |
| `cmd/nerd/cmd_init_scan.go` | Explicit scan command path |
| `cmd/nerd/cmd_instruction.go` | ApplyIncrementalResult into cortex kernel |

## Campaign

| File | Wire |
|------|------|
| `cmd/nerd/cmd_campaign.go` | `NewScanner` + `NewHolographicProvider` |
| `internal/campaign/intelligence_gatherer.go` | Same pair for intelligence |
| `internal/campaign/edge_case_detector.go` | Scanner-driven edge cases |
| `cmd/nerd/chat/campaign*.go` | Holographic for assault/campaign UI |
| `internal/shards/system/campaign_runner.go` | Shard-side campaign uses scanner + holographic |

## Live refresh after writes

`internal/system/world_refresh.go` attaches the boot scanner to VirtualStore.
Mutation completions and explicit refresh actions call its incremental path.
`Scanner.Refresh` serializes scan/apply, persists per-file facts, and replaces
superseded kernel rows. Test symbols share that parse pass; no world-ingestor
shard or independent full scan is started. Knowledge fact and link projections
consume the resulting delta. Resident system shards are displayed as services.

## LSP

| File | Wire |
|------|------|
| `cmd/nerd/cmd_mangle_lsp.go` | `world/lsp.NewManager`, Initialize, ServeStdio |
| `lsp/manager.go` | Projects facts for kernel/shards when asked |

Not auto-started on every chat boot; opt-in via CLI / explicit manager use.

## Fact-flow position

```
[world emitters] → Kernel.LoadFacts / Retract*
        → policy derives file_exists, impact, context_priority, …
        → next_action / shards / VirtualStore tools
        → articulation / holographic prompt injection
```

World is **precondition** for high-quality Orient, not part of Act side-effects (except fact load).

## Registration checklist (for new world features)

1. Implement emitter in `internal/world`.
2. Decl predicate in `schemas_world.mg` (or module).
3. Add to `WorldPredicates` if full-replace must clear it.
4. Wire caller (chat helper / scope / campaign / CLI).
5. Persist path if incremental needs DB cache (`store` APIs).
6. Tests at unit + at least one integration caller if boot-critical.

## Accepted orientation refresh integration (`GAP-ORIENT-23`)

World scan callers carry and apply the same orientation result as their world
delta. Current consumers are chat rescan (`cmd/nerd/chat/helpers_scan.go:149`,
`runScan`), delegation freshness
(`cmd/nerd/chat/process_dream_delegation.go:106`, `loadWorkspaceFacts`),
instruction execution (`cmd/nerd/cmd_instruction.go:114`), and boot refresh
(`internal/system/factory.go:1413`, `refreshWorldModelAtBoot`). Each applies
orientation even when the scanner reports no changed source files; the
`IncrementalResult` carries the genuine `orient.RefreshResult`, rather than
reconstructing its facts or running a second refresh.

For a world-Unchanged result, application publishes only the orientation
addition/removal delta and does not retract `SnapshotGlobalPredicates`. A
missing orientation snapshot is explicitly not initialized and permits the
initial scan. Cancellation and other refresh failures follow each caller's
visible error path. The seeded commit/doc-only change, repeat-stability,
missing-snapshot, and cancellation controls are specified under
[`GAP-ORIENT-23`](../orient/03-GAP-ANALYSIS.md).

### Shared structure and orientation readers

`SharedStructureIndex` constructs the query index used by CodeDOM
(`internal/world/structure_shared.go:32`). Caller, callee and text evidence
share its refresh (`internal/world/structure_index.go:617`,
`internal/world/structure_queries.go:119`). The incremental world path still
calls orientation refresh and applies its projection delta
(`internal/world/incremental_scan.go:797`,
`internal/world/orientation_scan_test.go:118`).
