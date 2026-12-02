# 05 — Internal Architecture (perception)

> Last verified: **2026-07-13**

## Component diagram

```
┌──────────────────────────────────────────────────────────────────┐
│                         perception package                         │
│                                                                    │
│  ┌─────────────────────┐   ┌──────────────────────────────────┐  │
│  │ Understanding       │──►│ LLMTransducer                    │  │
│  │ Transducer          │   │  BuildPrompt → Complete → parse  │  │
│  │                     │   │  deriveRouting → assert facts    │  │
│  └──────────┬──────────┘   └──────────────▲───────────────────┘  │
│             │                             │                       │
│             │ semantic matches            │ LLMClient             │
│             ▼                             │                       │
│  ┌─────────────────────┐   ┌──────────────┴───────────────────┐  │
│  │ SemanticClassifier  │   │ Factory: API / CLI              │  │
│  │ embed+learned stores│   │ + classification tier + worker   │  │
│  └──────────┬──────────┘   └──────────────────────────────────┘  │
│             │ facts                                               │
│             ▼                                                     │
│  ┌─────────────────────┐   ┌──────────────────────────────────┐  │
│  │ TaxonomyEngine      │   │ TracingLLMClient + metrics       │  │
│  │ + Consolidation     │   │ ReasoningTrace → learning queue  │  │
│  └─────────────────────┘   └──────────────────────────────────┘  │
│                                                                    │
└──────────────────────────────────────────────────────────────────┘
         │ user_intent / semantic_match / routing facts
         ▼
      core.Kernel / session / chat
```

## Data flow A — Interactive turn (canonical)

```mermaid
sequenceDiagram
  participant U as User/Chat
  participant T as UnderstandingTransducer
  participant S as SemanticClassifier
  participant L as LLMTransducer
  participant C as LLMClient
  participant K as RoutingKernel
  participant M as Cortex Kernel

  U->>T: ParseIntentWithContext(input, history)
  T->>S: Classify(input)
  S->>M: Assert semantic_match*
  S-->>T: []SemanticMatch
  T->>L: Understand(...)
  L->>L: BuildPrompt
  L->>C: CompleteWithSystem
  C-->>L: JSON response
  L->>L: parseResponse + deriveRouting
  L->>K: QueryRouting / AssertRoutingFact
  L-->>T: Understanding
  T->>T: understandingToIntent
  T-->>U: Intent
  U->>M: Intent.ToFact user_intent
```

## Data flow B — Verb corpus path

```
input → getRegexCandidates (≤2000 chars)
      → SemanticClassifier.Classify (facts)
      → TaxonomyEngine.ClassifyInput(candidates)
      → VerbEntry {verb, category, shard, confidence}
      → default /explain @ 0.3
```

## Data flow C — Learning sleep cycle

```
Shard LLM call → TracingLLMClient → ReasoningTrace store
TaxonomyEngine.QueueForLearning(traces)
ConsolidationWorker (async, cap 100)
  → LearnFromInteraction (critic LLM)
  → learned_exemplar fact
  → taxonomy file + optional AddLearnedPattern
```

## Key type relationships

```
UnderstandingEnvelope
  └── Understanding
        ├── Scope
        ├── Signals
        ├── SuggestedApproach   (LLM)
        └── *Routing            (harness)

Intent  ◄── understandingToIntent(Understanding)
  └── ToFact() → core.Fact user_intent

SemanticMatch ──► prompt exemplars + semantic_match facts
VerbEntry ──► regex/synonym candidates
```

## State machines / lifecycle

### UnderstandingTransducer

| State | Behavior |
|-------|----------|
| Constructed | holds client; thinking is read from the client by `LLMTransducer.methodPlan` |
| First Parse | `initialize` loads prompt, builds LLMTransducer |
| Per turn | semantic → understand → convert; cache lastUnderstanding |
| Kernel set | `SetKernel` installs `RealKernelRouter` |

### SemanticClassifier

| State | Behavior |
|-------|----------|
| Full | both stores + embed engine |
| Degraded | nil engine/stores; Classify returns empty |
| Closed | `CloseSharedSemanticClassifier` |

### ConsolidationWorker

| State | Behavior |
|-------|----------|
| Started | goroutine select on queue/quit |
| Enqueue | non-blocking; drop if full |
| Stop | once; drain then exit |

### Provider client session

Most clients are **stateless per call** except:

- Anthropic system cache enable flag  
- ZAI semaphore  
- Gemini thinking/tool last-call metrics  
- CLI process invocations  

## Concurrency notes

- `verbCorpusMu` protects corpus slice.  
- TaxonomyEngine `mu` for schema/workspace.  
- Semantic stores use RWMutex.  
- TracingLLMClient mu for shard context.  
- Shared HTTP transport is process-wide (safe for concurrent use).  
- Break tests include verb corpus data race scenarios.

## Extension points

| Hook | Use |
|------|-----|
| `PromptAssembler` | JIT system prompt for classifier |
| `RoutingKernel` / `KernelAsserter` | Mangle routing |
| `TraceStore` | Persist interaction audit records |
| `ProviderConfig.Engine` | Subscription backends |
| `Worker` config block | Cheap secondary model |
| Optional interfaces | ThinkingProvider, schemaCapableClient, DisableSemaphore |

### Bounded classification assembly and taxonomy projection

The common classifier prompt bounds the current request and every optional
metadata field, including brief, running work, editor path, and learned intent
metadata. Keep the existing whole-turn history policy and omission notice.
History selection retains only the chosen suffix in memory.

Taxonomy projection reads each relation once and groups witnesses by verb
before constructing the sorted corpus. A configured-store read failure
propagates from taxonomy inference and cannot be scored as an empty census.

Classification chooses the final attempted top-level JSON container. Preamble
and Markdown framing may precede a complete final root. A malformed or
unfinished final root yields a typed invalid-response outcome without reading
a child object or reverting to an earlier example. The general JSON extractor
retains its separate compatibility profile.
Root and understanding members are unique after JSON escape decoding and
case folding, using the same object field reader as visible output tracing.

Read the durable taxonomy before retiring the last successful view. Assert
the captured taxonomy and the current classification witnesses together.
The latest classification debug record becomes empty when the invocation
produced no admitted understanding.

### OpenRouter send spacing

The client admits OpenRouter HTTP attempts at least 100 ms apart at the
transport boundary. Text, stream setup, tool generation and retries share
that boundary. Cancellation during a pacing wait returns the context cause
before entering usage-attempt accounting. Server arrivals also depend on
network latency.
