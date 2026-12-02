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

## GAP-CODEFAMILY-MEMBER-OBSERVATION

Member validation uses the runtime CodeDOM function identity, including
declarations in sibling files and repeated declarations that share a
runtime ref. A structural display suffix does not turn a colliding runtime
identity into an exact member. An incomplete Go census cannot establish
unresolved members. A completed recheck replaces the previous diagnostics
as one kernel transaction.

The boot validator uses `internal/world/structure_elements.go` for exact
runtime refs and replaces diagnostics at
`internal/system/code_families_boot.go:40`. The real-kernel witness is
`internal/system/code_families_boot_test.go:50`.
