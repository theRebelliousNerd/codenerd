---
doc-class: shipped-with-future
subsystem: knowledge
implementation-status: shipped
last-verified: 2026-12-02
verified-against: 072eeb13
supersedes: []
---

# Acquired knowledge

| Gap ID | Required behavior | Exit |
|---|---|---|
| GAP-KNOWLEDGE-01 | Each source and subject owns exact canonical row IDs. Publish replacement rows, ownership and attempt receipts in one transaction. Failed storage preserves the last good materialization and receipt. Retain ambiguous legacy rows, but reacquire where ownership or receipt coverage is missing. Embedding remains a postcommit index operation and cannot publish a vector for a retired acquisition row. | Real SQLite fixtures prove same-label sibling preservation, failed insert rollback, missing-materialization recovery, and safe retry. |
| GAP-KNOWLEDGE-02 | Measure receipt coverage separately from fetch success. A missing or unverifiable materialization is retryable and must be named as such. | Deleting one canonically owned atom leaves the historic receipt intact and projects /unmaterialized for that source only. |
| GAP-KNOWLEDGE-03 | Record one consultation's retrieval counts atomically. Compare miss and recovery events by their original timestamps, including within the same second, and keep each event kind's newest time. | An aborted second count leaves neither count, and delayed observations cannot undo the latest miss or recovery. |
| GAP-KNOWLEDGE-04 | Preserve dependency ecosystem and requested pin in research questions. Recognize CRLF paragraph boundaries and count Unicode characters. | A grounded npm fixture asks for its npm package and pin, keeps two complete paragraphs and skips a short Unicode paragraph. |

GAP-KNOWLEDGE-01 and GAP-KNOWLEDGE-02 are implemented. The transaction installs
the canonical row, exact owner and receipt together. Version targets can
prompt reacquisition, and Go documentation rejects a requested pin that the
workspace resolver did not observe (`internal/knowledge/acquire.go:246`;
`internal/knowledge/publication.go:39`, `:65`, `:120`;
`internal/knowledge/sources.go:225`). Old concept-only receipts are reacquired.
A legacy row can be retired when one receipt and one matching producer row
identify it. Ambiguous legacy concepts retain their ambiguity when either
receipt changes (`internal/knowledge/publication.go:22`, `:164`).
Semantic indexing starts after canonical commit, and its insert requires the
canonical row to still exist (`internal/store/knowledge_publication.go:15`;
`internal/store/vector_store.go:132`).

Missing or unverifiable materialization projects as `/unmaterialized`. The recorded
acquisition outcome stays readable. A currently available source
with that status is eligible for repair
(`internal/knowledge/measure.go:41`;
`internal/core/defaults/policy/knowledge_refresh.mg:96`;
`internal/knowledge/publication_test.go:42`). A repository source's empty
query lacks a completeness receipt and retains prior rows
(`internal/knowledge/sources.go:342`;
`internal/knowledge/publication.go:101`).

GAP-KNOWLEDGE-03 is implemented. Retrieval counts for one call commit together.
Miss and recovery writers preserve the latest timestamp for their event type,
and the measurement accepts legacy whole-second timestamps alongside new
fractional timestamps (`internal/knowledge/usage.go:167`, `:223`, `:255`;
`internal/knowledge/measure.go:138`;
`internal/knowledge/publication_test.go:207`).

GAP-KNOWLEDGE-04 is implemented through the grounded source request and
paragraph handling (`internal/knowledge/sources.go:28`, `:90`;
`internal/knowledge/publication_test.go:258`).

### GAP-KNOWLEDGE-05

The scheduled pruner must remove only measured and authorized canonical row
IDs. Rows sharing a concept can have different ages and owners, and the
generation fence establishes recency of an authorization rather than sibling
identity. Keep concept-wide conclusions as summaries. Preserve a legacy
vector with no row ID if another canonical row still carries that same
concept and text. A Cortex refresh fixture must retain both a fresh
same-label sibling and the replacement installed after measurement.
Deliberate retirement is recorded alongside deletion and does not trigger
an unplanned-loss retry. A new demand gap can still reacquire the subject.

### GAP-KNOWLEDGE-06

The refresh report names a subject as refreshed only after at least one
successful acquisition was published. Show failure and empty outcomes as
attempt details. An operation error with no committed outcomes cannot
produce a current-knowledge status. The Cortex fixture must report zero
refreshed subjects when the sole provider fails.

GAP-KNOWLEDGE-05 is implemented. Row age binds to the same primary key that
policy authorizes. The store applies the generation fence, retires associated
vectors, and records deliberate retirement in one transaction. An exact
retired receipt suppresses unplanned-loss retries, while a later miss can
open a demand gap (`internal/core/defaults/policy/knowledge_refresh.mg:40`,
`:124`; `internal/system/knowledge_refresh.go:215`;
`internal/store/local_knowledge_delete.go:228`).
The measured policy fixture, receipt-retirement fixture, and Cortex refresh
fixture exercise the complete row lifecycle
(`internal/knowledge/publication_test.go:274`, `:320`;
`internal/system/knowledge_refresh_prune_test.go:22`).

GAP-KNOWLEDGE-06 is implemented. The runtime report counts a subject only
when a committed source outcome is acquired, and the CLI prints other
attempt outcomes without reporting freshness
(`internal/system/knowledge_refresh.go:181`;
`cmd/nerd/cmd_knowledge.go:80`; `cmd/nerd/cmd_knowledge_refresh_test.go:11`).
