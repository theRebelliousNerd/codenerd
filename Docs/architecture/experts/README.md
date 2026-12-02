---
doc-class: shipped-with-future
subsystem: experts
implementation-status: shipped
last-verified: 2026-12-02
verified-against: 072eeb13
supersedes: []
---

# Expert selection measurements

| Gap ID | Required behavior | Exit |
|---|---|---|
| GAP-EXPERTS-01 | Always retract the selection's attempted task and reading facts, even if a batch partially fails. Read a planned step against the file that supplies each import. Publish a task-level reading only when all its candidate files answered, using the strongest evidence among them. | Partial-write fixture leaves no owned facts and a multi-file fixture preserves evidence from the matching file. |

GAP-EXPERTS-01 is implemented. `SelectContext` retracts all attempted owned
rows on return and reports cleanup failures. `readStep` groups import facts
by their target file. It publishes the maximum measurement for a technology
after every candidate file has supplied an in-range response
(`internal/experts/select.go:127`, `:190`). Real-kernel regressions cover a
partially accepted batch and a task whose first target did not supply the
technology (`internal/experts/select_ownership_test.go:85`;
`internal/experts/step_reading_test.go:108`).
