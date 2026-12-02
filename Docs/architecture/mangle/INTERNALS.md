## GAP-MANGLE-PARSER-WAIT-CANCELLATION

The process-wide ANTLR lock remains mandatory for both unit and atom parsing.
An atom query owned by a context must be able to stop waiting for another
parser owner, without releasing that owner's lock, entering the unsafe parser,
or detaching a worker. Ordinary parsing retains its blocking serialized API,
full-input validation and exact atom semantics. Cancellation does not preempt an
already running upstream parse. Exit: hold a unit reader inside the real parser,
cancel atom waiters, prove the owner remains exclusive, and verify successful,
malformed, trailing-input and concurrent parser controls under the race detector.
Atom validation must also accept an integral float spelling such as `0.0`,
which the parsed term prints the same way as `0`. Accept a noncanonical spelling
only if a whole-unit parse yields exactly the same typed atom as a single fact.

Status: implemented. `ParseAtomContext` uses the same serialized parser for its
whole-input check (`internal/mangle/parse_lock.go:53`, `:75`). The engine query
and tracer call it through their context-owned shape parser
(`internal/mangle/engine.go:1332`; `internal/mangle/proof_tree.go:100`). The
entry-point deadline regression holds the parser lock while both calls time
out (`internal/mangle/engine_query_context_test.go:146`).

# mangle internals — how the package works

Verified 2026-09-21 against commit `0f7253b`. Every section cites the code it
describes; anything without a citation is the author's inference, not the code.

## Engine lifecycle (`engine.go`, 1,410 lines)

### Querying a completed fixpoint

GAP-MANGLE-QUERY-FIXPOINT: Use the successfully evaluated store as the
answer to a query while the program and inputs are unchanged. Replaying rules
through the top-down query evaluator duplicates materialized work and can
interpret rules differently from fixpoint evaluation. Preserve the existing
deferred-query path after a schema change, mutation or clear and for predicates
explicitly declared deferred. Compute each answer's sort key once.
Use constant arguments for indexed reads and require ground rule answers.
Deduplication, repeated variables and asserted-row retention compare typed
atoms, including a number and a float that print the same way.

Exit: a query against a completed fixpoint returns its matching rows without
scanning their rule premises. An aggregate query returns its materialized ground
row. The ordinary query still reaches the premise store when evaluation was
deferred. Cover the Clear and failed-mutation contracts with their existing
regression suites.

Status: implemented. `Query` tests derived-read readiness and reuses a complete
store. It schedules top-down rule evaluation only when materialization is pending
or the queried predicate declares `deferred()` (`internal/mangle/engine.go:984`,
`:991`, `:1102`). Stored queries pass constant arguments to the index. The
top-down callback discards non-ground answers (`:1096`, `:1102`, `:1309`).
Typed stores and exact term equality preserve distinct answers and asserted
rows (`:1088`, `:1419`; `internal/mangle/engine_rederive.go:220`, `:236`). The
result sorter formats each binding once (`internal/mangle/engine.go:1053`,
`:1069`).
`TestQueryFixpoint_UsesCompletedStore` checks result values and premise scan
counts (`internal/mangle/engine_query_fixpoint_test.go:24`).

### Failed mutation and derived-read readiness

GAP-MANGLE-FAILED-BATCH-READINESS: an insertion/replacement failure or cancellation
may retain its accepted mutation prefix. Keep that documented non-transactional
behavior, but do not expose old or partially evaluated rule conclusions as a
current materialization. After a failed mutation with pending base changes, or any
failed evaluation, error-returning engine reads of rule-head predicates must
report unready state and the original cause. Errorless compatibility wrappers
yield no rows. Base-only reads remain available so callers can inspect accepted
facts. Only successful evaluation/recomputation, or explicit Clear/Reset, may
remove the failure state; an empty batch or configuration toggle must not do so.

Keep ordinary successful manual/deferred evaluation behavior, base assertions
into rule-head predicates, gas limits, schema validation and all permission gates.
The proof tracer gates rule-head queries on the same readiness check and
invalidates its cache when the source revision changes
(`internal/mangle/proof_snapshot.go:39`; `internal/mangle/proof_tree.go:89`).

Exit: real-engine negation and gas-limit fixtures fail before the repair across
query, stored-row, spelling and iterator read surfaces; accepted prefixes survive,
rejected-before-mutation controls stay usable, recovery is exact, and concurrent
readers cannot observe a stale successful answer after the failed writer unlocks.
Status: implemented for engine-owned read APIs. `markFailedMutationLocked`
(`internal/mangle/engine_rederive.go:150`) retains a failure cause when base
changes are pending; an unevaluated schema alone does not poison a rejected first
insert. Batch, persistence-hydration, file-replacement and control-replacement
insertion failures enter this path (`internal/mangle/engine.go:442`, `:503`,
`:545`, `:614`). Evaluation failure also records its cause and forces a full
rule-head rebuild on recovery (`internal/mangle/engine_rederive.go:200`).

`derivedReadErrorLocked` (`internal/mangle/engine_rederive.go:160`) checks rule-head
membership under the engine lock. `Query`, `GetFacts` and `AtomStrings` call it
before reading (`internal/mangle/engine.go:925`, `:1086`, `:1119`); `QueryFacts`,
`GetFactsSeq` and `EvaluateRule` delegate to `GetFacts` (`:1450`, `:1484`, `:1501`).
The sentinel `ErrDerivedStateNotReady` wraps the failure cause, so callers can
recognize both with `errors.Is`. Errorless wrappers cannot distinguish this state
from an empty result; callers requiring readiness must use error-returning APIs.
Successful evaluation clears the latch (`internal/mangle/engine_rederive.go:201`),
as do explicit `Clear` and `Reset` (`internal/mangle/engine.go:1164`, `:1206`).

Real-engine regressions cover retained prefixes, cancellation, replacements,
gas-limit failure and exact recovery (`internal/mangle/engine_readiness_test.go:75`,
`:141`). Controls cover unchanged-state rejection (`:175`), concurrent readers,
reset, successful deferred mode, asserted rule-head bases and automatic recovery
(`internal/mangle/engine_readiness_controls_test.go:30`, `:86`, `:116`, `:135`,
`:166`). Hydration has its own failure and successful/manual controls
(`internal/mangle/engine_readiness_hydration_test.go:8`). This closes the named
failure-readiness gap; it does not change successful deferred snapshots or
independently cached client results.

`NewEngine` (`engine.go:152-163`) takes a `Config` (`engine.go:34-52`) and
returns a store with an empty program: no schemas, no facts, no derivations.
`LoadSchema` / `LoadSchemaString` (`engine.go:285-317`) add source text and call
`rebuildProgramLocked` (`engine.go:320-377`), which re-parses the whole program
and re-derives. `WarmFromPersistence` (`engine.go:380-421`) replays stored facts
without re-parsing.

`AddFact` / `AddFacts` / `AddFactsContext` (`engine.go:424-486`) insert base
facts through `insertFactLocked` (`engine.go:630-656`), which converts each
value with `convertValueToTypedTerm` (`engine.go:735-864`) and may trigger
evaluation. `ReplaceFactsForFile` and its hash variant (`engine.go:489-496`)
delegate to `replaceFactsForFileImpl` (`engine.go:499-537`); `ReplaceControlFacts`
(`engine.go:572-601`) swaps every base fact of the named predicates at once.
`PushFact` (`engine.go:1332-1334`) is the append path the session uses for
streamed facts.

Evaluation is `evalWithGasLimit` (`engine.go:220-267`), which runs the
upstream fixpoint and then caps the derived set. The two entry points differ
in what they promise: `RecomputeRules` (`engine.go:180-215`) re-runs
derivation without touching the store; `Evaluate` (`engine.go:550-558`)
re-runs derivation as a named operation and returns `errNoSchemas` when no
program is loaded — the name suggests a fuller pipeline than the one line it
contains, but both funnel into `evalWithGasLimit` (556). `EvaluateRule`
(`engine.go:1407-1409`), a single-rule evaluation helper, closes the file.

`Query` requires a declaration of the queried predicate, parses with the caller's
context, applies constants and repeated-variable constraints, and sorts accepted
rows (`internal/mangle/engine.go:961`, `:977`, `:1082`, `:1114`). The top-down
path unions fresh derivations with the stored rows for a deferred query
(`internal/mangle/engine.go:1102`). The read-only surface is
`GetFacts` (`engine.go:1019-1047`), `QueryFacts` (`engine.go:1340-1371`),
`GetFactsSeq` (`engine.go:1374-1404`), `AtomStrings` (`engine.go:1054-1071`),
`GetStats` (`engine.go:1074-1094`), and `GetProgramInfo` (`engine.go:1153-1157`);
`Clear` / `Reset` / `Close` (`engine.go:1097-1149`) tear down in that order.

## Validation gates (`schema_validator.go`, 598 lines)

`NewSchemaValidator` (`schema_validator.go:35-42`) starts empty.
`LoadDeclaredPredicates` (`schema_validator.go:45-61`) scans source text for
`Decl` forms via `extractDeclsFromText` (`schema_validator.go:64-82`, with the
`balancedArgs` paren matcher at 86-99) and records arities; head predicates
found without a `Decl` come from `extractHeadPredicatesFromText` (103-116).

`ValidateRule` (`schema_validator.go:125-156`) is the per-rule entry point.
`ValidateLearnedRule` (`schema_validator.go:164-208`) adds the learned-rule
gates on top: reject heads in `forbiddenLearnedHeads` (174-177), atom-syntax
check on whatever sits in head position even when the head regex misses
(185-189), require a `Decl` for learned *facts* while letting learned *rules*
derive new predicates (197-199), validate head arity against the schema (202),
then delegate to `ValidateRule` (207). Arity counting is quote- and
nesting-aware (`countTopLevelArgs`, 283-309). `HotLoadRule`
(`schema_validator.go:212-224`) parses the candidate with `ParseUnit` (220),
auto-appends a missing trailing period (217-219), and runs
`ValidateLearnedRule` (223) — all in-process. There is no sandbox here; the
sandbox belongs to the kernel path described in WIRING-AND-NOT-BUILT.md.
`ValidateRules` (409-423) and `ValidateProgram` (446-483) are the batch forms;
`unsourcedPremisePredicates` (488-513) reports body predicates with no
producer. Introspection is `IsDeclared` (561-563), `GetDeclaredPredicates`
(566-568), `GetArity` (571-576), `CheckArity` (580-591), and
`SetPredicateArity` (595-597).

## Grammar and repair (`grammar.go`, 794 lines)

`AtomValidator.loadCorePredicates` (`grammar.go:90-238`) and
`loadCoreNameConstants` (`grammar.go:303-387`) hard-code the known predicate
and `/name` shapes; `UpdateFromProgramInfo` (`grammar.go:243-272`) extends
them from the live program. `ValidateAtom` (`grammar.go:390-484`) checks one
atom; `validateArg` (`grammar.go:487-538`) checks one argument with
`boundToArgType` (276-300), `inferArgType` (630-659), `isNumeric` (665-670),
`compatibleTypes` (673-678), and `typeString` (681-696); `attemptRepair`
(541-560) tries `fixUnquotedStrings` (701-711). `ValidateAtoms` (563-569) is
the batch form.

`RepairLoop` (`grammar.go:719-722`) holds a validator plus program info
(`NewRepairLoop`, 725-730; `UpdateFromProgramInfo`, 733-735).
`ValidateAndRepair` (744-766) validates, and for each invalid atom
`generateRepairPrompt` (769-793) builds the "MANGLE SYNTAX ERROR" prompt that
goes back to the model, with the syntax rules restated inline (785-790).

## Learner loop (`synth/`, `feedback/`, `transpiler/`)

`synth.CompileSpec` (`synth/synth.go`) renders a pattern IR into Mangle text
through deliberate stages (`synth/planner.go`, `normalize.go`); `sanity.go`
(156-299) rejects empty and duplicate patterns before planning, and
`semantics.go:CheckPatternSemantics` (98-200) rejects patterns whose Mangle
cannot mean what the author intended. `transpiler/sanitizer.go:sanitizeFile`
(28-168) scrubs model-pasted Mangle in stages before it reaches any of this.

`feedback/loop.go:GenerateAndValidate` normalizes the candidate
(`NormalizeRuleInput`, Phase 0), runs the engine-native validator
(`SchemaValidator.HotLoadRule`, Phase 1), calls the injected model client
(`llmClient.Complete`, `loop.go:199`), decodes the reply
(`SpecDecode.DecodeSpec`, `loop.go:222`), and compiles the result
(`synth.CompileSpec`, `loop.go:224`). `FixRule` (`feedback/autocorrect.go`)
repairs a rejected candidate; `feedback/config.go` holds the retry defaults;
`BuildEnhancedSystemPrompt` (`feedback/prompts.go`, consumed at
`internal/core/kernel_policy.go:267`) and `mangleRuleSystemPrompt`
(`feedback/system_prompt.go`) are the prompt surface.

Rule extraction (as built 2026-10-28). Without a synth spec the loop takes the
rule from the reply with `ExtractRuleFromResponse`
(`feedback/prompt_builder.go`). A JSON reply's string fields (`rule`,
`surface_response`, ...) go through the same text extraction as a bare reply
(`extractRuleFromText`), and `cleanRuleCandidate` ends every candidate at the
first labelled prose line (`proseFieldRe`: `CONFIDENCE:`, `RATIONALE:`,
`**Explanation:**`), whatever path found it. Before this, the structured
`RULE:/CONFIDENCE:/RATIONALE:` cut ran on a bare reply only, and a
JSON-wrapped reply sent its confidence and rationale to the sandbox compiler
(`mismatched input 'CONFIDENCE:'`).

`AtomValidator`'s `shard_profile` spec mirrors its Decl: arity 3,
`(AgentName /string, Type /name, KnowledgePath /string)` (`grammar.go`).

## Proof trees

GAP-MANGLE-RECORDED-TRACE: A proof trace must show a ground query answer and
only the premises of a recorded rule firing. Absence checks carry their own
source and unavailable provenance is marked partial. Evaluation records only
the query predicate's dependency closure on a snapshot. Its results are cached
only for the current engine revision. A proof must preserve each atom’s type
identity, including premises that share a hash with a different atom.

Exit: a wildcard query over a rule with multiple alternatives, a nonleading
join, and a negative premise shows only the ground answer, actual join rows,
and the recorded absence. A change of a matching base fact invalidates the
cache. Recursive and deep proofs terminate without inventing support.

Status: implemented. `TraceQuery` maintains a FIFO by engine revision
(`internal/mangle/proof_tree.go:73`). `proofSnapshot` copies relevant asserted
rows and program facts under the engine read lock and retains the stratified
order (`internal/mangle/proof_snapshot.go:29`, `:57`, `:118`). The recorded replay
runs on the private store and uses typed ground atoms for query answers
(`internal/mangle/proof_snapshot.go:154`, `:171`). For a completed fixpoint, the
roots come from the live materialized store (`internal/mangle/proof_snapshot.go:44`,
`:53`). Positive relational wildcards in plain clauses acquire fresh variables in
the replay to retain their actual witnesses (`internal/mangle/proof_snapshot.go:134`).
The builder verifies displayed premises against their typed firing records. The
converter verifies base leaves and marks unrepresented evidence as partial
(`internal/mangle/proof_identity.go:22`; `internal/mangle/proof_tree.go:143`).
Both renderers expose absence, partial status and rule text
(`internal/mangle/proof_tree.go:252`, `:301`). Explicitly deferred results
without a firing record retain an unknown source (`internal/mangle/proof_snapshot.go:199`,
`:213`; `internal/mangle/proof_recorded_test.go:77`).

`TestProofTreeRecorded_UsesGroundWitnessesAndInvalidatesCache` covers alternative
rules, nonleading joins, negation, wildcard queries and cache changes
(`internal/mangle/proof_recorded_test.go:10`). Unrelated derivation work is
excluded from the snapshot (`internal/mangle/proof_recorded_test.go:90`).
The typed-identity regressions preserve mixed integer and float facts during
query and retraction and reject a same-hash substitution in the recorder’s
proof tree (`internal/mangle/proof_identity_test.go:14`, `:81`). The depth and recursion controls
are in `internal/mangle/proof_limits_test.go:44` and `:65`. The fallback in
`nerd why` calls the tracer (`cmd/nerd/cmd_query.go:307`, `:328`).

## LSP indexing (`lsp.go`, 1,019 lines)

`NewLSPServer` (`lsp.go:105-114`) stores the engine handle and builds empty
indexes. `indexDocumentLocked` (`lsp.go:162-221`) extracts declarations,
definitions, references, and hover text with line regexes — it never consults
the engine. `OpenDocument` (133-147) stores text and (re-)indexes; there is no
separate update method, re-opening is the update path. `CloseDocument`
(150-155) drops the entry. `IndexWorkspace` (676-715) walks the tree for
`.mg` / `.mangle` files and opens each one through `OpenDocument` (call at
710), skipping `node_modules`, `.git`, `vendor`, `.nerd/cache`, the
`debug_program*.mg` dumps (688-703), and files it cannot read (704-707).
`GetCompletions` (513-589) completes predicates, `/names`, and keywords from
the snapshot. `GetHover` (438-487) resolves the word under the cursor with
`getWordAtPosition` (952), falls back through the hover and definition maps,
and renders the predicate's declarations with arity counted by `countArity`
(992); prefix completion uses `getWordPrefixAtPosition` (971) over
`isWordChar` (984). `ValidateCode` (656-669) replays the validator and
publishes `Diagnostic` values. The stdio server (`ServeStdio`, 744-802)
speaks JSON-RPC over stdin/stdout.

## Concurrency and platform notes

The upstream parser is not goroutine-safe: `parse_lock.go:ParseUnitGuard`
(71 lines) serializes parser entry and every load path goes through it.
`Engine` guards its own state with a mutex (`engine.go:62-81`); `WarmFromPersistence`
documents the lock ordering where the two meet. `simd.go` (29 lines) is a
build-tagged probe — the scalar path does the work on every platform this
repository builds on.

## Schema sources and work counts (engine.go)

`Engine.LoadSchemaSources` (`internal/mangle/engine.go:380`) loads several
schema sources with one analysis instead of one per source, and
`Engine.WorkCounts` (`internal/mangle/engine.go:117`) reports how many analyses
and full evaluations an engine has run, so a boot path that re-evaluates per
source is a measured regression and not a guess.
