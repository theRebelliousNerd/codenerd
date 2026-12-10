# Recurse: the improve-everything loop's decisions, derived
#
# Recurse walks the workspace's own dependency graph bottom to top, forever
# (Docs/journeys/10-forever-loop.md). Go is the driver: it runs the
# workspace's gates, asserts what they reported, runs one attempt, and asserts
# what re-measuring found. Which node is next, when a pass is done, when the
# run stops, what a visit attempts, and whether an attempt is kept are rules
# here:
#
#   recurse_next_node(Node)                  the node this pass visits next
#   recurse_pass_complete(Pass)              every node of the pass was visited
#   recurse_run_stop()                       the pass budget is spent
#   recurse_next(FindingID)                  what the visit attempts next
#   finding_stalled(FindingID)               a finding the loop stops retrying
#   recurse_ratchet(Cycle, /keep | /revert | /refuse)
#                                            what happens to an attempt's writes
#   recurse_ratchet_kind(Kind)               which workspace-wide gates every
#                                            attempt is re-measured against
#   recurse_improve_angle(Node, Angle)       what the visit's improvement
#                                            attempt aims at, if anything
#
# EDB (asserted by internal/campaign/recurse_cycle.go):
#   recurse_visit(Node)                          the node being visited
#   recurse_visit_attempted(ID)                  attempted during this visit
#   recurse_finding(ID, Node, Gate, Kind, Target, Signature)
#                                                an open finding, as last measured
#   recurse_regression(ID)                       absent when the pass began
#   recurse_attempt(ID, Node, Cycle, Outcome, Signature)
#                                                every past attempt (journal)
#   recurse_node_kept(Node, Cycle)               a kept change touched Node
#   recurse_ratchet_gate(Cycle, Gate, Before, After, BeforeCount, AfterCount)
#   recurse_ratchet_target(Cycle, ID, /resolved | /open)
#   recurse_ratchet_changed(Cycle, /yes | /no)
#   recurse_ratchet_forbidden(Cycle, Path)       the attempt wrote a path nerd.md
#                                                forbids
#   recurse_current_pass(Pass)                   the pass being swept
#   recurse_node_measures(Node, Metric)          a metric measurable at Node
#   recurse_improve(Cycle, Angle)                Cycle is an improvement attempt
#   recurse_metric(Cycle, Metric, Before, After) a metric around an attempt
#   recurse_ratchet_tested(Cycle)                a test gate gave a verdict on
#                                                the attempt's result
#   subsystem_node(ID)                           a node of this pass's sweep
#   subsystem_depends(Node, Dep)                 Node sweeps after Dep
#   subsystem_node_ord(ID, Ord)                  ID's place in lexicographic
#                                                order, 0-based. Asserted because
#                                                fn:min and < order numbers, and
#                                                a node id is a string; the rule
#                                                picks the least key
#   recurse_node_visited(Pass, ID)               Pass already visited ID
#   recurse_pass_budget(Budget)                  passes this invocation may
#                                                finish; 0 is unbounded
#   recurse_passes_finished(Done)                passes this invocation has
#                                                finished

Decl recurse_visit(Node) bound [/string].
Decl recurse_visit_attempted(ID) bound [/string].
Decl recurse_finding(ID, Node, Gate, Kind, Target, Signature) bound [/string, /string, /string, /name, /string, /string].
Decl recurse_regression(ID) bound [/string].
Decl recurse_attempt(ID, Node, Cycle, Outcome, Signature) bound [/string, /string, /number, /name, /string].
Decl recurse_node_kept(Node, Cycle) bound [/string, /number].
Decl recurse_ratchet_gate(Cycle, Gate, Before, After, BeforeCount, AfterCount) bound [/number, /string, /name, /name, /number, /number].
Decl recurse_ratchet_target(Cycle, ID, State) bound [/number, /string, /name].
Decl recurse_ratchet_changed(Cycle, Changed) bound [/number, /name].
Decl recurse_ratchet_forbidden(Cycle, Path) bound [/number, /string].
Decl recurse_current_pass(Pass) bound [/number].
Decl recurse_node_measures(Node, Metric) bound [/string, /name].
Decl recurse_mission_prerequisite(Node) bound [/string].
Decl recurse_improve(Cycle, Angle) bound [/number, /name].
Decl recurse_metric(Cycle, Metric, Before, After) bound [/number, /name, /number, /number].
Decl recurse_ratchet_tested(Cycle) bound [/number].

Decl recurse_kind_rank(Kind, Rank) bound [/name, /number].
Decl recurse_ratchet_kind(Kind) bound [/name].
Decl recurse_attempt_failed(Outcome) bound [/name].
Decl recurse_node_kept_after(Node, Cycle) bound [/string, /number].
Decl recurse_attempt_fail_seq(ID, Cycle) bound [/string, /number].
Decl recurse_attempt_latest(ID, Cycle) bound [/string, /number].
Decl recurse_attempt_earlier_seq(ID, Cycle) bound [/string, /number].
Decl recurse_attempt_prev(ID, Cycle) bound [/string, /number].
Decl finding_stalled(ID) bound [/string].
Decl finding_refused(ID) bound [/string].
Decl recurse_finding_rank(ID, Rank) bound [/string, /number].
Decl recurse_candidate(ID, Rank) bound [/string, /number].
Decl recurse_best_rank(Rank) bound [/number].
Decl recurse_next(ID) bound [/string].
Decl recurse_gate_worse(Cycle, Gate) bound [/number, /string].
Decl recurse_cycle_worse(Cycle) bound [/number].
Decl recurse_cycle_snapshots(Cycle, Before, After) bound [/number, /string, /string].
Decl recurse_ef_group(ID, Gate, Check, Files) bound [/string, /name, /string, /number].
Decl recurse_ef_unaudited_check(Check) bound [/string].
Decl recurse_finding_excluded(ID) bound [/string].
Decl recurse_ef_multi_file(ID) bound [/string].
Decl recurse_cycle_refused(Cycle) bound [/number].
Decl recurse_cycle_keeps(Cycle) bound [/number].
Decl recurse_ratchet(Cycle, Verdict) bound [/number, /name].
Decl recurse_angle_slot(Angle, Slot) bound [/name, /number].
Decl recurse_angle_count(N) bound [/number].
Decl recurse_pass_angle(Angle) bound [/name].
Decl recurse_angle_metric(Angle, Metric, Direction) bound [/name, /name, /name].
Decl recurse_improve_angle(Node, Angle) bound [/string, /name].
Decl recurse_guard_metric(Metric) bound [/name].
Decl recurse_improve_guard_metric(Metric) bound [/name].
Decl recurse_metric_moved(Cycle, Metric, Direction) bound [/number, /name, /name].
Decl recurse_improved(Cycle) bound [/number].
Decl recurse_guard_unavailable(Cycle) bound [/number].
Decl recurse_metric_regressed(Cycle) bound [/number].
Decl recurse_cycle_succeeds(Cycle) bound [/number].

Decl subsystem_node(ID) bound [/string].
Decl subsystem_depends(Node, Dep) bound [/string, /string].
Decl subsystem_node_ord(ID, Ord) bound [/string, /number].
Decl recurse_node_visited(Pass, ID) bound [/number, /string].
Decl recurse_pass_budget(Budget) bound [/number].
Decl recurse_passes_finished(Done) bound [/number].

Decl recurse_visited_id(ID) bound [/string].
Decl recurse_dep_unvisited(ID) bound [/string].
Decl recurse_node_ready(ID, Ord) bound [/string, /number].
Decl recurse_node_ready_id(ID) bound [/string].
Decl recurse_next_ord(Ord) bound [/number].
Decl recurse_next_node(ID) bound [/string].
Decl recurse_node_unvisited(ID) bound [/string].
Decl recurse_sweep_stuck(ID) bound [/string].
Decl recurse_sweep_has_node() bound [].
Decl recurse_sweep_node_count(N) bound [/number].
Decl recurse_node_visited_now(Pass, ID) bound [/number, /string].
Decl recurse_sweep_visited_count(Pass, N) bound [/number, /number].
Decl recurse_pass_complete(Pass) bound [/number].
Decl recurse_run_stop() bound [].

# =============================================================================
# What to attempt
# =============================================================================
# A red build first: nothing else in the node can be judged while it does not
# compile. Then red tests. Then a lint or audit finding the pass itself
# introduced -- the loop cleans up after itself before it polishes. Then the
# rest.
recurse_kind_rank(/build, 1).
recurse_kind_rank(/test, 2).
recurse_kind_rank(/lint, 4).
recurse_kind_rank(/audit, 5).

recurse_finding_rank(ID, R) :-
    recurse_finding(ID, Node, Gate, Kind, Target, Sig),
    recurse_kind_rank(Kind, R),
    !recurse_regression(ID),
    !recurse_ef_multi_file(ID).

recurse_finding_rank(ID, R) :-
    recurse_finding(ID, Node, Gate, Kind, Target, Sig),
    recurse_kind_rank(Kind, R),
    recurse_regression(ID),
    R < 3,
    !recurse_ef_multi_file(ID).

recurse_finding_rank(ID, 3) :-
    recurse_finding(ID, Node, Gate, Kind, Target, Sig),
    recurse_kind_rank(Kind, R),
    recurse_regression(ID),
    R > 3,
    !recurse_ef_multi_file(ID).

# The error-free gates' findings (`nerd campaign recurse --gates`) come as
# groups: every finding of one check, from one gate, in one package
# (internal/gates.FindingGroups), because the group's witness -- the gate over
# the package with only that check -- passes exactly when all of them are
# gone. What is real and determinate goes first (ladder, "Choosing rung
# material"): a group in one file is a single-file item and ranks with the
# workspace's own lint findings; a group spread over several files is a class,
# and waits behind everything else.
recurse_ef_multi_file(ID) :-
    recurse_ef_group(ID, Gate, Check, Files),
    Files > 1.

recurse_finding_rank(ID, 6) :-
    recurse_finding(ID, Node, Gate, Kind, Target, Sig),
    recurse_ef_multi_file(ID).

# Unused code is not a deletion list: each unused function is first audited
# for the wiring it was meant to have (ladder, "The error-free gates"). A
# recurse cycle deletes; it does not audit. So staticcheck's U1000 and
# golangci-lint's unused linter are never picked.
recurse_ef_unaudited_check("U1000").
recurse_ef_unaudited_check("unused").

recurse_finding_excluded(ID) :-
    recurse_ef_group(ID, Gate, Check, Files),
    recurse_ef_unaudited_check(Check).

# A stalled finding is one the loop has shown it cannot fix as things stand:
# its last two attempts failed the same way, with no kept change to its node
# since the first of them. It is not a counter -- an attempt that fails
# differently is new evidence, and a kept change to the node lifts the stall,
# because the finding may be fixable now. The driver asserts every attempt;
# the "last two" is derived here, over the full history, so a failure that
# repeats with a different failure between is not a stall.
recurse_attempt_failed(/reverted).
recurse_attempt_failed(/unverified).

recurse_node_kept_after(Node, C1) :-
    recurse_attempt(ID, Node, C1, Outcome, Sig),
    recurse_node_kept(Node, C),
    C1 < C.

# The failed attempts' sequence per finding, projected before aggregating
# (cf. turn_last_write in coder_safety.mg); the latest of it; the latest
# before that. A refusal is not a failure to learn from -- it takes the
# finding out by finding_refused instead -- so it stays out of the window.
recurse_attempt_fail_seq(ID, C) :-
    recurse_attempt(ID, Node, C, Outcome, Sig),
    recurse_attempt_failed(Outcome).

recurse_attempt_latest(ID, C2) :-
    recurse_attempt_fail_seq(ID, C) |> do fn:group_by(ID), let C2 = fn:max(C).

recurse_attempt_earlier_seq(ID, C) :-
    recurse_attempt_fail_seq(ID, C),
    recurse_attempt_latest(ID, Latest),
    C < Latest.

recurse_attempt_prev(ID, C1) :-
    recurse_attempt_earlier_seq(ID, C) |> do fn:group_by(ID), let C1 = fn:max(C).

finding_stalled(ID) :-
    recurse_attempt_prev(ID, C1),
    recurse_attempt_latest(ID, C2),
    recurse_attempt(ID, Node, C1, O1, Sig),
    recurse_attempt(ID, Node, C2, O2, Sig),
    recurse_attempt_failed(O1),
    recurse_attempt_failed(O2),
    !recurse_node_kept_after(Node, C1).

# A refusal is the owner's to lift: the attempt reached for a path nerd.md
# forbids, and retrying it would only reach again.
finding_refused(ID) :-
    recurse_attempt(ID, Node, Cycle, /refused, Sig).

# A visit attempts each finding once. What an attempt left open waits for the
# next pass, when the node is visited again with whatever the pass changed;
# retrying it now, on the same code, is how a visit never ends.
recurse_candidate(ID, R) :-
    recurse_visit(Node),
    recurse_finding(ID, Node, Gate, Kind, Target, Sig),
    recurse_finding_rank(ID, R),
    !finding_stalled(ID),
    !finding_refused(ID),
    !recurse_finding_excluded(ID),
    !recurse_visit_attempted(ID).

recurse_best_rank(Min) :-
    recurse_candidate(ID, R) |> do fn:group_by(), let Min = fn:min(R).

# Every candidate at the best rank. The driver takes the lowest ID among them,
# so the choice is the same on every run over the same measurement.
recurse_next(ID) :-
    recurse_candidate(ID, R),
    recurse_best_rank(R).

# =============================================================================
# Whether an attempt is kept
# =============================================================================
# Every attempt is re-measured on its node's gates and on the workspace-wide
# gates of these kinds. Tests and audits across the whole workspace run once
# per pass, where their findings become next pass's regressions.
recurse_ratchet_kind(/build).
recurse_ratchet_kind(/lint).

# Worse is any gate that passed and no longer does, any gate that now cannot
# give a verdict, or a failing gate with more findings than before. A failing
# gate whose findings changed but did not grow is not worse: fixing one
# compile error routinely uncovers the next.
recurse_gate_worse(Cycle, Gate) :-
    recurse_ratchet_gate(Cycle, Gate, /pass, /fail, B, A).

recurse_gate_worse(Cycle, Gate) :-
    recurse_ratchet_gate(Cycle, Gate, Before, /unverified, B, A).

recurse_gate_worse(Cycle, Gate) :-
    recurse_ratchet_gate(Cycle, Gate, /fail, /fail, B, A),
    A > B.

recurse_cycle_worse(Cycle) :-
    recurse_gate_worse(Cycle, Gate).

# Rung R7: with the error-free gates measured around the cycle (`nerd campaign
# recurse --gates`), the cycle is worse when policy/gates.mg says any of them
# regressed between the snapshot before and the one after.
recurse_cycle_worse(Cycle) :-
    recurse_cycle_snapshots(Cycle, Before, After),
    gate_regressed(Before, After, _).

# A pair it could not compare -- a gate measured on one side only, or over
# another domain -- cannot say the cycle left no gate worse.
recurse_cycle_worse(Cycle) :-
    recurse_cycle_snapshots(Cycle, Before, After),
    gate_comparison_unadmitted(Before, After).

recurse_cycle_refused(Cycle) :-
    recurse_ratchet_forbidden(Cycle, Path).

# A fix succeeds when its finding is gone; an improvement when its angle's
# metric moved the right way.
recurse_cycle_succeeds(Cycle) :-
    recurse_ratchet_target(Cycle, ID, /resolved).

# An improvement also needs a test gate to have run on its result: counting
# test functions says tests were added, not that they pass, and in a
# workspace with no test gate nothing would ever run them.
recurse_cycle_succeeds(Cycle) :-
    recurse_improved(Cycle),
    recurse_ratchet_tested(Cycle).

recurse_cycle_keeps(Cycle) :-
    recurse_ratchet_changed(Cycle, /yes),
    recurse_cycle_succeeds(Cycle),
    !recurse_cycle_worse(Cycle),
    !recurse_cycle_refused(Cycle),
    !recurse_metric_regressed(Cycle),
    !recurse_guard_unavailable(Cycle).

recurse_ratchet(Cycle, /refuse) :-
    recurse_cycle_refused(Cycle).

recurse_ratchet(Cycle, /keep) :-
    recurse_cycle_keeps(Cycle).

# Everything else is reverted: the target is still open, something got worse,
# or the attempt changed nothing at all.
recurse_ratchet(Cycle, /revert) :-
    recurse_ratchet_changed(Cycle, Changed),
    !recurse_cycle_keeps(Cycle),
    !recurse_cycle_refused(Cycle).

# =============================================================================
# Improvement: every visit, measured
# =============================================================================
# Fixing what is red is the floor. Every visit, red or green, ends with one
# improvement attempt from the pass's angle, and it is kept only if a metric
# measured before and after moved the right way -- never on a model's say-so,
# so the loop cannot churn: a change that moves nothing is reverted.
#
# Each pass leads with one angle, in this rotation.
recurse_angle_slot(/stabilize, 0).
recurse_angle_slot(/harden, 1).
recurse_angle_slot(/simplify, 2).
recurse_angle_slot(/extend, 3).

recurse_angle_count(N) :-
    recurse_angle_slot(Angle, Slot) |> do fn:group_by(), let N = fn:count().

recurse_pass_angle(Angle) :-
    recurse_current_pass(Pass),
    recurse_angle_count(N),
    Quotient = fn:div(Pass, N),
    Whole = fn:mult(Quotient, N),
    Slot = fn:minus(Pass, Whole),
    recurse_angle_slot(Angle, Slot).

# What each angle must move. tests: the workspace's test functions. lines: the
# node's non-blank source lines. coverage: the node's statement coverage, where
# its test run reports one.
recurse_angle_metric(/stabilize, /tests, /up).
recurse_angle_metric(/harden, /coverage, /up).
recurse_angle_metric(/harden, /tests, /up).
recurse_angle_metric(/simplify, /lines, /down).
recurse_angle_metric(/extend, /tests, /up).

# The pass's angle, on a node where one of its metrics can be measured. None:
# the node's improvement step is skipped, and the journal says so.
recurse_improve_angle(Node, Angle) :-
    recurse_pass_angle(Angle),
    recurse_angle_metric(Angle, Metric, Direction),
    recurse_node_measures(Node, Metric),
    !recurse_mission_prerequisite(Node).

recurse_metric_moved(Cycle, Metric, /up) :-
    recurse_metric(Cycle, Metric, Before, After),
    After > Before.

recurse_metric_moved(Cycle, Metric, /down) :-
    recurse_metric(Cycle, Metric, Before, After),
    After < Before.

recurse_improved(Cycle) :-
    recurse_improve(Cycle, Angle),
    recurse_angle_metric(Angle, Metric, Direction),
    recurse_metric_moved(Cycle, Metric, Direction).

# Guards. No attempt may lower the test count: a "fix" that deletes the
# failing test resolves its finding and is still reverted. No improvement
# may lower coverage.
recurse_guard_metric(/tests).
recurse_improve_guard_metric(/coverage).

recurse_guard_unavailable(Cycle) :-
    recurse_metric_missing(Cycle, Metric),
    recurse_guard_metric(Metric).

recurse_guard_unavailable(Cycle) :-
    recurse_improve(Cycle, Angle),
    recurse_metric_missing(Cycle, Metric),
    recurse_improve_guard_metric(Metric).

recurse_metric_regressed(Cycle) :-
    recurse_guard_metric(Metric),
    recurse_metric_moved(Cycle, Metric, /down).

recurse_metric_regressed(Cycle) :-
    recurse_improve(Cycle, Angle),
    recurse_improve_guard_metric(Metric),
    recurse_metric_moved(Cycle, Metric, /down).

# =============================================================================
# Which node a pass visits, and when the pass and the run stop
# =============================================================================
# The driver asserts the nodes, the edges, each node's identity key, and which
# nodes this pass has already visited. It then asks which node is next, whether
# every node has been visited, and whether the pass budget is spent.
#
# Next is Kahn's step: a node whose every dependency is already visited, and
# whose identity key is the least among those. That key is the lexicographic
# tie-break the sweep has always used; it is a fact because this engine orders
# numbers and a node id is a string. A pass is complete when those visits cover
# every node (an empty sweep included: there is nothing left to visit, and an
# empty aggregation cannot say so because it derives no row). The run stops
# when a positive budget is spent. Zero is unbounded. A cancelled context or a
# stop request is an interrupt the driver observes; it is not a verdict.
#
# A cycle is the remaining case: some node is unvisited and none is ready. The
# driver stops rather than inventing an order. Nodes already visited this pass
# are not next, which is how a resumed pass skips what it finished.

# Visited this pass, projected so the negations below are unary.
recurse_visited_id(ID) :-
    recurse_current_pass(Pass),
    recurse_node_visited(Pass, ID).

# A dependency this pass has not visited. Dep is bound by the edge first.
recurse_dep_unvisited(ID) :-
    subsystem_depends(ID, Dep),
    !recurse_visited_id(Dep).

recurse_node_ready(ID, Ord) :-
    subsystem_node(ID),
    subsystem_node_ord(ID, Ord),
    !recurse_visited_id(ID),
    !recurse_dep_unvisited(ID).

recurse_node_ready_id(ID) :-
    recurse_node_ready(ID, Ord).

# The least identity key among ready nodes. Projected before fn:min
# (cf. turn_last_write in coder_safety.mg).
recurse_next_ord(Min) :-
    recurse_node_ready(ID, Ord) |> do fn:group_by(), let Min = fn:min(Ord).

recurse_next_node(ID) :-
    recurse_node_ready(ID, Ord),
    recurse_next_ord(Ord).

recurse_node_unvisited(ID) :-
    subsystem_node(ID),
    !recurse_visited_id(ID).

# Unvisited and not ready: waiting on a dependency, or caught in a cycle.
# The driver treats "no next node, and the pass is not complete" as the cycle.
recurse_sweep_stuck(ID) :-
    recurse_node_unvisited(ID),
    !recurse_node_ready_id(ID).

recurse_sweep_has_node() :-
    subsystem_node(ID).

recurse_sweep_node_count(N) :-
    subsystem_node(ID) |> do fn:group_by(), let N = fn:count().

recurse_node_visited_now(Pass, ID) :-
    recurse_current_pass(Pass),
    recurse_node_visited(Pass, ID),
    subsystem_node(ID).

recurse_sweep_visited_count(Pass, N) :-
    recurse_node_visited_now(Pass, ID) |> do fn:group_by(Pass), let N = fn:count().

recurse_pass_complete(Pass) :-
    recurse_current_pass(Pass),
    recurse_sweep_node_count(Total),
    recurse_sweep_visited_count(Pass, Total).

recurse_pass_complete(Pass) :-
    recurse_current_pass(Pass),
    !recurse_sweep_has_node().

recurse_run_stop() :-
    recurse_pass_budget(Budget),
    Budget > 0,
    recurse_passes_finished(Done),
    Done >= Budget.
