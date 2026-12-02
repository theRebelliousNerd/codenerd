# Documentation declaration evidence

## GAP-DOCDECL-PACKAGE-SNAPSHOT

A package-qualified Go citation must resolve within the named package clause,
even when one directory contains multiple packages. Re-observing a source file
replaces its earlier sites and clears resolved parse errors. Build constraints
and source positions describe the same bytes parsed for declarations, including
when callers ask the index to read the file itself. Citation evidence uses
physical file lines so a line directive cannot relocate it.

The declaration registry and lookup are in `internal/docdecl/docdecl.go:88`
and `:216`. The citation CLI verifies file-backed build constraints and
physical line numbers in `cmd/tools/audit_doc_citations/coverage_gap_test.go`.

## GAP-DOCDECL-COMPLETE-PATHS

When two recognized extensions share a prefix, a citation binds the complete
filename. A backup suffix cannot turn a different file into a valid citation.
