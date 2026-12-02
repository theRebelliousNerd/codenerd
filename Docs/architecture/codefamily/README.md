---
doc-class: shipped-with-future
subsystem: codefamily
implementation-status: shipped
last-verified: 2026-12-02
verified-against: 072eeb13
supersedes: []
---

# Code family contracts

| Gap ID | Required behavior | Exit |
|---|---|---|
| GAP-CODEFAMILY-01 | Reject a repeated JSON object field before any family facts are published. A later field cannot silently erase an earlier member, requirement or family. Preserve ordinary JSON whitespace, the current version, and Go's case-insensitive field decoding for an otherwise unambiguous key. | Top-level and family-level fixtures with duplicate fields, including case and escaping variants, fail without facts. |


GAP-CODEFAMILY-01 is implemented. Parsing validates each JSON object's fields
before returning contracts to the boot publisher
(`internal/codefamily/codefamily.go:67`, `:95`;
`internal/system/code_families_boot.go:17`). The regression includes
case-folded and JSON-escaped repetitions
(`internal/codefamily/codefamily_trailing_test.go:27`).

This package's workspace identity check consumes the Go function and method
index (`internal/codefamily/codefamily.go:208`;
`internal/world/structure_elements.go:15`).
