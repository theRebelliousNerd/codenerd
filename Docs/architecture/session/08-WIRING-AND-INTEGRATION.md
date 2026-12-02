# 08 — Wiring and Integration: session

## Critic diagnostic stop boundary

`verifyAndUpliftWithCritic` owns optional Go and language-server grounding before
the review. It checks explicit owner stop at entry, between diagnostic stages
and before review dispatch (`internal/session/build_verify.go:941`). Both runners
derive a positive diagnostic budget that ignores only the soft caller deadline,
then follows direct cancellation and the separately recorded owner channel
(`internal/session/build_verify.go:1262`). Stdio cleanup closes canceled
transports and joins closure; successful requests use bounded polite shutdown
(`:1297`). The real protocol fixture and scripted critic drive these production
functions with no provider dependency (`internal/session/diagnostic_owner_test.go:68`,
`:133`). The gap contract and coverage boundary are
`GAP-SESSION-CRITIC-DIAGNOSTIC-OWNER-STOP` in `03-GAP-ANALYSIS.md`.

> Last verified: 2026-07-13

## 1. Cortex boot path (primary)

Location: `internal/system/factory.go` → `initFinalExecutors`.

```
BootCortexWithConfig
  → … kernel, VS, perception, JIT …
  → initFinalExecutors
       sessionKernel  := sessionKernelAdapter{kernel}
       sessionVS      := sessionVirtualStoreAdapter{vs}
       sessionLLM     := sessionLLMAdapter{workerOrMainLLM}
       configFactory  := prompt.NewDefaultConfigFactory()
       sessionExecutor := session.NewExecutor(...)
       if localDB != nil { SetSessionPersister(localDB) }
       sessionSpawner  := session.NewSpawner(..., DefaultSpawnerConfig())
       taskExecutor    := session.NewJITExecutor(executor, spawner, transducer)
       virtualStore.SetTaskExecutor(&taskDelegatorAdapter{executor: taskExecutor})
  → Cortex{ TaskExecutor, SessionExecutor, SessionSpawner, ... }
```

Notes:

- Task LLM may be `shardLLMClient` (worker) when configured, not the TUI main client.  
- Log: `JITExecutor wired in BootCortex` on CategorySession.  
- Token budget currently DefaultSpawnerConfig unless higher layer mutates SetConfig (verify callers when changing).

## 2. Cortex task API

`Cortex` methods (same file) route non-special cases through `TaskExecutor.Execute` / `ExecuteWithContext` with `session.TaskRequest{IntentVerb, Task}`.

Nil TaskExecutor → error path (must be wired).

## 3. VirtualStore task delegation

`SetTaskExecutor` on VirtualStore receives `taskDelegatorAdapter` so RouteAction / internal delegation can call session tasks without importing session cycles incorrectly.

## 4. Chat TUI wiring

| File | Role |
|------|------|
| `cmd/nerd/chat/session_boot.go` | Boots system; session types available on model |
| `cmd/nerd/chat/session_boot_helpers.go` | Helpers around session components |
| `cmd/nerd/chat/session_adapters.go` | Adapters |
| `cmd/nerd/chat/delegation.go` | Migration notes ShardManager → TaskExecutor |
| `cmd/nerd/chat/delegation_routing.go` | `shardTypeToTaskRequest` → `session.TaskRequest` |
| `cmd/nerd/chat/model_types.go` | Holds session-related fields |

Interactive user turns may still use broader chat process pipelines; delegated coding work funnels TaskExecutor.

## 5. Campaign wiring (secondary assembly) — historical

Corrected 2026-09-25: `cmd/nerd/cmd_campaign.go` no longer constructs a session
stack; `session.NewExecutor`, `NewSpawner` and `NewJITExecutor` are called only
in `internal/system/factory.go`. The text below describes the old shape.

`cmd/nerd/cmd_campaign.go` constructs a **local** session stack:

```
session.NewExecutor(...)
session.NewSpawner(..., DefaultSpawnerConfig())
session.NewJITExecutor(...)
virtualStore.SetTaskExecutor(campaignTaskDelegatorAdapter)
shards.NewConsultationManager(campaignTaskExecutorConsultationSpawner)
```

Also used when building orchestrator configs with `TaskExecutor` field.

**Risk:** campaign path may drift from Cortex `initFinalExecutors` (persister, ouroboros registry, token budgets). Audit both when changing constructor signatures.

## 6. Consultation spawn

`JITExecutor.SpawnConsultation(ctx, specialistName, task)` builds:

```go
TaskRequest{ IntentVerb: "/consult/" + specialistName, Task: task }
```

and async-spawns via internal helper. Consultation manager depends on this seam.
Manager admission checks cancellation before starting a new computation
(`internal/consultation/manager.go:65`). Completed receipts can still reach
consumers when completion and cancellation coincide.

The chat values-answer path calls the deliberation service on the saved thread.
It adopts the selection only when the service reports `ready`. Exact replay
checks the question's recorded workspace digest before reasserting its round
(`cmd/nerd/chat/deliberation.go:70` and `internal/deliberation/service.go:86`).

## 7. Interactive executive gate wiring

Session does **not** register the gate. It type-asserts:

```go
if gate, ok := e.virtualStore.(InteractiveExecutiveGate); ok && gate != nil { ... }
```

Production requires `*core.VirtualStore` (or adapter exposing methods) on the executor’s `virtualStore` field. The system adapter asserts the interface at compile time (`var _ session.InteractiveExecutiveGate = (*sessionVirtualStoreAdapter)(nil)`), and an executor without the gate refuses every non-read effect ("mandatory executive gate unavailable") rather than no-oping. (Corrected 2026-09-25.)

## 7b. LLM client capability forwarding (2026-09-25)

The session LLM is `sessionLLMAdapter` over `ScheduledLLMCall` over
`TracingLLMClient` over the broker wrapper. The adapter always claims
`ToolResultsProvider`, so the Piggyback answer (`ShouldUsePiggybackTools`) is
the only thing that keeps an envelope-only client off the native path; every
layer forwards it (`TestSessionAdapterReportsAnEnvelopeOnlyEngineThroughTheProductionChain`).

## 8. Ouroboros registry

`SetOuroborosRegistry` must be called by a higher layer after tools are generated/registered. Session only stores and uses it. If unset, modular tools still work; generated tools absent from catalog.

## 9. Perception learning hook

When `perception.SharedTaxonomy != nil`, each Process queues a `ReasoningTrace`. Wiring of SharedTaxonomy is outside session.

## 10. Verification package

`internal/verification/verifier.go` imports session — treat as secondary consumer; confirm expectations when changing ExecutionResult or TaskExecutor.

## 11. E2E wiring proofs

| Test area | Path pattern |
|-----------|--------------|
| Clean loop | `tests/e2e/session_clean_loop_integration_test.go` |
| Kernel | `session_executor_kernel_integration_test.go` |
| Context isolation | `session_context_isolation_test.go` |
| VS+Kernel | `SessionExecutor_VirtualStore_Kernel_integration_test.go` |
| Orchestrator | `orchestrator_executor_*` |
| Campaign | `campaign_session_integration_test.go` |
| Piggyback | `piggyback_executor_full_boundary_test.go` |
| Safety fallback | `tool_safety_fallback_config_test.go` |

## 12. Integration checklist for new features

1. Who constructs Executor? (Cortex / campaign / test)  
2. Is TaskExecutor required on Cortex?  
3. Does VS adapter implement InteractiveExecutiveGate?  
4. Is Ouroboros registry set when generation is on?  
5. Are e2e tests updated for new spawn/process semantics?  
