---
doc-class: shipped-with-future
subsystem: kbfill
implementation-status: shipped
last-verified: 2026-12-02
verified-against: 072eeb13
supersedes: []
---

# Knowledge database completeness

| Gap ID | Required behavior | Exit |
|---|---|---|
| GAP-KBFILL-01 | Audit ordinary main-schema tables, including names resembling virtual or SQLite tables. Respect SQLite value types, count whitespace-only text and empty JSON containers as empty, and leave nonempty binary values intact. Compute required and empty counts together per table. | A fixture with FTS shadow tables, similarly named ordinary tables, whitespace text and nonempty blobs reports the exact gaps. |

GAP-KBFILL-01 is implemented. The scanner limits the audit to main-schema
ordinary tables and includes generated columns. Each query aggregates the row
count and required-column gaps, with a bounded group size for wide schemas.
SQLite value types govern text and blob emptiness (`internal/kbfill/kbfill.go:97`,
`:119`, `:211`, `:228`). The regression checks genuine shadow tables, a
prefix collision, a temporary table and generated columns
(`internal/kbfill/audit_edge_test.go:14`).
