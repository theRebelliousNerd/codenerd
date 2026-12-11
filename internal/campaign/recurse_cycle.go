package campaign

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"codenerd/internal/core"
	"codenerd/internal/evidence"
	"codenerd/internal/gates"
	"codenerd/internal/observation"
	"codenerd/internal/projectdoc"
	"codenerd/internal/sessionlog"
	"codenerd/internal/tools"
	"codenerd/internal/workspace"
)

// The recurse cycle: measure, pick, fix, ratchet, one node at a time, bottom
// to top, pass after pass (Docs/journeys/10-forever-loop.md).
//
//	pass  measure the workspace-wide gates (once, then each pass's close)
//	visit the kernel names the next node (recurse_next_node), leaves first:
//	        measure the node's own gates
//	        the kernel picks a finding (recurse_next)          -- or none
//	        one attempt: the executor edits the workspace
//	        re-measure the node and the ratchet gates
//	        the kernel judges it (recurse_ratchet): keep = commit, else revert
//	        until the kernel picks nothing more for this visit
//	        assert the visit; ask which node is next
//	close when the kernel says every node was visited (recurse_pass_complete);
//	      re-measure every workspace-wide gate
//	stop  when the kernel says the pass budget is spent (recurse_run_stop)
//
// Go runs gates, git and the executor, and asserts what it saw. Which node is
// next, when the pass is done, when the run stops, what to attempt and whether
// to keep it are rules in policy/recurse.mg.

// RecurseAttempt is one attempt handed to the model.
type RecurseAttempt struct {
	Mission         *MissionReceipt
	WitnessSnapshot string
	BaseRevision    string
	Pass            int
	Cycle           int
	Node            SubsystemNode
	// Finding is what to fix. Its gate, re-run, is the acceptance witness.
	Finding gates.Finding
	// Evidence is the output of the gate run that reported the finding.
	Evidence string
	// Check is that gate's command; the attempt is done when it passes.
	Check []string
	// OKExitCodes are the exits Check's gate counts as a pass (gates.Gate.Passed).
	// Empty means only 0. They travel with Check onto the attempt's acceptance
	// witness: a gate whose pass is not only exit 0 (pytest exits 5 when it
	// collected no tests) must not be remediated for passing.
	OKExitCodes []int
	// CheckEnv is trusted runtime configuration, never mission/model JSON.
	CheckEnv map[string]string `json:"-"`
	// Angle is an improvement attempt's angle ("stabilize", "harden",
	// "simplify", "extend"); "" for a fix. An improvement has no Finding.
	Angle string
	// Metrics are the numbers the improvement must move, measured before the
	// attempt (gates.MetricTests, MetricLines, MetricCoverage).
	Metrics map[string]int
	// NorthStar is the node's (else the workspace's) north star from nerd.md,
	// which the extend angle draws on. Empty when none is declared.
	NorthStar string
	// Prior are earlier attempts at the same work that the ratchet reverted,
	// oldest first: what each changed and why it was not kept.
	Prior []PriorAttempt
}

// PriorAttempt is a reverted attempt, as the next attempt at the same work is
// told about it.
//
// Until 2026-09-26 a revert discarded the diff and kept only a failure
// signature, so a retry in a later pass started from nothing and was stopped
// after two identical failures instead of learning from the first.
type PriorAttempt struct {
	Cycle int
	// Tried is the attempt's patch, bounded.
	Tried string
	// Why is the ratchet's reason: the outcome, the finding still open or the
	// gates made worse, the metrics that did not move.
	Why string
}

// RecurseExecutor runs one attempt to completion: a model turn or a one-task
// campaign that edits the workspace. Its error is recorded, never trusted
// either way -- the loop re-measures. Its writes are the attempt's own
// (observation.FileWrite, each with what the file held before and after;
// the campaign path returns Orchestrator.KeptWrites): when the attempt is
// stopped or reverted, the loop undoes exactly these, each only while the
// file still holds what the attempt left, and leaves every other writer's
// change in place, named in the journal (audit
// recurse-compensation-write-ownership).
type RecurseExecutor func(ctx context.Context, a RecurseAttempt) ([]observation.FileWrite, error)

// RecurseCycleConfig configures a run.
type RecurseCycleConfig struct {
	Mission   *RecurseMission
	Workspace string
	// Kernel carries policy/recurse.mg.
	Kernel core.Kernel
	// Execute runs one attempt.
	Execute RecurseExecutor
	// Passes bounds the run; zero runs until ctx is cancelled.
	Passes int
	// Subsystems narrows the sweep to these nodes and what they depend on.
	Subsystems []string
	// Branch is where kept attempts are committed; default DefaultRecurseBranch.
	Branch        string
	CurrentBranch bool
	// Progress receives one line per state change. Nil discards.
	Progress io.Writer
	// MeasureGates, when set, measures the error-free gates (internal/gates).
	// packages nil is a full measurement; otherwise the per-package lint
	// gates run over those packages only (gates.MeasureOptions.ScopedPackages).
	// The loop measures in full before its first visit and every
	// FullGateMeasureEvery cycles, and scoped to the packages an attempt
	// touched after every attempt that changed the tree. An attempt that
	// leaves any gate worse (policy/gates.mg gate_regressed) is not kept --
	// rung R7's rule -- and the snapshot's findings, grouped by check and
	// package (gates.FindingGroups), are candidates the policy picks from
	// (recurse_ef_group). Nil measures only the workspace's own gates.
	MeasureGates func(ctx context.Context, packages []string) gates.Snapshot
	// FullGateMeasureEvery is how many cycles may pass on scoped
	// after-measures before the next visit measures in full again; a change
	// can move findings into a package it did not touch, which only a full
	// measurement sees. Zero measures in full only at the start.
	FullGateMeasureEvery int
	// OnKept is called after a kept attempt has been committed to git,
	// recorded in the journal, and cleared from inflight.json.
	OnKept func(ctx context.Context, changed []string)
	// BaseBranch is the branch the loop absorbs at its safe points
	// (recurse_base.go). Empty means the default: the base the ledger
	// recorded, else the branch the run started on or the recurse branch was
	// created from, else the remote's default branch or a local main.
	BaseBranch string
	// SelfUpdate, when set and the workspace is the codeNERD module, makes
	// the run rebuild and continue on its own binary when its commits change
	// what the binary is built from (recurse_self.go). Nil is off.
	SelfUpdate *RecurseSelfUpdate
}

// RecurseCycleResult is what a run did.
type RecurseCycleResult struct {
	MissionID        string
	MissionStatus    string
	MissionStatePath string
	MissionQuestion  string
	MissionOptions   []string
	Passes           int
	Cycles           int
	Kept             int
	Reverted         int
	Refused          int
	Unverified       int
	// Improved counts kept improvement attempts (included in Kept).
	Improved int
	// Stalled and Refusals are the findings the loop stopped attempting.
	Stalled  []string
	Refusals []string
	// UnavailableGates are gates that could not run here; what they cover is
	// unverified, never passed.
	UnavailableGates []string
	// Unattributed are workspace-gate findings whose target is not in any
	// node's directory. They stay in the measurement and are listed here;
	// the loop does not assign them to a subsystem.
	Unattributed []string
	// Restart is set when the run ended to continue on a rebuilt binary
	// (ErrRecurseRestart); the caller replaces the process with it.
	Restart *RecurseRestart
}

// Summary is the run in a few lines, the same on every surface.
func (r *RecurseCycleResult) Summary() string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Recurse: %d passes, %d attempts: %d kept (%d improvements), %d reverted, %d refused, %d unverified.",
		r.Passes, r.Cycles, r.Kept, r.Improved, r.Reverted, r.Refused, r.Unverified)
	if r.MissionID != "" {
		fmt.Fprintf(&b, "\nMission %s: %s.", r.MissionID, r.MissionStatus)
	}
	if r.MissionStatePath != "" {
		fmt.Fprintf(&b, "\n  state: %s", r.MissionStatePath)
	}
	if r.MissionQuestion != "" {
		fmt.Fprintf(&b, "\n%s\n%s", r.MissionQuestion, strings.Join(r.MissionOptions, "\n"))
	}
	if len(r.Stalled) > 0 {
		fmt.Fprintf(&b, "\n  stalled (failed the same way twice; retried once their node changes): %d", len(r.Stalled))
	}
	if len(r.Refusals) > 0 {
		fmt.Fprintf(&b, "\n  refused (reached for a forbidden path; the owner's to lift): %d", len(r.Refusals))
	}
	for _, u := range r.UnavailableGates {
		fmt.Fprintf(&b, "\n  gate that could not run: %s", u)
	}
	if len(r.Unattributed) > 0 {
		fmt.Fprintf(&b, "\n  unattributed findings: %d", len(r.Unattributed))
		for _, line := range r.Unattributed {
			fmt.Fprintf(&b, "\n    %s", line)
		}
	}
	return b.String()
}

// gateRun is a gate's last measurement for one node (or the workspace).
type gateRun struct {
	snapshot      string
	result        gates.Result
	invocations   []gates.Result
	byFinding     map[string]gates.Result
	findingPath   map[string]string
	allFindingIDs map[string]bool
	truncated     bool
	findings      []gates.Finding
}

type persistedGateRun struct {
	Snapshot      string                  `json:"snapshot,omitempty"`
	Result        gates.Result            `json:"result"`
	Invocations   []gates.Result          `json:"invocations,omitempty"`
	ByFinding     map[string]gates.Result `json:"by_finding,omitempty"`
	FindingPath   map[string]string       `json:"finding_path,omitempty"`
	AllFindingIDs map[string]bool         `json:"all_finding_ids,omitempty"`
	Truncated     bool                    `json:"truncated,omitempty"`
	Findings      []gates.Finding         `json:"findings,omitempty"`
}

type persistedWorkspaceState struct {
	Commit string                      `json:"commit"`
	Pass   int                         `json:"pass"`
	State  map[string]persistedGateRun `json:"state"`
}

func workspaceStatePath(root string) string {
	return filepath.Join(recurseDir(root), "state.json")
}

func (r *recurseRun) saveWorkspaceState(ctx context.Context, pass int) {
	if len(r.state) == 0 {
		_ = os.Remove(workspaceStatePath(r.root))
		return
	}
	head, err := r.git.commitOf(ctx, "HEAD")
	if err != nil || head == "" {
		return
	}
	saved := persistedWorkspaceState{
		Commit: head,
		Pass:   pass,
		State:  make(map[string]persistedGateRun, len(r.state)),
	}
	for k, run := range r.state {
		var invs []gates.Result
		var byFinding map[string]gates.Result
		if len(run.invocations) > 1 {
			invs = run.invocations
			byFinding = run.byFinding
		}
		saved.State[k] = persistedGateRun{
			Snapshot:      run.snapshot,
			Result:        run.result,
			Invocations:   invs,
			ByFinding:     byFinding,
			FindingPath:   run.findingPath,
			AllFindingIDs: run.allFindingIDs,
			Truncated:     run.truncated,
			Findings:      run.findings,
		}
	}
	data, err := json.Marshal(saved)
	if err != nil {
		return
	}
	_ = os.MkdirAll(recurseDir(r.root), 0o755)
	_ = os.WriteFile(workspaceStatePath(r.root), data, 0o644)
}

func (r *recurseRun) loadWorkspaceState(ctx context.Context, pass int) bool {
	head, err := r.git.commitOf(ctx, "HEAD")
	if err != nil || head == "" {
		return false
	}
	data, err := os.ReadFile(workspaceStatePath(r.root))
	if err != nil {
		return false
	}
	var saved persistedWorkspaceState
	if err := json.Unmarshal(data, &saved); err != nil {
		return false
	}
	if saved.Commit != head || saved.Pass != pass || len(saved.State) == 0 {
		return false
	}
	for _, run := range saved.State {
		for _, f := range run.Findings {
			if strings.Contains(f.Message, "_corpus.db-wal") || strings.Contains(f.Message, "_corpus.db-shm") {
				return false
			}
		}
	}
	for k, run := range saved.State {
		invs := run.Invocations
		if len(invs) == 0 {
			invs = []gates.Result{run.Result}
		}
		byFinding := run.ByFinding
		if len(byFinding) == 0 && len(run.Findings) > 0 {
			byFinding = make(map[string]gates.Result, len(run.Findings))
			for _, f := range run.Findings {
				byFinding[f.ID] = run.Result
			}
		}
		r.state[k] = gateRun{
			snapshot:      run.Snapshot,
			result:        run.Result,
			invocations:   invs,
			byFinding:     byFinding,
			findingPath:   run.FindingPath,
			allFindingIDs: run.AllFindingIDs,
			truncated:     run.Truncated,
			findings:      run.Findings,
		}
	}
	r.reportUnattributed()
	return true
}

func (g gateRun) totalFindings() int {
	if len(g.allFindingIDs) > len(g.findings) {
		return len(g.allFindingIDs)
	}
	return len(g.findings)
}

func (g gateRun) hasFinding(id string) bool {
	if g.allFindingIDs[id] {
		return true
	}
	return hasFinding(g.findings, id)
}

func (g gateRun) testInvocations() []gates.Result {
	if len(g.invocations) != 0 {
		return g.invocations
	}
	return []gates.Result{g.result}
}

func (g gateRun) noTests() bool {
	for _, inv := range g.testInvocations() {
		if !inv.NoTests() {
			return false
		}
	}
	return true
}

func (g gateRun) hasTestEvidence() bool {
	for _, inv := range g.testInvocations() {
		if inv.HasTestEvidence("") {
			return true
		}
	}
	return false
}

func (g gateRun) lacksTestEvidenceForTarget(root string, before gateRun, findingID string) bool {
	var target string
	for _, finding := range before.findings {
		if finding.ID == findingID {
			if _, _, named := strings.Cut(finding.Target, "::"); named {
				target = finding.Target
			}
			break
		}
	}
	path, scoped := before.findingPath[findingID]
	for _, inv := range g.testInvocations() {
		if scoped && inv.Node != path {
			continue
		}
		if inv.HasTestEvidenceForTarget(root, target) {
			return false
		}
	}
	return true
}

func (g gateRun) verdict() string {
	switch {
	case g.result.Unverified():
		return verdictUnverified
	case g.result.Passed:
		return verdictPass
	default:
		return verdictFail
	}
}

type recurseRun struct {
	cfg    RecurseCycleConfig
	root   string
	branch string
	// base and self are nil when absorbing the base or updating onto the
	// run's own binary is off (recurse_absorb.go, recurse_self.go).
	base    *recurseBaseState
	self    *recurseSelfState
	git     recurseGit
	policy  recursePolicy
	journal *recurseJournal
	doc     *projectdoc.Document
	out     io.Writer
	result  RecurseCycleResult

	cycle int
	// state is every gate's last measurement, keyed by gateKey. It is what
	// the tree looks like now: a kept attempt replaces the entries it
	// re-measured, a reverted one leaves them.
	state map[string]gateRun
	// seenLastPass and seenThisPass are the finding IDs each pass reported;
	// a finding absent last pass is a regression this pass.
	seenLastPass map[string]bool
	seenThisPass map[string]bool
	seenMu       sync.Mutex
	allNodes     []SubsystemNode
	// notedUnattributed are finding IDs already written to the progress log.
	// The summary is rebuilt from the current measurement; the log line is once.
	notedUnattributed map[string]bool
	// prior are the reverted attempts by the work they attempted (priorKey),
	// rebuilt from the journal on resume.
	prior map[string][]PriorAttempt
	// gateBaseline is the error-free gates as the tree stands now: the last
	// full measurement with every kept attempt's scoped one laid over it
	// (gates.Snapshot.Overlay); nil until the first visit measures it.
	gateBaseline *gates.Snapshot
	// efGroups are gateBaseline's findings grouped into units of work, by
	// finding ID; efOpen the same as findings attributed to nodes. Rebuilt
	// when the baseline changes (efDirty).
	efGroups map[string]gates.FindingGroup
	efOpen   []gates.Finding
	efDirty  bool
	// cyclesSinceFull counts cycles judged on scoped measurements since the
	// last full one.
	cyclesSinceFull int
}

// priorKey names the work an attempt was for: the finding it fixed, or the
// node and angle it improved.
func priorKey(findingID, node, angle string) string {
	if findingID != "" {
		return findingID
	}
	return "improve:" + node + ":" + angle
}

// rememberRevert records a reverted attempt for the next one at the same work.
func (r *recurseRun) rememberRevert(rec recurseRecord) {
	if rec.Tried == "" && rec.Why == "" {
		return
	}
	if r.prior == nil {
		r.prior = map[string][]PriorAttempt{}
	}
	key := priorKey(rec.Finding, rec.Node, rec.Angle)
	r.prior[key] = append(r.prior[key], PriorAttempt{Cycle: rec.Cycle, Tried: rec.Tried, Why: rec.Why})
}

// revertReason says why the ratchet did not keep an attempt, from what the
// loop measured: the outcome, the finding's signature after the attempt, the
// gates it made worse, the metrics and the executor's own error.
func (r *recurseRun) revertReason(cycle int, rec recurseRecord) string {
	parts := []string{strings.TrimPrefix(rec.Outcome, "/")}
	if rec.Signature != "" {
		parts = append(parts, rec.Signature)
	} else if worse, err := r.policy.worseGates(cycle); err == nil && len(worse) > 0 {
		parts = append(parts, "worse: "+strings.Join(worse, ", "))
	}
	if rec.Metrics != "" {
		parts = append(parts, "metrics "+rec.Metrics)
	}
	if rec.Detail != "" {
		parts = append(parts, rec.Detail)
	}
	return strings.Join(parts, "; ")
}

func gateKey(gateID, node string) string { return gateID + "@" + node }

// RunRecurseCycles runs the loop until cfg.Passes passes finish or ctx is
// cancelled. A cancelled run leaves the tree as the last kept attempt left it:
// an attempt in flight is reverted before it returns, or on the next start.
func RunRecurseCycles(ctx context.Context, cfg RecurseCycleConfig) (result *RecurseCycleResult, runErr error) {
	if cfg.Kernel == nil || cfg.Execute == nil {
		return nil, errors.New("recurse: a kernel and an executor are required")
	}
	if cfg.Passes < 0 {
		return nil, errors.New("recurse: passes must be >= 0")
	}
	root, err := tools.CanonicalWorkspaceRoot(cfg.Workspace)
	if err != nil {
		return nil, fmt.Errorf("recurse: %w", err)
	}
	branch := cfg.Branch
	if branch == "" {
		branch = DefaultRecurseBranch
	}
	out := cfg.Progress
	if out == nil {
		out = io.Discard
	}
	doc, err := projectdoc.Load(root)
	if err != nil {
		return nil, fmt.Errorf("recurse: %w", err)
	}
	r := &recurseRun{
		cfg: cfg, root: root, branch: branch, git: recurseGit{root: root}, policy: recursePolicy{k: cfg.Kernel},
		doc: doc, out: out, state: map[string]gateRun{}, seenThisPass: map[string]bool{},
	}

	// One loop per workspace: a second would commit and revert the first's
	// attempts, and would settle its in-flight attempt out from under it.
	release, err := acquireRecurseLock(root)
	if err != nil {
		return nil, err
	}
	defer release()
	if cfg.CurrentBranch {
		branch, err = r.git.currentBranch(ctx)
		if err != nil {
			return nil, err
		}
		if branch == "" {
			return nil, errors.New("recurse: --current-branch requires an attached local branch")
		}
		r.branch = branch
	}
	if cfg.Mission != nil {
		// Both deliberation and recurse must observe the same authoritative kernel.
		if cfg.Mission.Deliberator == nil {
			return nil, fmt.Errorf("mission deliberator unavailable")
		}
		service := *cfg.Mission.Deliberator
		service.Kernel = cfg.Kernel
		cfg.Mission.Deliberator = &service
		missionCtx, cancel, err := cfg.Mission.begin(ctx, root)
		if err != nil {
			return nil, err
		}
		ctx = missionCtx
		defer cancel()
		defer func() {
			runErr = cfg.Mission.end(ctx, runErr)
			r.result.MissionID, r.result.MissionStatus = cfg.Mission.State.ID, cfg.Mission.State.Status
			r.result.MissionStatePath = cfg.Mission.path
			r.result.MissionQuestion, r.result.MissionOptions = cfg.Mission.State.Question, cfg.Mission.State.Options
			if result == nil {
				result = &r.result
			}
		}()
	}
	// A stop left over from a run that already ended is not for this one.
	if err := os.Remove(recurseStopPath(root)); err != nil && !os.IsNotExist(err) {
		return nil, err
	}

	// An attempt a killed run left in flight is settled before the checkout
	// is judged clean: its writes are the loop's, not the owner's.
	history, err := readRecurseJournal(root)
	if err != nil {
		return nil, err
	}
	if err := r.settleInFlight(ctx, history); err != nil {
		return nil, err
	}
	// Read before prepare switches branches: it is the base's default.
	startBranch, _ := r.git.currentBranch(ctx)
	if len(history) == 0 || strings.TrimSpace(startBranch) != branch {
		if err := r.git.prepare(ctx, branch); err != nil {
			return nil, err
		}
	}
	journal, err := openRecurseJournal(root)
	if err != nil {
		return nil, err
	}
	defer journal.close()
	r.journal = journal
	// settleInFlight may have appended; read again for the resume point.
	if history, err = readRecurseJournal(root); err != nil {
		return nil, err
	}
	pass, done, err := r.resume(history)
	if err != nil {
		return nil, err
	}
	if err := r.startBase(ctx, history, startBranch); err != nil {
		return nil, err
	}
	r.startSelf()

	runErr = r.passes(ctx, pass, done)
	r.result.Stalled, _ = r.policy.stalled()
	r.result.Refusals, _ = r.policy.refused()
	return &r.result, runErr
}

// boundary is checked between nodes and between attempts: the loop ends on
// a cancelled context or on a stop request, never in the middle of judging an
// attempt.
func (r *recurseRun) boundary(ctx context.Context, pass int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.cfg.Mission != nil {
		if _, err := r.cfg.Mission.admit(); err != nil {
			return err
		}
	}
	if !recurseStopRequested(r.root) {
		return nil
	}
	if err := os.Remove(recurseStopPath(r.root)); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := r.journal.append(recurseRecord{Step: stepStopped, Pass: pass}); err != nil {
		return err
	}
	r.logf("recurse: stopped on request")
	return ErrRecurseStopped
}

func (r *recurseRun) logf(format string, args ...any) {
	if r == nil || r.out == nil {
		return
	}
	fmt.Fprintf(r.out, format+"\n", args...)
}

// passes runs from pass first; done lists the nodes pass first already
// finished (a resumed run). The budget check that used to live here is
// recurse_run_stop. A cancelled context and a stop request stay in boundary:
// they are interrupts, observed between nodes, not a verdict about the sweep.
func (r *recurseRun) passes(ctx context.Context, first int, done map[string]bool) error {
	if err := assertSweepBudget(r.policy.k, r.cfg.Passes, 0); err != nil {
		return err
	}
	for pass := first; ; pass++ {
		stop, err := sweepRunStop(r.policy.k)
		if err != nil {
			return err
		}
		if stop {
			return nil
		}
		if err := r.boundary(ctx, pass); err != nil {
			return err
		}
		if err := r.pass(ctx, pass, done); err != nil {
			return err
		}
		done = nil
		r.result.Passes++
		if err := assertSweepBudget(r.policy.k, r.cfg.Passes, r.result.Passes); err != nil {
			return err
		}
	}
}

// sweep is what a pass derives from the tree: its graph, the gates that judge
// it and the kinds every attempt is re-measured against.
type sweep struct {
	nodes        []SubsystemNode
	byID         map[string]SubsystemNode
	set          gates.Set
	ratchetKinds map[gates.Kind]bool
}

// deriveSweep derives the pass's graph and gates from the tree as it stands.
// A pass derives them at its start and again whenever an absorb changed the
// tree under it. sweepGraphSound asks the kernel whether the graph has an
// order and fails closed when it does not, before any node is attempted.
func (r *recurseRun) deriveSweep(ctx context.Context, pass int) (*sweep, error) {
	derived, err := deriveRecurseDAG(ctx, r.root)
	if err != nil {
		return nil, err
	}
	if err := sweepGraphSound(r.policy.k, derived); err != nil {
		return nil, err
	}
	r.allNodes = derived
	nodes := derived
	if len(r.cfg.Subsystems) > 0 {
		nodes, err = FilterDAG(derived, r.cfg.Subsystems)
		if err != nil {
			return nil, err
		}
		if err := assertSweepGraph(r.policy.k, nodes); err != nil {
			return nil, err
		}
	}
	if err := assertSweepPass(r.policy.k, pass); err != nil {
		return nil, err
	}
	set, err := gates.Detect(r.root)
	if err != nil {
		return nil, err
	}
	r.noteUnavailable(set)
	ratchetKinds, err := r.policy.ratchetKinds()
	if err != nil {
		return nil, err
	}
	byID := make(map[string]SubsystemNode, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}
	return &sweep{nodes: nodes, byID: byID, set: set, ratchetKinds: ratchetKinds}, nil
}

func (r *recurseRun) pass(ctx context.Context, pass int, done map[string]bool) error {
	if _, err := r.safePoint(ctx, pass); err != nil {
		return err
	}
	// The graph and the gates are re-derived each pass: the loop changes the
	// code, and the code is what they are derived from. The loop below asks the
	// kernel for the next node one node at a time; it does not replay a list
	// computed here.
	sw, err := r.deriveSweep(ctx, pass)
	if err != nil {
		return err
	}
	// A resumed pass's finished nodes are visits. The next-node rule skips
	// them; there is no separate skip.
	for id := range done {
		if err := assertNodeVisited(r.policy.k, pass, id); err != nil {
			return err
		}
	}

	keptBefore := r.result.Kept
	if len(r.state) == 0 && !r.loadWorkspaceState(ctx, pass) {
		if err := r.measureWorkspace(ctx, sw.set, sw.nodes); err != nil {
			return err
		}
		r.saveWorkspaceState(ctx, pass)
	} else {
		r.seedSeenFromState()
		r.saveWorkspaceState(ctx, pass)
	}
	if err := r.journal.append(recurseRecord{Step: stepPassStart, Pass: pass, Open: r.openCount()}); err != nil {
		return err
	}
	r.logf("recurse pass %d: %d nodes, %d open findings", pass, len(sw.nodes), r.openCount())

	for {
		complete, err := sweepPassComplete(r.policy.k, pass)
		if err != nil {
			return err
		}
		if complete {
			break
		}
		if err := r.boundary(ctx, pass); err != nil {
			return err
		}
		// Between visits nothing is in flight and the tree is clean: the one
		// place the run takes in its base and moves onto its own new binary.
		fresh, err := r.safePoint(ctx, pass)
		if err != nil {
			return err
		}
		if fresh {
			// The merge changed the tree: derive the graph and the gates
			// again, measure the workspace again, and ask the kernel afresh.
			if sw, err = r.deriveSweep(ctx, pass); err != nil {
				return err
			}
			if err := r.measureWorkspace(ctx, sw.set, sw.nodes); err != nil {
				return err
			}
			r.saveWorkspaceState(ctx, pass)
			r.logf("recurse pass %d: %d nodes after the absorb, %d open findings", pass, len(sw.nodes), r.openCount())
			continue
		}
		id, err := sweepNextNode(r.policy.k)
		if err != nil {
			return err
		}
		if id == "" {
			return sweepStuckError(r.policy.k)
		}
		node, ok := sw.byID[id]
		if !ok {
			return fmt.Errorf("recurse: the kernel's next node %q is not in this pass", id)
		}
		if err := r.visit(ctx, pass, node, sw.nodes, sw.set, sw.ratchetKinds); err != nil {
			return err
		}
		if err := assertNodeVisited(r.policy.k, pass, id); err != nil {
			return err
		}
	}

	if r.result.Kept != keptBefore {
		if err := r.measureWorkspace(ctx, sw.set, sw.nodes); err != nil {
			return err
		}
	}
	r.saveWorkspaceState(ctx, pass+1)
	r.seenLastPass, r.seenThisPass = r.seenThisPass, map[string]bool{}
	return r.journal.append(recurseRecord{Step: stepPassEnd, Pass: pass, Open: r.openCount()})
}

func (r *recurseRun) seedSeenFromState() {
	r.seenMu.Lock()
	defer r.seenMu.Unlock()
	if r.seenThisPass == nil {
		r.seenThisPass = map[string]bool{}
	}
	for _, run := range r.state {
		for _, f := range run.findings {
			r.seenThisPass[f.ID] = true
		}
	}
}

func hasCrossCuttingNode(nodes []SubsystemNode) bool {
	for _, n := range nodes {
		if n.CrossCutting {
			return true
		}
	}
	return false
}

func (r *recurseRun) isFocusedSweep(nodes []SubsystemNode) bool {
	return len(r.cfg.Subsystems) > 0 && len(nodes) > 0 && !hasCrossCuttingNode(nodes)
}

func goPackagePatterns(nodes []SubsystemNode) []string {
	seen := make(map[string]bool, len(nodes))
	var out []string
	for _, n := range nodes {
		if n.CrossCutting {
			continue
		}
		paths := n.Paths
		if len(paths) == 0 && n.ID != "" {
			paths = []string{n.ID}
		}
		for _, p := range paths {
			pkg := "./" + strings.TrimPrefix(filepath.ToSlash(p), "./")
			if p == "." || pkg == "./." {
				pkg = "."
			}
			if !seen[pkg] {
				seen[pkg] = true
				out = append(out, pkg)
			}
		}
	}
	return out
}

func scopeGateToNodes(g gates.Gate, nodes []SubsystemNode, focused bool) gates.Gate {
	if g.Scope != gates.ScopeAll || g.Language != "go" {
		return g
	}
	if !focused {
		// A whole-workspace Go test run may use Go's test cache whatever the
		// workspace's size: the cache is keyed on each package's inputs, so a
		// cached pass is as sound for three nodes as for three hundred.
		if g.Kind == gates.Test {
			var argv []string
			stripped := false
			for _, arg := range g.Argv {
				if arg == "-count=1" || arg == "-test.count=1" {
					stripped = true
					continue
				}
				argv = append(argv, arg)
			}
			if stripped {
				cp := g
				cp.Argv = argv
				return cp
			}
		}
		return g
	}
	pkgs := goPackagePatterns(nodes)
	if len(pkgs) == 0 {
		return g
	}
	var argv []string
	replaced := false
	for _, arg := range g.Argv {
		if arg == "./..." {
			argv = append(argv, pkgs...)
			replaced = true
		} else {
			argv = append(argv, arg)
		}
	}
	if !replaced {
		return g
	}
	cp := g
	cp.Argv = argv
	return cp
}

func (r *recurseRun) noteUnavailable(set gates.Set) {
	r.result.UnavailableGates = r.result.UnavailableGates[:0]
	for _, u := range set.Unavailable {
		r.result.UnavailableGates = append(r.result.UnavailableGates, u.Gate.ID+": "+u.Reason)
	}
}

// measureWorkspace runs every workspace-scoped gate.
func (r *recurseRun) measureWorkspace(ctx context.Context, set gates.Set, nodes []SubsystemNode) error {
	focused := r.isFocusedSweep(nodes)
	var all []gates.Gate
	for _, g := range set.Gates {
		if g.Scope == gates.ScopeAll {
			if focused && g.Kind == gates.Audit {
				continue
			}
			all = append(all, g)
		}
	}
	if len(all) == 0 {
		r.reportUnattributed()
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	sessionlog.EmitLiveProgress(ctx, sessionlog.LiveEvent{
		Kind: "step",
		Text: fmt.Sprintf("recurse: measuring %d workspace gate(s)", len(all)),
	})
	r.logf("recurse: measuring %d workspace baseline gate(s)...", len(all))
	runs := make([]gateRun, len(all))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, g := range all {
		wg.Add(1)
		go func(idx int, gate gates.Gate) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			runs[idx] = r.measure(ctx, gate, "", nodes)
			r.logf("recurse baseline [%s]: %s (%d finding(s))", gate.ID, strings.TrimPrefix(runs[idx].verdict(), "/"), len(runs[idx].findings))
		}(i, g)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	for i, g := range all {
		r.state[gateKey(g.ID, "")] = runs[i]
	}
	r.reportUnattributed()
	return nil
}

// measure runs one gate and attributes its findings to nodes. A node-scoped
// run's findings belong to the node it ran for; a workspace run's to the node
// whose directory holds the finding's target, or RecurseUnattributedNodeID
// when none does. A node that is a collapsed import cycle runs the gate once
// per directory, and fails if any run fails.
func (r *recurseRun) measure(ctx context.Context, g gates.Gate, nodeID string, nodes []SubsystemNode) gateRun {
	focused := r.isFocusedSweep(nodes)
	if nodeID == "" {
		g = scopeGateToNodes(g, nodes, focused)
	}
	var snapshot string
	if r.cfg.Mission != nil {
		snapshot, _ = evidence.Snapshot(ctx, r.root)
	}
	paths := []string{""}
	if nodeID != "" {
		paths = []string{nodeID}
		if n, ok := nodeByID(nodes, nodeID); ok && len(n.Paths) > 0 {
			paths = n.Paths
		}
	}
	run := gateRun{
		byFinding:     map[string]gates.Result{},
		findingPath:   map[string]string{},
		allFindingIDs: map[string]bool{},
	}
	var combined strings.Builder
	for i, path := range paths {
		res := gates.Run(ctx, r.root, g, path)
		run.invocations = append(run.invocations, res)
		if res.Truncated || strings.Contains(res.Output, " bytes dropped] ...") {
			run.truncated = true
		}
		all := gates.FindingsAll(r.root, res)
		var kept []gates.Finding
		for j := range all {
			if nodeID != "" {
				all[j].Node = nodeID
			} else {
				all[j].Node = attributeNodeInRoot(r.root, all[j].Target, nodes)
				if focused && all[j].Node == RecurseUnattributedNodeID && len(r.allNodes) > 0 {
					if other := attributeNodeInRoot(r.root, all[j].Target, r.allNodes); other != RecurseUnattributedNodeID {
						// In a focused subsystem sweep, findings that belong to
						// another known subsystem outside the focused set are
						// out of scope rather than unattributed.
						continue
					}
				}
			}
			id := all[j].ID
			run.allFindingIDs[id] = true
			if _, exists := run.byFinding[id]; !exists {
				run.byFinding[id] = res
				run.findingPath[id] = path
			}
			r.seenMu.Lock()
			if r.seenThisPass != nil {
				r.seenThisPass[id] = true
			}
			r.seenMu.Unlock()
			if len(kept) < gates.MaxFindingsPerRun {
				kept = append(kept, all[j])
			}
		}
		run.findings = append(run.findings, kept...)
		if i == 0 {
			run.result = res
			continue
		}
		// Combine: the first failure's command is the check, every run's
		// output is the evidence, and one unverified run leaves the whole
		// node unverified.
		if i == 1 {
			combined.WriteString(run.result.Output)
		}
		combined.WriteByte('\n')
		combined.WriteString(res.Output)
		if run.result.Passed && !res.Passed {
			run.result.Argv, run.result.ExitCode = res.Argv, res.ExitCode
		}
		run.result.Passed = run.result.Passed && res.Passed
		if run.result.Err == nil {
			run.result.Err = res.Err
		}
	}
	if len(paths) > 1 {
		run.result.Output = combined.String()
		run.result.Truncated = run.truncated
	}
	if r.cfg.Mission != nil && snapshot != "" {
		if after, err := evidence.Snapshot(ctx, r.root); err == nil && after == snapshot {
			run.snapshot = snapshot
		}
	}
	return run
}

func nodeByID(nodes []SubsystemNode, id string) (SubsystemNode, bool) {
	for _, n := range nodes {
		if n.ID == id {
			return n, true
		}
	}
	return SubsystemNode{}, false
}

// RecurseUnattributedNodeID is not a DAG node. A workspace finding whose
// target is not in any subsystem directory is reported on
// RecurseCycleResult.Unattributed and is not visited. Wiring is a real
// cross-cutting subsystem; a failure with no location is not evidence it
// belongs there. "." is the module root, so an unlocated target must not
// use that spelling either.
const RecurseUnattributedNodeID = "unattributed"

// attributeNode names the node whose directory holds target. target is a
// file, a package directory, or either of those plus "::" and a test name.
// The module root is the directory "."; a file with no slash (main.go)
// lives there, and ".::TestRoot" is that package's test. A target the
// output did not locate (gates.UnattributedTarget) and a target in no
// node's directory -- an unresolved import path such as
// "example.com/r7b/testsfail::TestFails" — are RecurseUnattributedNodeID.
func attributeNode(target string, nodes []SubsystemNode) string {
	return attributeNodeInRoot("", target, nodes)
}

func attributeNodeInRoot(root, target string, nodes []SubsystemNode) string {
	t, _, _ := strings.Cut(target, "::")
	// "<unattributed>" has no slash. Checked before the root-file rule so
	// the module root does not claim a failure that named no location.
	if t == "" || t == gates.UnattributedTarget {
		return RecurseUnattributedNodeID
	}
	best, bestLen := "", -1
	rootID := ""
	var rootNode SubsystemNode
	for _, n := range nodes {
		for _, p := range n.Paths {
			if p == "." {
				if rootID == "" {
					rootID = n.ID
					rootNode = n
				}
				continue
			}
			if (t == p || strings.HasPrefix(t, p+"/")) && len(p) > bestLen {
				best, bestLen = n.ID, len(p)
			}
		}
	}
	if t == "." {
		if rootID != "" {
			return rootID
		}
		return RecurseUnattributedNodeID
	}
	if best != "" {
		return best
	}
	// A root file ("main.go") has no package directory in front of it.
	// A length-1 package directory already won above, so this does not
	// steal "a" or "a/x.go".
	if rootID != "" && !strings.Contains(t, "/") {
		return rootID
	}
	// A root Cargo crate ("." with language "rust") owns its descendant .rs
	// source files (such as "src/main.rs") when no nested member crate matched.
	if rootID != "" && slices.Contains(rootNode.Languages, "rust") && isAdmittedRustSource(root, t) {
		return rootID
	}
	return RecurseUnattributedNodeID
}

func isAdmittedRustSource(root, rel string) bool {
	rel = filepath.ToSlash(strings.TrimSpace(rel))
	if !strings.HasSuffix(rel, ".rs") || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") || strings.Contains(rel, "/../") {
		return false
	}
	if root == "" {
		return true
	}
	abs := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Stat(abs)
	if err != nil || info.IsDir() {
		return false
	}
	if mem, err := workspace.For(root); err == nil {
		if ok, admErr := mem.Admit(abs, false); admErr != nil || !ok {
			return false
		}
	}
	return true
}

// reportUnattributed rebuilds RecurseCycleResult.Unattributed from the
// current measurement and logs each finding once. The sweep never visits
// RecurseUnattributedNodeID, so this is how those findings surface.
func (r *recurseRun) reportUnattributed() {
	if r.notedUnattributed == nil {
		r.notedUnattributed = map[string]bool{}
	}
	type item struct {
		id   string
		line string
	}
	var items []item
	seen := map[string]bool{}
	for _, run := range r.state {
		for _, f := range run.findings {
			if f.Node != RecurseUnattributedNodeID || f.ID == "" || seen[f.ID] {
				continue
			}
			seen[f.ID] = true
			items = append(items, item{id: f.ID, line: f.Gate + " " + f.Target + ": " + f.Message})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].line != items[j].line {
			return items[i].line < items[j].line
		}
		return items[i].id < items[j].id
	})
	if len(items) == 0 {
		r.result.Unattributed = nil
		return
	}
	lines := make([]string, len(items))
	for i, it := range items {
		lines[i] = it.line
		if !r.notedUnattributed[it.id] {
			r.notedUnattributed[it.id] = true
			if r.out != nil {
				r.logf("recurse: unattributed finding %s", it.line)
			}
		}
	}
	r.result.Unattributed = lines
}

func (r *recurseRun) openCount() int {
	seen := map[string]bool{}
	for _, run := range r.state {
		for _, f := range run.findings {
			seen[f.ID] = true
		}
	}
	return len(seen)
}

// nodeGates are the node-scoped gates that run on node.
func nodeGates(set gates.Set, node SubsystemNode) []gates.Gate {
	if node.CrossCutting {
		return nil
	}
	var out []gates.Gate
	for _, g := range set.Gates {
		if g.Scope == gates.ScopeNode && g.AppliesTo(node.Languages) {
			out = append(out, g)
		}
	}
	return out
}

// open forwards every measured finding attributed to this node. Kind and
// language do not establish coverage: independent commands keep independent
// identities, and the kernel decides which eligible finding to attempt.
func (r *recurseRun) open(node SubsystemNode, own []gates.Gate, set gates.Set) []gates.Finding {
	var out []gates.Finding
	for _, g := range own {
		out = append(out, r.state[gateKey(g.ID, node.ID)].findings...)
	}
	for _, g := range set.Gates {
		if g.Scope != gates.ScopeAll {
			continue
		}
		for _, f := range r.state[gateKey(g.ID, "")].findings {
			if f.Node == node.ID {
				out = append(out, f)
			}
		}
	}
	for _, f := range r.efOpen {
		if f.Node == node.ID {
			out = append(out, f)
		}
	}
	gates.SortFindings(out)
	return out
}

func (r *recurseRun) regressions(open []gates.Finding) map[string]bool {
	if r.seenLastPass == nil {
		return nil
	}
	out := map[string]bool{}
	for _, f := range open {
		if _, group := r.efGroups[f.ID]; group {
			// An error-free group is measured by snapshots, not by the
			// pass's gate runs; "absent last pass" says nothing about it.
			continue
		}
		if !r.seenLastPass[f.ID] {
			out[f.ID] = true
		}
	}
	return out
}

func (r *recurseRun) visit(ctx context.Context, pass int, node SubsystemNode, nodes []SubsystemNode, set gates.Set, ratchetKinds map[gates.Kind]bool) error {
	own := nodeGates(set, node)
	for _, g := range own {
		if err := ctx.Err(); err != nil {
			return err
		}
		r.state[gateKey(g.ID, node.ID)] = r.measure(ctx, g, node.ID, nodes)
	}
	if err := r.refreshGates(ctx, nodes); err != nil {
		return err
	}
	open := r.open(node, own, set)
	r.logf("recurse visit [%s]: %d open finding(s)", node.ID, len(open))
	scope := visitScope{pass: pass, node: node, nodes: nodes, set: set, own: own, ratchetKinds: ratchetKinds}
	if err := r.journal.append(recurseRecord{Step: stepVisit, Pass: pass, Node: node.ID, Open: len(open)}); err != nil {
		return err
	}
	if err := r.policy.beginVisit(); err != nil {
		return err
	}
	if err := r.policy.visit(node.ID, open, r.regressions(open), r.efGroups); err != nil {
		return err
	}
	for {
		if err := r.boundary(ctx, pass); err != nil {
			return err
		}
		id, err := r.policy.next()
		if err != nil {
			return err
		}
		if id == "" {
			break
		}
		if err := r.attempt(ctx, scope, id, open); err != nil {
			return err
		}
		if err := r.refreshGates(ctx, nodes); err != nil {
			return err
		}
		open = r.open(node, own, set)
		if err := r.policy.visit(node.ID, open, r.regressions(open), r.efGroups); err != nil {
			return err
		}
	}
	// Fixing what is red is the floor; every visit, red or green, ends with
	// one measured improvement attempt.
	if err := r.boundary(ctx, pass); err != nil {
		return err
	}
	if err := r.improve(ctx, scope); err != nil {
		return err
	}
	open = r.open(node, own, set)
	return r.journal.append(recurseRecord{Step: stepVisitDone, Pass: pass, Node: node.ID, Open: len(open)})
}

// inFlight is written before an attempt runs and removed after its ratchet,
// so a run killed in between can put the tree back on its next start.
type inFlight struct {
	MissionState    string   `json:"mission_state,omitempty"`
	Cycle           int      `json:"cycle"`
	Pass            int      `json:"pass"`
	Node            string   `json:"node"`
	Finding         string   `json:"finding"`
	Angle           string   `json:"angle,omitempty"`
	UntrackedBefore []string `json:"untracked_before"`
}

func inFlightPath(root string) string {
	return filepath.Join(root, ".nerd", "recurse", "inflight.json")
}

// visitScope is what one visit's attempts share.
type visitScope struct {
	pass         int
	node         SubsystemNode
	nodes        []SubsystemNode
	set          gates.Set
	own          []gates.Gate
	ratchetKinds map[gates.Kind]bool
}

// attemptSpec is one attempt: a fix of a finding, or an improvement.
type attemptSpec struct {
	finding   *gates.Finding
	evidence  string
	check     []string
	okExit    []int
	checkEnv  map[string]string
	targetKey string
	angle     string
	describe  string
	subject   string
	// group is an error-free finding group's attempt (recurse_error_free.go);
	// its witness, check, decides the target.
	group *gates.FindingGroup
}

// attempt tries to fix the finding the kernel picked.
func (r *recurseRun) attempt(ctx context.Context, v visitScope, id string, open []gates.Finding) error {
	var target gates.Finding
	for _, f := range open {
		if f.ID == id {
			target = f
		}
	}
	if target.ID == "" {
		return fmt.Errorf("recurse: the kernel picked %s, which is not open on %s", id, v.node.ID)
	}
	if err := r.policy.attempted(id); err != nil {
		return err
	}
	if group, ok := r.efGroups[id]; ok {
		return r.run(ctx, v, errorFreeSpec(target, group, v.node))
	}
	source := r.sourceOf(target, v.node)
	return r.run(ctx, v, attemptSpec{
		finding:   &target,
		evidence:  source.result.Output,
		check:     append([]string(nil), source.result.Argv...),
		okExit:    append([]int(nil), source.result.Gate.OKExitCodes...),
		checkEnv:  cloneStringMap(source.result.Gate.Env),
		targetKey: gateKey(target.Gate, sourceNode(target, v.node, v.set)),
		describe:  fmt.Sprintf("%s (%s)", target.Message, target.Gate),
		subject:   fmt.Sprintf("recurse: %s: %s", v.node.ID, oneLine(target.Message)),
	})
}

// improve runs the visit's improvement step from the angle the kernel aims it
// at. A node where the pass's angle has nothing to measure is skipped, and the
// journal says so.
func (r *recurseRun) improve(ctx context.Context, v visitScope) error {
	if v.node.CrossCutting {
		return nil
	}
	measurable := r.metrics(v.node, v.own, r.state)
	prerequisite := r.cfg.Mission != nil && len(r.cfg.Subsystems) > 0 && !slices.Contains(r.cfg.Subsystems, v.node.ID)
	angle, err := r.policy.improveAngle(v.node.ID, v.pass, measurable, prerequisite)
	if err != nil {
		return err
	}
	if angle == "" {
		reason := "the pass's angle has no measurable metric on this node"
		if prerequisite {
			reason = "dependency measured for a focused mission"
		}
		r.logf("recurse: %s: no improvement this pass (%s)", v.node.ID, reason)
		return r.journal.append(recurseRecord{Step: stepImproveSkipped, Pass: v.pass, Node: v.node.ID, Detail: reason})
	}
	if !hasGateKind(v.own, gates.Test) && !hasApplicableWorkspaceTest(v.set.Gates, v.node.Languages) {
		r.logf("recurse: %s: no improvement this pass (no runnable test gate can verify this node)", v.node.ID)
		return r.journal.append(recurseRecord{Step: stepImproveSkipped, Pass: v.pass, Node: v.node.ID, Angle: angle, Detail: "the configured test scope cannot currently certify this improvement"})
	}
	return r.run(ctx, v, attemptSpec{
		angle:    angle,
		describe: "improve: " + angle,
		subject:  fmt.Sprintf("recurse: %s: %s", v.node.ID, angle),
	})
}

func hasGateKind(gs []gates.Gate, kind gates.Kind) bool {
	for _, g := range gs {
		if g.Kind == kind {
			return true
		}
	}
	return false
}

func hasApplicableWorkspaceTest(gs []gates.Gate, languages []string) bool {
	for _, g := range gs {
		if g.Scope == gates.ScopeAll && g.Kind == gates.Test && g.AppliesTo(languages) {
			return true
		}
	}
	return false
}

// run is one attempt from start to verdict: record it in flight, hand it to
// the executor, re-measure, let the kernel judge, keep or revert.
func (r *recurseRun) run(ctx context.Context, v visitScope, spec attemptSpec) (runErr error) {
	node := v.node
	r.cycle++
	cycle := r.cycle
	r.result.Cycles++
	findingID := ""
	if spec.finding != nil {
		findingID = spec.finding.ID
	}
	before := r.metrics(node, v.own, r.state)

	untracked, err := r.git.untracked(ctx)
	if err != nil {
		return err
	}
	dirtyBefore := r.captureDirtyBefore(ctx, untracked)
	flight := inFlight{Cycle: cycle, Pass: v.pass, Node: node.ID, Finding: findingID, Angle: spec.angle, UntrackedBefore: sortedSet(untracked)}
	if r.cfg.Mission != nil {
		flight.MissionState = r.cfg.Mission.path
	}
	if err := writeInFlight(r.root, flight); err != nil {
		return err
	}
	if err := r.journal.append(recurseRecord{Step: stepAttempt, Pass: v.pass, Cycle: cycle, Node: node.ID, Finding: findingID, Angle: spec.angle, Detail: spec.describe}); err != nil {
		return err
	}
	r.logf("recurse cycle %d: %s: %s", cycle, node.ID, spec.describe)

	a := RecurseAttempt{
		Pass: v.pass, Cycle: cycle, Node: node, Evidence: spec.evidence, Check: append([]string(nil), spec.check...),
		OKExitCodes: append([]int(nil), spec.okExit...),
		CheckEnv:    cloneStringMap(spec.checkEnv),
		Angle:       spec.angle, Metrics: before, NorthStar: r.northStar(node),
		Prior: r.prior[priorKey(findingID, node.ID, spec.angle)],
	}
	if spec.finding != nil {
		a.Finding = *spec.finding
		a.WitnessSnapshot = r.state[spec.targetKey].snapshot
	}
	if r.cfg.Mission != nil {
		base, err := r.git.run(ctx, nil, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		a.BaseRevision = strings.TrimSpace(base)
		if err := r.cfg.Mission.prepare(ctx, &a); err != nil {
			// Deliberation is read-only. Nothing was handed to the executor.
			if journalErr := r.journal.append(recurseRecord{Step: stepMissionDeferred, Pass: v.pass, Cycle: cycle, Node: node.ID,
				Finding: findingID, Angle: spec.angle, Outcome: outcomeUnverified, Detail: "design not executed: " + err.Error()}); journalErr != nil {
				return errors.Join(err, journalErr)
			}
			if removeErr := os.Remove(inFlightPath(r.root)); removeErr != nil {
				return errors.Join(err, removeErr)
			}
			return err
		}
	}
	var usageBefore int
	if r.cfg.Mission != nil {
		_, _, usageBefore = r.cfg.Mission.meter.snapshot()
	}
	owned, execErr := r.cfg.Execute(ctx, a)
	compensated, adoptionStarted := false, false
	defer func() {
		if r.cfg.Mission == nil || runErr == nil || compensated || adoptionStarted {
			return
		}
		_, undoErr := r.undoOwned(context.WithoutCancel(ctx), untracked, owned)
		if undoErr != nil {
			runErr = errors.Join(runErr, undoErr)
		}
	}()
	if r.cfg.Mission != nil {
		r.cfg.Mission.meter.phaseEnded(usageBefore)
		if err := r.cfg.Mission.recordWrites(owned); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		// Stopped mid-attempt: undo the attempt's own writes now rather than
		// leave them for the next start. The in-flight record stays until
		// that succeeds; the journal names what was left in place.
		if detail, err := r.undoOwned(context.WithoutCancel(ctx), untracked, owned); err == nil {
			compensated = true
			_ = r.journal.append(recurseRecord{Step: stepRatchet, Pass: v.pass, Cycle: cycle, Node: node.ID, Finding: findingID, Angle: spec.angle,
				Outcome: outcomeReverted, Detail: strings.TrimSpace("stopped mid-attempt; " + detail)})
			_ = os.Remove(inFlightPath(r.root))
			if r.cfg.Mission != nil {
				rec := recurseRecord{Cycle: cycle, Outcome: outcomeReverted, Detail: "canceled; " + detail}
				if err := r.cfg.Mission.finish(context.WithoutCancel(ctx), rec, "", "/unknown"); err != nil {
					return errors.Join(ctx.Err(), err)
				}
			}
		}
		return ctx.Err()
	}

	changed, err := r.changedByAttempt(ctx, untracked)
	if err != nil {
		return err
	}
	if changed, err = r.discardBuiltExecutables(ctx, changed, untracked); err != nil {
		return err
	}
	adoptNodeID := ""
	if a.Mission == nil && (spec.finding != nil || len(owned) > 0) {
		adoptNodeID = node.ID
	}
	changed = r.filterAttemptChanges(changed, dirtyBefore, owned, a.Mission != nil, adoptNodeID, v.nodes)
	after := map[string]gateRun{}
	afterMetrics := before
	if len(changed) > 0 {
		for _, g := range v.own {
			after[gateKey(g.ID, node.ID)] = r.measure(ctx, g, node.ID, v.nodes)
		}
		needsWorkspaceTest := spec.finding == nil && spec.angle != "" && !hasGateKind(v.own, gates.Test)
		for _, g := range v.set.Gates {
			isTarget := spec.finding != nil && g.ID == spec.finding.Gate
			isImproveTest := needsWorkspaceTest && g.Kind == gates.Test && g.AppliesTo(node.Languages)
			if g.Scope == gates.ScopeAll && (v.ratchetKinds[g.Kind] || isTarget || isImproveTest) {
				after[gateKey(g.ID, "")] = r.measure(ctx, g, "", v.nodes)
			}
		}
		merged := make(map[string]gateRun, len(r.state)+len(after))
		for k, run := range r.state {
			merged[k] = run
		}
		for k, run := range after {
			merged[k] = run
		}
		afterMetrics = r.metrics(node, v.own, merged)
	}

	in := ratchetInput{
		Cycle: cycle, TargetID: findingID, Improve: spec.angle,
		Before: before, After: afterMetrics,
		Changed: len(changed) > 0, Forbidden: r.forbidden(changed),
	}
	if a.Mission != nil {
		last := map[string]observation.FileWrite{}
		for _, write := range owned {
			path := write.Path
			if !filepath.IsAbs(path) {
				path = filepath.Join(r.root, filepath.FromSlash(path))
			}
			last[filepath.Clean(path)] = write
		}
		for _, path := range changed {
			abs := filepath.Join(r.root, filepath.FromSlash(path))
			write, attributed := last[abs]
			if !attributed || !write.Before.Known || !write.After.Known || !holds(abs, write.After) {
				in.Forbidden = append(in.Forbidden, path)
			}
			if _, pinned := a.Mission.VerificationInputs[abs]; pinned {
				in.Forbidden = append(in.Forbidden, path)
			}
			for _, scope := range a.Mission.ProtectedPaths {
				if missionPathWithin(path, scope) {
					in.Forbidden = append(in.Forbidden, path)
					break
				}
			}
			inside := false
			for _, scope := range a.Mission.Scope {
				if missionPathWithin(path, scope) {
					inside = true
				}
			}
			if !inside {
				in.Forbidden = append(in.Forbidden, path)
			}
		}
	}
	var gatesAfter *gates.Snapshot
	if r.cfg.MeasureGates != nil && r.gateBaseline != nil && len(changed) > 0 {
		s := r.cfg.MeasureGates(ctx, goPackagesOf(changed))
		gatesAfter = &s
		before := r.gateBaseline.RestrictTo(s)
		in.GatesBefore, in.GatesAfter = &before, gatesAfter
		r.cyclesSinceFull++
	}
	witnessRan := false
	if spec.group != nil && len(changed) > 0 {
		// The group's witness decides its target: the gate over the
		// package with only the group's check, exit 0 when none remains.
		res, err := gates.RunWitness(ctx, r.root, spec.check)
		witnessRan = true
		in.TargetOK = err == nil && res.Passed
		switch {
		case err != nil:
			r.logf("recurse cycle %d: the witness %s could not run: %v", cycle, strings.Join(spec.check, " "), err)
		case !res.Passed:
			// The witness's own words say why the target is still open.
			r.logf("recurse cycle %d: the witness %s exited %d:\n%s", cycle, strings.Join(spec.check, " "), res.ExitCode, strings.TrimSpace(res.Output))
		}
	}
	keys := make([]string, 0, len(after))
	for k := range after {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	targetUnverified := false
	for _, k := range keys {
		b, a := r.state[k], after[k]
		if a.result.Gate.Kind == gates.Test && !a.result.Unverified() && a.hasTestEvidence() {
			in.Tested = true
		}
		bCount := b.totalFindings()
		aCount := a.totalFindings()
		if !a.result.Passed && a.truncated && aCount <= bCount {
			aCount = bCount + 1
		}
		in.Gates = append(in.Gates, ratchetGate{
			Gate: k, Before: b.verdict(), After: a.verdict(),
			BeforeCount: bCount, AfterCount: aCount,
		})
		if spec.finding != nil && !witnessRan && k == spec.targetKey {
			targetUnverified = a.result.Unverified()
			targetTestEvidenceMissing := a.result.Gate.Kind == gates.Test && a.lacksTestEvidenceForTarget(r.root, b, findingID)
			targetTruncatedFail := !a.result.Passed && a.truncated
			in.TargetOK = !targetUnverified && !targetTestEvidenceMissing && !targetTruncatedFail && !a.hasFinding(findingID)
		}
	}
	verdict, err := r.policy.ratchet(in)
	if err != nil {
		return err
	}
	missionAfter, missionWitness := "", "/unknown"
	if r.cfg.Mission != nil {
		missionAfter, err = evidence.Snapshot(ctx, r.root)
		if err != nil {
			return err
		}
		if spec.finding != nil && in.TargetOK && a.WitnessSnapshot != "" &&
			a.WitnessSnapshot == a.Mission.Before && after[spec.targetKey].snapshot == missionAfter {
			missionWitness = "/resolved"
		}
		if err := r.cfg.Mission.recordChecks(r.state, after, missionAfter, in.GatesBefore, in.GatesAfter); err != nil {
			return err
		}
	}

	rec := recurseRecord{Step: stepRatchet, Pass: v.pass, Cycle: cycle, Node: node.ID, Finding: findingID, Angle: spec.angle, Metrics: metricsDelta(before, afterMetrics)}
	if execErr != nil {
		rec.Detail = "executor: " + execErr.Error()
	}
	if gatesAfter != nil {
		worse, err := r.policy.regressedGates(in.GatesBefore.ID, gatesAfter.ID)
		if err != nil {
			return err
		}
		if len(worse) > 0 {
			rec.Detail = strings.TrimSpace(rec.Detail + " error-free gates worse: " + strings.Join(worse, ", "))
		}
		unadmitted, err := r.policy.unadmittedGates(in.GatesBefore.ID, gatesAfter.ID)
		if err != nil {
			return err
		}
		if len(unadmitted) > 0 {
			rec.Detail = strings.TrimSpace(rec.Detail + " error-free gates not compared: " + strings.Join(unadmitted, ", "))
		}
	}
	switch verdict {
	case ratchetKeep:
		trailer := findingID
		if trailer == "" {
			trailer = "improve:" + spec.angle
		}
		// Once adoption begins, a failed acknowledgement is ambiguous. Retain
		// the durable intent for reconciliation rather than undo a possible commit.
		adoptionStarted = true
		hash, err := r.git.commit(ctx, changed, spec.subject, cycle, trailer)
		if err != nil {
			return err
		}
		for k, run := range after {
			r.state[k] = run
		}
		r.saveWorkspaceState(ctx, v.pass)
		r.noteTreeChange(changed)
		if gatesAfter != nil {
			merged := r.gateBaseline.Overlay(*gatesAfter)
			r.gateBaseline = &merged
			r.efDirty = true
		}
		r.reportUnattributed()
		rec.Outcome, rec.Commit = outcomeKept, hash
		r.result.Kept++
		if spec.angle != "" {
			r.result.Improved++
		}
	case ratchetRefuse, ratchetRevert:
		// Read what the attempt did before the revert erases it.
		rec.Tried = r.git.attemptDiff(ctx, changed, recurseEvidenceLimit)
		detail, err := r.undoOwned(ctx, untracked, owned)
		if err != nil {
			return err
		}
		compensated = true
		rec.Detail = strings.TrimSpace(rec.Detail + " " + detail)
		rec.Outcome = outcomeReverted
		switch {
		case verdict == ratchetRefuse:
			rec.Outcome = outcomeRefused
			rec.Detail = strings.TrimSpace("wrote forbidden paths: " + strings.Join(in.Forbidden, ", ") + " " + rec.Detail)
			r.result.Refused++
		case targetUnverified:
			rec.Outcome = outcomeUnverified
			r.result.Unverified++
		default:
			r.result.Reverted++
		}
		if spec.finding != nil {
			rec.Signature = r.failureSignature(cycle, *spec.finding, after[spec.targetKey], len(changed) > 0)
		}
		rec.Why = r.revertReason(cycle, rec)
	default:
		return fmt.Errorf("recurse: unknown ratchet verdict %q", verdict)
	}
	if err := r.policy.endCycle(); err != nil {
		return err
	}
	switch {
	case spec.finding != nil:
		err = r.policy.attempt(findingID, node.ID, cycle, rec.Outcome, rec.Signature)
	case rec.Outcome == outcomeKept:
		err = r.policy.nodeKept(node.ID, cycle)
	}
	if err != nil {
		return err
	}
	if err := r.journal.append(rec); err != nil {
		return err
	}
	if r.cfg.Mission != nil {
		if err := r.cfg.Mission.finish(ctx, rec, missionAfter, missionWitness); err != nil {
			return err
		}
	}
	if rec.Outcome != outcomeKept {
		r.rememberRevert(rec)
	}
	if rec.Outcome == outcomeKept {
		r.logf("recurse cycle %d [%s]: kept %.9s %s", cycle, node.ID, rec.Commit, rec.Metrics)
	} else if why := strings.TrimSpace(rec.Why); why != "" {
		r.logf("recurse cycle %d [%s]: %s %s (%s)", cycle, node.ID, strings.TrimPrefix(rec.Outcome, "/"), rec.Metrics, why)
	} else {
		r.logf("recurse cycle %d [%s]: %s %s", cycle, node.ID, strings.TrimPrefix(rec.Outcome, "/"), rec.Metrics)
	}
	if err := os.Remove(inFlightPath(r.root)); err != nil {
		return err
	}
	if rec.Outcome == outcomeKept && r.cfg.OnKept != nil {
		r.cfg.OnKept(ctx, changed)
	}
	return nil
}

// metrics measures the numbers an attempt is judged by, reading coverage
// from the node's test runs in runs.
func (r *recurseRun) metrics(node SubsystemNode, own []gates.Gate, runs map[string]gateRun) map[string]int {
	m := map[string]int{}
	if n, err := gates.CountTests(r.root); err == nil {
		m[gates.MetricTests] = n
	} else {
		r.logf("recurse test count unavailable: %v", err)
	}
	if !node.CrossCutting && len(node.Paths) > 0 {
		if n, err := gates.SourceLines(r.root, node.Paths, slices.Contains(node.Languages, "rust")); err == nil {
			m[gates.MetricLines] = n
		} else {
			r.logf("recurse source lines for %s unavailable: %v", node.ID, err)
		}
	}
	hasCov := false
	minCov := 0
	for _, g := range own {
		if g.Kind != gates.Test {
			continue
		}
		run := runs[gateKey(g.ID, node.ID)]
		if cov, ok := run.coverage(g); ok {
			m[gates.MetricCoverage+":"+g.ID] = cov
			if !hasCov || cov < minCov {
				minCov = cov
				hasCov = true
			}
		}
	}
	if hasCov {
		m[gates.MetricCoverage] = minCov
	}
	return m
}

// coverage requires a usable report from each invocation of a collapsed node.
func (run gateRun) coverage(g gates.Gate) (int, bool) {
	if run.truncated || run.result.Truncated || !run.result.Passed || run.result.Unverified() {
		return 0, false
	}
	lowest := 10000
	for _, res := range run.testInvocations() {
		if g.NoTests(res.ExitCode) {
			return 0, false
		}
		cov, ok := res.TestCoverage()
		if !ok {
			return 0, false
		}
		lowest = min(lowest, cov)
	}
	return lowest, true
}

// metricsDelta renders before and after for the journal: "tests 10->12".
func metricsDelta(before, after map[string]int) string {
	covCount := 0
	for name := range before {
		if strings.HasPrefix(name, gates.MetricCoverage+":") {
			covCount++
		}
	}
	var parts []string
	for _, name := range sortedMetricNames(before) {
		if strings.HasPrefix(name, gates.MetricCoverage+":") && covCount <= 1 {
			continue
		}
		if a, ok := after[name]; ok {
			parts = append(parts, fmt.Sprintf("%s %d->%d", name, before[name], a))
		} else {
			parts = append(parts, fmt.Sprintf("%s %d->unavailable", name, before[name]))
		}
	}
	return strings.Join(parts, ", ")
}

// northStar is the north star nerd.md declares for node -- a nerd.md in the
// node's own directory first, else the workspace's.
func (r *recurseRun) northStar(node SubsystemNode) string {
	docs, err := projectdoc.LoadAll(r.root)
	if err != nil {
		return ""
	}
	var own, root *projectdoc.Document
	for _, d := range docs {
		dir := filepath.ToSlash(filepath.Dir(d.Path))
		if dir == "." {
			root = d
		} else if slices.Contains(node.Paths, dir) {
			own = d
		}
	}
	for _, d := range []*projectdoc.Document{own, root} {
		if d == nil || d.Spec.Northstar == nil {
			continue
		}
		ns := d.Spec.Northstar
		var b strings.Builder
		b.WriteString(strings.TrimSpace(ns.Purpose))
		for _, req := range ns.Requirements {
			fmt.Fprintf(&b, "\n- %s: %s", req.ID, strings.TrimSpace(req.Statement))
		}
		if text := strings.TrimSpace(b.String()); text != "" {
			return text
		}
	}
	return ""
}

// changedByAttempt is what the attempt changed, less the loop's own ledger
// under .nerd/recurse, which a workspace that does not ignore .nerd would
// otherwise hand to every attempt as a forbidden write.
func (r *recurseRun) changedByAttempt(ctx context.Context, untrackedBefore map[string]bool) ([]string, error) {
	changed, err := r.git.changed(ctx, untrackedBefore)
	if err != nil {
		return nil, err
	}
	out := changed[:0]
	for _, p := range changed {
		if !strings.HasPrefix(p, ".nerd/recurse/") {
			out = append(out, p)
		}
	}
	return out, nil
}

// captureDirtyBefore snapshots the exact file state of any workspace paths
// that were already modified before the attempt started (e.g. concurrent human
// edits or files left in place by undoOwned on an earlier cycle).
func (r *recurseRun) captureDirtyBefore(ctx context.Context, untrackedBefore map[string]bool) map[string]observation.FileState {
	paths, err := r.changedByAttempt(ctx, untrackedBefore)
	if err != nil || len(paths) == 0 {
		return nil
	}
	out := make(map[string]observation.FileState, len(paths))
	for _, p := range paths {
		abs := filepath.Join(r.root, filepath.FromSlash(p))
		data, rerr := os.ReadFile(abs)
		if errors.Is(rerr, os.ErrNotExist) {
			out[p] = observation.FileState{Known: true, Exists: false}
			continue
		}
		if rerr == nil {
			out[p] = observation.FileState{Known: true, Exists: true, Content: string(data)}
		}
	}
	return out
}

// filterAttemptChanges excludes files that were already dirty before the
// attempt started and were not modified during the attempt, and (in non-mission
// runs with recorded attempt writes) files modified by an outside writer that
// this attempt never wrote, unless the file belongs to the currently visited
// node (adoptNodeID) and is not forbidden.
func (r *recurseRun) filterAttemptChanges(changed []string, dirtyBefore map[string]observation.FileState, owned []observation.FileWrite, isMission bool, adoptNodeID string, nodes []SubsystemNode) []string {
	if len(changed) == 0 || (len(dirtyBefore) == 0 && (isMission || len(owned) == 0)) {
		return changed
	}
	ownedPaths := make(map[string]bool, len(owned))
	for _, w := range owned {
		path := w.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(r.root, path)
		}
		// Retain the lexical name of an in-workspace entry, since Git
		// tracks a symlink as an entry independently of its target.
		if rel, err := filepath.Rel(r.root, path); err == nil && filepath.IsLocal(rel) {
			ownedPaths[campaignPathKey(path)] = true
		}
		// The executor's observed absolute path can use an alias in the
		// root or in the file's own name. Git reports the tracked name.
		abs, err := tools.ResolveWorkspacePath(context.Background(), r.root, path)
		if err != nil {
			continue
		}
		ownedPaths[campaignPathKey(abs)] = true
	}
	out := make([]string, 0, len(changed))
	for _, p := range changed {
		if ownedPaths[campaignPathKey(filepath.Join(r.root, filepath.FromSlash(p)))] {
			out = append(out, p)
			continue
		}
		if !isMission && adoptNodeID != "" && attributeNodeInRoot(r.root, p, nodes) == adoptNodeID && len(r.forbidden([]string{p})) == 0 {
			out = append(out, p)
			continue
		}
		if pre, wasDirty := dirtyBefore[p]; wasDirty {
			abs := filepath.Join(r.root, filepath.FromSlash(p))
			if holds(abs, pre) {
				continue
			}
		}
		if !isMission && len(owned) > 0 {
			continue
		}
		out = append(out, p)
	}
	return out
}

// sourceOf is the gate run that reported f, preserving the exact invocation
// result that produced f when a collapsed multi-path node ran the gate once
// per directory.
func (r *recurseRun) sourceOf(f gates.Finding, node SubsystemNode) gateRun {
	if run, ok := r.state[gateKey(f.Gate, node.ID)]; ok && run.hasFinding(f.ID) {
		if inv, hasInv := run.byFinding[f.ID]; hasInv {
			run.result = inv
		}
		return run
	}
	run := r.state[gateKey(f.Gate, "")]
	if inv, hasInv := run.byFinding[f.ID]; hasInv {
		run.result = inv
	}
	return run
}

// sourceNode is the state key's node part for f's gate.
func sourceNode(f gates.Finding, node SubsystemNode, set gates.Set) string {
	for _, g := range set.Gates {
		if g.ID == f.Gate && g.Scope == gates.ScopeNode {
			return node.ID
		}
	}
	return ""
}

func hasFinding(fs []gates.Finding, id string) bool {
	for _, f := range fs {
		if f.ID == id {
			return true
		}
	}
	return false
}

// failureSignature says how an attempt failed, so the kernel can tell a
// repeated failure from a new one: the target's own message if it is still
// open, else the gates that got worse, else that nothing changed.
func (r *recurseRun) failureSignature(cycle int, target gates.Finding, after gateRun, changed bool) string {
	if !changed {
		return "no change: " + target.Signature
	}
	for _, f := range after.findings {
		if f.ID == target.ID {
			return "open: " + f.Signature
		}
	}
	if after.hasFinding(target.ID) {
		return "open: " + target.Signature
	}
	if after.result.Gate.Kind == gates.Test && after.noTests() {
		return "no_tests: " + target.Signature
	}
	worse, err := r.policy.worseGates(cycle)
	if err == nil && len(worse) > 0 {
		return "worse: " + strings.Join(worse, ", ")
	}
	return "unresolved: " + target.Signature
}

// forbidden returns the changed paths nerd.md forbids, plus anything under
// .git or .nerd, which no attempt may write whatever nerd.md says.
func (r *recurseRun) forbidden(changed []string) []string {
	var out []string
	for _, p := range changed {
		if p == ".git" || strings.HasPrefix(p, ".git/") || p == ".nerd" || strings.HasPrefix(p, ".nerd/") {
			out = append(out, p)
			continue
		}
		if r.doc != nil {
			if _, hit := r.doc.ForbidsPath(p); hit {
				out = append(out, p)
			}
		}
	}
	return out
}

// oneLine is the first line of s, for a commit subject or a title.
func oneLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return strings.TrimSpace(s)
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func writeInFlight(root string, f inFlight) error {
	p := inFlightPath(root)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o644)
}

// settleInFlight recovers ordinary recurse attempts using their journal and
// commit trailers. An unsettled mission attempt requires owned-effect
// reconciliation; it must not enter the ordinary difference-from-HEAD recovery.
func (r *recurseRun) settleInFlight(ctx context.Context, history []recurseRecord) error {
	data, err := os.ReadFile(inFlightPath(r.root))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var f inFlight
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("recurse: %s is unreadable; inspect the tree and remove it: %w", inFlightPath(r.root), err)
	}
	for _, h := range history {
		if h.Step == stepRatchet && h.Cycle == f.Cycle {
			// Its verdict was journaled; only the cleanup was lost.
			return os.Remove(inFlightPath(r.root))
		}
	}
	if f.MissionState != "" {
		return fmt.Errorf("recurse: mission cycle %d has no settled verdict; reconcile owned effects using %s before recovery", f.Cycle, f.MissionState)
	}
	journal, err := openRecurseJournal(r.root)
	if err != nil {
		return err
	}
	defer journal.close()
	kept, err := r.git.keptCycles(ctx, 50)
	if err != nil {
		return err
	}
	rec := recurseRecord{Step: stepRatchet, Pass: f.Pass, Cycle: f.Cycle, Node: f.Node, Finding: f.Finding, Angle: f.Angle}
	if hash, ok := kept[f.Cycle]; ok {
		rec.Outcome, rec.Commit, rec.Detail = outcomeKept, hash, "settled on restart: the commit landed"
	} else {
		before := map[string]bool{}
		for _, p := range f.UntrackedBefore {
			before[p] = true
		}
		changed, err := r.changedByAttempt(ctx, before)
		if err != nil {
			return err
		}
		if err := r.git.revert(ctx, changed); err != nil {
			return err
		}
		rec.Outcome, rec.Detail = outcomeReverted, "settled on restart: interrupted before its verdict"
		rec.Signature = "interrupted"
	}
	if err := journal.append(rec); err != nil {
		return err
	}
	return os.Remove(inFlightPath(r.root))
}

// resume reads where the last run stopped: the pass it was in, the nodes that
// pass finished, the cycle count, and every attempt's outcome (the stall rule
// needs them). A run whose last pass ended starts the next one.
func (r *recurseRun) resume(history []recurseRecord) (int, map[string]bool, error) {
	pass, done, ended := 0, map[string]bool{}, false
	for _, h := range history {
		r.cycle = max(r.cycle, h.Cycle)
		switch h.Step {
		case stepPassStart:
			if h.Pass != pass || ended {
				done = map[string]bool{}
			}
			pass, ended = h.Pass, false
		case stepVisitDone:
			if h.Pass == pass {
				done[h.Node] = true
			}
		case stepPassEnd:
			if h.Pass == pass {
				ended = true
			}
		case stepAbsorb:
			// A merge changed these nodes: a change lifts their stalls.
			for _, id := range h.Nodes {
				if err := r.policy.nodeKept(id, h.Cycle); err != nil {
					return 0, nil, err
				}
			}
		case stepRatchet:
			var err error
			switch {
			case h.Finding != "":
				err = r.policy.attempt(h.Finding, h.Node, h.Cycle, h.Outcome, h.Signature)
			case h.Outcome == outcomeKept:
				err = r.policy.nodeKept(h.Node, h.Cycle)
			}
			if err != nil {
				return 0, nil, err
			}
			if h.Outcome != outcomeKept {
				r.rememberRevert(h)
			}
		}
	}
	if len(history) == 0 {
		return 0, nil, nil
	}
	if ended {
		return pass + 1, nil, nil
	}
	return pass, done, nil
}

// undoOwned undoes the attempt's own writes (undoAttemptWrites: each only
// while the file still holds what the attempt left) and names what stays
// changed: a path another writer changed since the attempt wrote it, and any
// difference from HEAD the attempt did not record -- another process's edit,
// which is not the attempt's to put back. It reports "" when nothing is left.
func (r *recurseRun) undoOwned(ctx context.Context, untrackedBefore map[string]bool, owned []observation.FileWrite) (string, error) {
	held, err := undoAttemptWrites(owned)
	if err != nil {
		return "", fmt.Errorf("recurse: undo the attempt's writes: %w", err)
	}
	stillChanged, err := r.changedByAttempt(ctx, untrackedBefore)
	if err != nil {
		return "", err
	}
	if len(held) == 0 && len(stillChanged) == 0 {
		return "", nil
	}
	var parts []string
	seen := map[string]bool{}
	for _, h := range held {
		// Canonicalize the file itself, before adding its diagnostic prose.
		// The write may have used a different spelling of the workspace.
		if path, pathErr := tools.CanonicalWorkspaceRoot(h.path); pathErr == nil {
			if rel, relErr := filepath.Rel(r.root, path); relErr == nil && filepath.IsLocal(rel) {
				h.path = filepath.ToSlash(rel)
			}
		}
		if !seen[h.path] {
			seen[h.path] = true
			parts = append(parts, h.String())
		}
	}
	for _, p := range stillChanged {
		if !seen[p] {
			parts = append(parts, p+" (not this attempt's write)")
		}
	}
	return "left in place: " + strings.Join(parts, ", "), nil
}
