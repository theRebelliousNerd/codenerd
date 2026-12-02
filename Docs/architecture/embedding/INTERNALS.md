# embedding — INTERNALS

## Accepted bootstrap context extension (2026-10-02)

**VERIFIED CURRENT — bounded implementation:** `internal/embedding/engine.go#NewEngineWithContext` at line102 and `genai.go#NewGenAIEngineWithContext` at line101 preserve legacy wrappers while using parent-derived constructor/readiness contexts. Real blocked HTTP parent cancellation, optional local-cap/outage fallback and request-scoped retry controls pass `artifact:.corpus-build/runs/all-features-20261002/round6-coldboot-corrected.receipt.json` and focused race `round6-coldboot-race.receipt.json`. These supersede the proposed-not-implemented paragraph for those constructors; full provider qualification and semantic namespace/vector eligibility are not inferred.

**PROPOSED UPLIFT — GAP-EMBEDDING-BOOT-CONTEXT:** add caller-context construction for `engine.go#NewEngine` and provider client creation while preserving compatibility wrappers. Startup readiness/ensure caps inherit the parent; parent cancellation must return its typed cause and close partially acquired owned clients. An alive-parent unavailable optional service may still degrade as documented, and a short local ensure cap must not disable future request-scoped readiness/pulls. Existing model/readiness locking and vector validation stay unchanged. Tests require blocked real HTTP request cancellation, alive-parent fallback, later retry and resource ownership. No live-provider qualification is implied.

> Verified 2026-09-21 against branch `main` working tree.

How the five source files of `internal/embedding` work. For who calls them,
see `WIRING-AND-NOT-BUILT.md`.

## GenAI engine (`internal/embedding/genai.go:35`)

- Single embed: `Embed` (`genai.go:89`) → `embedWithTask` (`genai.go:98`),
  one `Models.EmbedContent` call (`genai.go:124`) with `OutputDimensionality`
  forced to 3072 (`genai.go:115`). There is no retry loop in this path — a
  failed call returns a wrapped error (`genai.go:129`). The result vector is
  validated (`genai.go:142`) by `validateEmbeddingVector` (`engine.go:219`),
  which rejects empty and non-finite vectors.
- Batch: `embedBatchWithTask` (`genai.go:164`) sends ≤100 texts in one
  request (`genai.go:188`); larger slices are chunked (`genai.go:195`) and run
  in parallel under `errgroup` limited to 6 in flight (`genai.go:200`), with
  order preserved through `chunkResults` (`genai.go:198`, `genai.go:226`).
  Each chunk goes through `embedBatchChunk` (`genai.go:253`), which also pins
  3072 dimensions (`genai.go:260`) and validates the whole batch
  (`genai.go:290`) via `validateEmbeddingBatchResponse` (`engine.go:231`).
- `Dimensions` (`genai.go:300`) returns 3072; `Close` (`genai.go:310`) is a
  no-op.

## Ollama engine (`internal/embedding/ollama.go:33`)

- Single embed: `Embed` (`ollama.go:81`) first runs an `EnsureModel` preflight
  whose failure is non-fatal (`ollama.go:87`), then POSTs to `/api/embeddings`
  (`ollama.go:119`) with at most 3 attempts and 300ms doubling backoff
  (`ollama.go:95`, `ollama.go:96`). A 404 naming a missing model triggers
  `invalidateModel` + `EnsureModel` + one retry with the attempt budget reset
  (`ollama.go:162`); 5xx responses are retried (`ollama.go:177`); the decoded
  body is validated (`ollama.go:209`) before return.
- Batch (`OllamaEngine.EmbedBatch`) sends bounded chunks (32 texts / 256 KiB) to
  the native `/api/embed` endpoint (`embedBatchNative`) with `"truncate": false`,
  and falls back to per-text `Embed` for a chunk the server refuses, which
  keeps long-input splitting and pooling. `/api/embed` truncates by default, so
  omitting the field would let an oversized text come back as the vector of its
  opening (`batch_truncation_test.go`).
- Model management: the four-step chain (resolve bare names → prefer an
  installed match → `POST /api/pull` once → ensure-and-retry on 404) is
  documented on the struct (`ollama.go:28`) and implemented by
  `resolveInstalledModel` (`ollama.go:514`),
  `preferInstalledEmbeddingModel` (`ollama.go:572`), `pullTargetFor`
  (`ollama.go:597`), `pullModel` (`ollama.go:442`), and `isModelNotFoundStatus`
  (`ollama.go:499`); once-per-engine state lives in `ensureMu`, `modelReady`,
  `pullAttempted` (`ollama.go:38`). The fallback default is
  `embeddinggemma:300m` (`ollama.go:23`).

## Task selection (`internal/embedding/task_selector.go`)

- `SelectTaskType` (`task_selector.go:36`) maps code→`CODE_RETRIEVAL_QUERY` /
  `RETRIEVAL_DOCUMENT` (`:44`, `:46`), queries→`RETRIEVAL_QUERY` (`:50`),
  questions→`QUESTION_ANSWERING` (`:53`), answers and docs→`RETRIEVAL_DOCUMENT`
  (`:56`), facts→`FACT_VERIFICATION` (`:59`), classification→`CLASSIFICATION`
  (`:62`), clustering→`CLUSTERING` (`:65`), conversation and anything
  unknown→`SEMANTIC_SIMILARITY` (`:71`, `:74`).
- `DetectContentType` (`task_selector.go:84`) trusts metadata first: a
  `content_type` key is returned verbatim with no validation (`:91`), then a
  `type` key is mapped through a fixed table (`:97`). Heuristics apply only
  when metadata says nothing: code on indicator score ≥ 3 (`:137`, `:149`),
  questions on prefix/suffix (`:155`), short informal text as conversation
  (`:163`), doc markers (`:169`), otherwise conversation (`:178`).
- `GetOptimalTaskType` (`task_selector.go:183`) detects (`:186`), then forces
  query-side content to `ContentTypeQuery` except code, classification, and
  clustering (`:187`), then selects (`:194`).

## Ranking and validation (`internal/embedding/engine.go:145`)

- `validateEmbeddingVector` (`engine.go:219`) and
  `validateEmbeddingBatchResponse` (`engine.go:231`, also enforcing uniform
  dimensionality at `:244`) are the shared gates both engines call.

### GAP-EMBEDDING-LEAF-POOLING

Long-input splitting must pool by the rune-weighted sum of all leaf vectors,
normalizing once after the complete split tree. A flat reference with opposing
child directions must match nested splitting. Cosine similarity must reject
non-finite results and clamp rounding error to its documented range.

### GAP-EMBEDDING-BATCH-SHAPE

All chunks of one caller's batch share a vector dimension. A provider's
uniform chunk cannot establish the shape of the returned batch by itself.
The gate checks dimensions across completed chunks without rereading vector
components. A nil provider response is an explicit error.

Both gaps are implemented. The split evaluator accumulates leaf vectors in
one float64 sum and normalizes once. Cosine checks finite magnitudes in the
same pass used for ranking (`internal/embedding/long_input.go:59`, `:76`;
`internal/embedding/math.go:18`). The caller's assembled batch is validated
across all returned GenAI vectors, and the GenAI provider boundary rejects a missing
response (`internal/embedding/engine.go:225`;
`internal/embedding/genai.go:58`; `internal/embedding/ollama.go:335`).
