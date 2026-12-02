# core observability

Verified 2026-09-21 against commit `3463477` (`main`). This file answers one
question: what observability does `internal/core` expose, and where does each
signal go? Mechanisms of the kernel itself live in `INTERNALS.md`.

## Failure forensics

- A failed program rebuild is dumped to `debug_program_ERROR.mg` by
  `writeFailedProgramDump` (`internal/core/kernel_eval.go:543-553`). The dump
  concatenates schemas, policy, and learned rules as staged, so it can include
  user overrides — treat it as a support artifact, not a public paste.
- Load-time validation reports through `GetStartupValidationResult`
  (`internal/core/kernel_validation.go:730-740`): rejected vs. healed
  (`healLearnedRules`, `internal/core/kernel_validation.go:557-688`) vs.
  loop-risk (`checkInfiniteLoopRisk`,
  `internal/core/kernel_validation.go:365-478`).

## Derivation inspection

- `TraceQuery` takes each exact typed query result from the kernel store and
  renders one recorded derivation or marks its support unavailable. It works
  without enabling the ground-goal Explain API. The Cortex preserves shard
  query routing, merges equal typed store atoms, and namespaces displayed
  proof IDs by shard.
  See `internal/core/trace.go:18`, `internal/core/kernel_query.go:89`, and
  `internal/core/cortex_kernel_inspect.go:21`.
- `Explain` replays the ground goal's proof slice on demand after
  `EnableProvenance`. Repeated queries reuse a recording from the same
  evaluation. Evaluation settlement invalidates recordings and starts a new
  proof epoch after staged writes become visible. Typed witness verification
  filters out invalid proofs while preserving valid alternatives. See
  `internal/core/kernel_provenance.go:74`, `internal/core/kernel_proof_slice.go:72`,
  and `internal/core/kernel_eval_failure.go:21`.

## Live state reads

- `Query` / `QueryWithBindings` / `QueryCallback`
  (`internal/core/kernel_query.go:24-362`) inspect what holds right now;
  `QueryAll` (`internal/core/kernel_facts.go:791-851`) and `GetDerivedFacts`
  (`internal/core/kernel_facts.go:1083-1134`) cover bulk and derived reads.
- `IsBootGuardActive` (`internal/core/virtual_store.go:395-408`) answers
  whether routing is still globally denied by the boot guard — the first thing
  to check when every action is denied and policy looks correct.
- `UpdateSystemFacts` (`internal/core/kernel_sysfacts.go:24-107`) refreshes
  environment-derived facts, so re-reading after it shows the outside world
  as the kernel currently sees it.

## What is NOT here

- No external metrics exporter exists in the `kernel_*.go` surface; subsystem
  counters stay in-process (see `WIRING-AND-NOT-BUILT.md`).
- Deny paths do not say which stage denied: boot guard, Dreamer block,
  constitution, allowlist, and validator denials are not distinguished in the
  signal the caller gets back.

A proof request identifies exactly one ground atom. The envelope and raw proof
APIs must reject a rule, a multi-statement request, or a variable. A retained
slice may explain a result only when its dependencies can be replayed from
the same evaluation. Live external dependencies require recorded inputs. Until
those inputs are available, report the proof as unavailable.
