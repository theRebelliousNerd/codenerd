---
doc-class: shipped
subsystem: jsonl
implementation-status: shipped
last-verified: 2026-12-02
supersedes: []
---

# Rotating measurement logs

| Gap ID | Contract | Exit |
|---|---|---|
| GAP-JSONL-01 | Serialize appends and rotation across cooperative writers. Reopen the current file under the lock. A failure leaves the appender usable and only a successful replacement increments the loss counter. | Two separately opened writers rotate without losing a record in the retained generations. A failed rotation can be retried. |
| GAP-JSONL-02 | Recover records by complete line, skipping damaged lines and flagging each affected generation. A resumed append separates an interrupted record from its successor. Reads capture both generations and their lengths under a short lock. | A torn record cannot hide valid later records. A snapshot remains stable across a later rotation. |

The live file may hold one record larger than the rotation threshold. That
record is indivisible. The non-data lock marker persists beside the two
data files and stays separate from their retention budget.

Regression coverage includes `TestIndependentWritersRotateTheCurrentGeneration`,
`TestRotationFailureDoesNotWedgeAppender`,
`TestAppendResynchronizesAfterInterruptedRecord`, and
`TestOpenSnapshotSurvivesRotationAndLaterAppends` in
[`recovery_test.go`](../../../internal/jsonl/recovery_test.go#L39).
