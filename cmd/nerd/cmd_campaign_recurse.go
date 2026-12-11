package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"codenerd/internal/campaign"
	"codenerd/internal/config"
	"codenerd/internal/core"
	"codenerd/internal/gates"
	"codenerd/internal/northstar"
	"codenerd/internal/observation"
	"codenerd/internal/selfrestart"
	coresys "codenerd/internal/system"

	"github.com/spf13/cobra"
)

// `nerd campaign recurse` -- the improve-everything loop over the workspace it
// runs in (Docs/journeys/10-forever-loop.md). One node at a time, leaves
// first: run the node's own gates, let the kernel pick a finding, hand it to
// the model as a one-task campaign, re-run the gates, and keep the change only
// if the finding is gone and no gate is worse -- otherwise revert every write.
// Then the next node, and after the top of the graph, the next pass.
//
// It runs until stopped: Ctrl+C, or `nerd campaign recurse stop` from another
// shell. --waves N bounds a run to N passes. Kept changes are commits on
// nerd/recurse; the ledger is .nerd/recurse/journal.jsonl, and a killed run
// resumes from it. `nerd campaign recurse status` reads the ledger.

var (
	recurseWaves         int
	recurseSubsystems    []string
	recurseContextSize   int
	recurseDryRun        bool
	recursePlan          bool
	recurseMission       string
	recurseCurrentBranch bool
	// recurseGates and recurseGateTests turn on rung R7's measurement: the
	// error-free gates measured around every cycle, and a cycle that leaves
	// any of them worse is not kept (internal/gates, policy/gates.mg).
	recurseGates     []string
	recurseGateTests []string
	recurseGateFull  int
	// recurseBaseBranch overrides the branch the loop merges in between
	// attempts (campaign.RecurseConfig.BaseBranch).
	recurseBaseBranch string
	// recurseHandover replaces this process with a rebuilt binary of itself;
	// tests inject it. See restartRecurse.
	recurseHandover = selfrestart.Handover
)

var campaignRecurseCmd = &cobra.Command{
	Use:   "recurse",
	Short: "Improve the workspace node by node, bottom to top, pass after pass",
	Long: `Improve the workspace node by node, bottom to top, pass after pass.

The sweep order is derived from the workspace's own imports (Go, Python,
JS/TS, Rust), and the gates are the workspace's own: nerd.md commands and
gates, else what go.mod, pyproject.toml, package.json or Cargo.toml offer.

For each node, leaves first: run its gates; the kernel picks the finding to
attempt; the model gets one campaign to fix it; the gates run again. A fix is
kept (committed on nerd/recurse) only if its finding is gone and no gate got
worse. Anything else is reverted. A finding that fails the same way twice is
left until something in its node changes.

It runs until stopped. 'nerd campaign recurse stop' ends it after the attempt
in flight is judged; Ctrl+C ends it at once, reverting that attempt. Run it
again to resume where it stopped. 'nerd campaign recurse status' shows the
ledger.

Examples:
  nerd campaign recurse --plan
  nerd campaign recurse
  nerd campaign recurse --waves 1
  nerd campaign recurse --subsystem internal/store
  nerd campaign recurse status
  nerd campaign recurse stop`,
	RunE: runCampaignRecurse,
}

func init() {
	f := campaignRecurseCmd.Flags()
	f.StringVar(&recurseMission, "mission", "", "Bounded mission, shaped by proposer/challenger deliberation; limits from config.mission")
	f.BoolVar(&recurseCurrentBranch, "current-branch", false, "Keep verified commits on the currently checked-out local branch")
	f.IntVar(&recurseWaves, "waves", 0, "Passes over the graph (0 = until stopped)")
	f.StringSliceVar(&recurseSubsystems, "subsystem", nil, "Focus nodes (dependencies pulled in); repeatable")
	f.IntVar(&recurseContextSize, "context-budget", 0, "Token budget for each attempt's campaign context (default 200000)")
	f.StringVar(&recurseBaseBranch, "base-branch", "", "Branch merged into nerd/recurse between attempts (default: the branch the run started from, recorded in the ledger)")
	f.BoolVar(&recursePlan, "plan", false, "Print the derived sweep order and the workspace's gates; runs nothing")
	f.BoolVar(&recurseDryRun, "dry-run", false, "Same as --plan")
	f.StringSliceVar(&recurseGates, "gates", nil, "Measure the error-free gates around every cycle and keep none that leaves one worse: all, or names/labels (vet,G4,gofmt,...)")
	f.StringSliceVar(&recurseGateTests, "gate-tests", nil, "Package patterns the measured G3 (go test) runs (default ./...)")
	f.IntVar(&recurseGateFull, "gate-full-every", 10, "With --gates: measure every gate in full again after this many cycles judged on scoped measurements (0 = only at the start)")
	campaignRecurseCmd.AddCommand(campaignRecurseStatusCmd, campaignRecurseStopCmd)
}

var campaignRecurseStatusCmd = newRecurseStatusCmd("")

// runRecurseStatus reads the workspace ledger and writes the report to
// cmd.OutOrStdout(): human text by default, one JSON object with --json.
// --json is output control local to status; it stays out of RecurseConfig.
// asJSON comes from the command's own flag so parallel runs with separate
// commands do not share package state.
func runRecurseStatus(cmd *cobra.Command, workspace string) error {
	if workspace == "" {
		workspace = recurseWorkspace()
	}
	asJSON, _ := cmd.Flags().GetBool("json")
	st, err := campaign.ReadRecurseStatus(workspace)
	if err != nil {
		return err
	}
	if asJSON {
		raw, merr := st.MarshalRecurseStatusJSON()
		if merr != nil {
			return merr
		}
		fmt.Fprintln(cmd.OutOrStdout(), string(raw))
		return nil
	}
	fmt.Fprintln(cmd.OutOrStdout(), st)
	return nil
}

// newRecurseStatusCmd builds a status command bound to workspace (or the
// command's resolved workspace when workspace is empty) so both the root
// subcommand and parallel hermetic tests share one constructor.
func newRecurseStatusCmd(workspace string) *cobra.Command {
	c := &cobra.Command{
		Use:          "status",
		Short:        "Show what the recurse loop has done in this workspace",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRecurseStatus(cmd, workspace)
		},
	}
	c.Flags().Bool("json", false, "output recurse status as JSON")
	return c
}

var campaignRecurseStopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop the recurse loop after the attempt in flight is judged",
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := campaign.RequestRecurseStop(recurseWorkspace()); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Stop requested: the loop ends once the attempt in flight is judged.")
		return nil
	},
}

func recurseWorkspace() string {
	if workspace != "" {
		return workspace
	}
	cwd, _ := os.Getwd()
	return cwd
}

// resolveRecurseConfig validates flags into a campaign.RecurseConfig. Pure
// (no I/O) so tests pin every flag-to-field mapping.
func resolveRecurseConfig(waves int, subsystems []string, contextSize int, baseBranch string) (campaign.RecurseConfig, error) {
	return campaign.RecurseConfig{
		MaxWaves:      waves,
		Subsystems:    subsystems,
		ContextBudget: contextSize,
		BaseBranch:    baseBranch,
	}.Normalize()
}

// recurseAttemptConfig returns the orchestrator config for the n-th attempt
// (zero-based). The first uses base as built; every later one gets a fresh
// Northstar observer, because the previous attempt's orchestrator closed its
// own.
func recurseAttemptConfig(base campaign.OrchestratorConfig, n int, newObserver func() *northstar.CampaignObserver) campaign.OrchestratorConfig {
	if n == 0 {
		return base
	}
	attemptCfg := base
	attemptCfg.NorthstarObserver = newObserver()
	return attemptCfg
}

// runCampaignRecurse runs the loop, and when the loop ended to continue on its
// own rebuilt binary, replaces this process with it once everything the run
// held (cortex, lock, journal) is closed: runRecurse has returned by then.
func runCampaignRecurse(cmd *cobra.Command, args []string) error {
	restart, err := runRecurse(cmd, args)
	if err != nil || restart == nil {
		return err
	}
	return restartRecurse(cmd.ErrOrStderr(), restart, os.Args[1:], recurseHandover)
}

// restartRecurse hands over to the rebuilt binary with the arguments this run
// was started with. The new process resumes from the ledger. It returns only
// when the hand-over failed; the run has already ended, so the error says how
// to resume by hand.
func restartRecurse(w io.Writer, restart *campaign.RecurseRestart, args []string, handover func(argv0 string, argv, envv []string) error) error {
	fmt.Fprintf(w, "recurse: continuing on %s (built from %.9s), resuming from the ledger\n", restart.Binary, restart.Commit)
	if err := handover(restart.Binary, append([]string{restart.Binary}, args...), os.Environ()); err != nil {
		return fmt.Errorf("recurse: could not start the rebuilt binary %s: %w; run `%s %s` to resume where the ledger stopped",
			restart.Binary, err, restart.Binary, strings.Join(args, " "))
	}
	return nil
}

// runRecurse is one process's run of the loop. It returns the restart the
// loop asked for, if any.
func runRecurse(cmd *cobra.Command, args []string) (*campaign.RecurseRestart, error) {
	cfg, err := resolveRecurseConfig(recurseWaves, recurseSubsystems, recurseContextSize, recurseBaseBranch)
	if err != nil {
		return nil, err
	}
	if cmd.Flags().Changed("mission") && strings.TrimSpace(recurseMission) == "" {
		return nil, fmt.Errorf("--mission needs an explicit purpose")
	}
	cfg.Mission = recurseMission
	cfg.CurrentBranch = recurseCurrentBranch

	cwd := recurseWorkspace()
	if recursePlan || recurseDryRun {
		return nil, writeRecursePlan(cmd.OutOrStdout(), cwd, cfg)
	}

	// The run honors --timeout like any other command. The signal owner is
	// separate from that child deadline: a later stop must still reach the
	// verification/diagnostic completion windows through ownerstop.With.
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	owner, stopSignals := signal.NotifyContext(parent, syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := operationContext(owner)
	defer cancel()

	key := resolveAPIKey(apiKey, workspace)
	if strings.TrimSpace(recurseMission) != "" {
		ctx = coresys.WithoutKnowledgeRefresh(ctx)
	}
	cortex, err := coresys.GetOrBootCortex(ctx, cwd, key, disableSystemShards)
	if err != nil {
		return nil, fmt.Errorf("failed to boot cortex: %w", err)
	}
	defer cortex.Close()
	if cortex.VirtualStore != nil {
		cortex.VirtualStore.DisableBootGuard()
	}
	if cortex.LLMClient == nil {
		return nil, fmt.Errorf("campaign recurse: cortex boot did not provide an LLM client")
	}
	kernel := cortex.Kernel
	if kernel == nil && cortex.RealKernel != nil {
		kernel = cortex.RealKernel
	}
	if kernel == nil {
		return nil, fmt.Errorf("campaign recurse: cortex boot did not provide a kernel")
	}

	progressChan := make(chan campaign.Progress, 10)
	eventChan := make(chan campaign.OrchestratorEvent, 100)
	orchCfg, promptProvider, err := buildCampaignOrchestratorConfig(cortex, cwd, progressChan, eventChan)
	if err != nil {
		return nil, err
	}
	// The base config acquires its observer before the first attempt. Close
	// it even if no attempt can start. Close is idempotent after an
	// orchestrator takes and releases the same observer.
	defer func() { _ = orchCfg.NorthstarObserver.Close() }()
	startCampaignEventPrinter(eventChan)

	attempts := 0
	progressOut := cmd.OutOrStdout()
	var mission *campaign.RecurseMission
	if strings.TrimSpace(recurseMission) != "" {
		appCfg, err := config.LoadUserConfig(filepath.Join(cwd, ".nerd", "config.json"))
		if err != nil {
			return nil, err
		}
		mission, err = newRecurseMission(cortex, cwd, recurseMission, appCfg)
		if err != nil {
			return nil, err
		}
		orchCfg.Campaign.MaxParallelTasks = mission.Limits.WithDefaults().Concurrency
		progressOut = &missionProgressOutput{writer: progressOut}
		ctx = missionProgressContext(ctx, progressOut)
	}
	// The attempt's own writes are the orchestrator's kept writes: the loop
	// undoes exactly those when it stops or reverts the attempt.
	execute := func(ctx context.Context, a campaign.RecurseAttempt) ([]observation.FileWrite, error) {
		camp := campaign.RecurseAttemptCampaign(cwd, a)
		camp.ContextBudget = cfg.ContextBudget
		defer func() {
			if err := campaign.ReleaseRecurseAttempt(cwd, kernel, camp); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "recurse: %v\n", err)
			}
		}()
		attemptCfg := recurseAttemptConfig(orchCfg, attempts, func() *northstar.CampaignObserver { return campaignNorthstarObserver(cortex, cwd) })
		attempts++
		// Each attempt's orchestrator replans on orchCfg.PlanningLLMClient,
		// like a started campaign.
		orchestrator, err := newCampaignOrchestrator(attemptCfg, promptProvider)
		if err != nil {
			return nil, errors.Join(err, attemptCfg.NorthstarObserver.Close())
		}
		defer func() { _ = orchestrator.Close() }()
		err = executeCampaignPlan(ctx, cmd, orchestrator, camp)
		return orchestrator.KeptWrites(), err
	}

	measureGates, err := recurseGateMeasure(cwd, recurseGates, recurseGateTests)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(progressOut, "\nRecurse: improving %s node by node (%s).\n", cwd, recurseBoundText(cfg))
	result, err := campaign.RunRecurseCycles(ctx, recurseCycleConfig(cfg, mission, cwd, kernel, execute, progressOut, measureGates))
	printRecurseResult(cmd.OutOrStdout(), result)
	switch {
	case errors.Is(err, campaign.ErrRecurseStopped):
		return nil, nil
	case errors.Is(err, campaign.ErrRecurseRestart):
		return result.Restart, nil
	case err != nil:
		cmd.SilenceUsage = true
		return nil, err
	}
	return nil, nil
}

// recurseCycleConfig is the loop's configuration for this command. Besides the
// flags it switches on what keeps a long run current: absorbing the base
// branch (BaseBranch; empty keeps the ledger's or the start branch) and, in
// the codeNERD module itself, rebuilding and continuing on its own binary
// (SelfUpdate). A bounded mission does neither (campaign.RunRecurseCycles).
func recurseCycleConfig(cfg campaign.RecurseConfig, mission *campaign.RecurseMission, cwd string, kernel core.Kernel,
	execute campaign.RecurseExecutor, progress io.Writer, measureGates func(context.Context, []string) gates.Snapshot) campaign.RecurseCycleConfig {
	out := campaign.RecurseCycleConfig{
		Mission:              mission,
		CurrentBranch:        cfg.CurrentBranch,
		Workspace:            cwd,
		Kernel:               kernel,
		Execute:              execute,
		Passes:               cfg.MaxWaves,
		Subsystems:           cfg.Subsystems,
		Progress:             progress,
		MeasureGates:         measureGates,
		FullGateMeasureEvery: recurseGateFull,
		BaseBranch:           cfg.BaseBranch,
	}
	if mission == nil {
		out.SelfUpdate = &campaign.RecurseSelfUpdate{}
	}
	return out
}

func recurseBoundText(cfg campaign.RecurseConfig) string {
	if cfg.Mission != "" {
		return "bounded mission: limits from config.mission"
	}
	if cfg.MaxWaves == 0 {
		return "until stopped: `nerd campaign recurse stop`, or Ctrl+C"
	}
	if cfg.MaxWaves == 1 {
		return "1 pass"
	}
	return fmt.Sprintf("%d passes", cfg.MaxWaves)
}

func printRecurseResult(w io.Writer, r *campaign.RecurseCycleResult) {
	if r != nil {
		fmt.Fprintf(w, "\n%s\n", r.Summary())
	}
}

// writeRecursePlan prints what recurse would do in this workspace without a
// model: the sweep order derived from the workspace's own imports (bottom to
// top), the gates that will judge every change, and the gates that cannot run
// here. It is the owner's look before a real run.
func writeRecursePlan(w io.Writer, cwd string, cfg campaign.RecurseConfig) error {
	root, err := filepath.Abs(cwd)
	if err != nil {
		return err
	}
	nodes, err := campaign.RecurseSweepOrder(context.Background(), root, cfg.Subsystems)
	if err != nil {
		return err
	}
	set, err := gates.Detect(root)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "Recurse plan for %s (no model; nothing runs)\n", root)
	if cfg.CurrentBranch {
		fmt.Fprintln(w, "Verified commits will stay on the current local branch.")
	}
	if cfg.Mission != "" {
		fmt.Fprintf(w, "Mission: %s\nEach selected attempt is deliberated within config.mission limits.\n", cfg.Mission)
	}
	fmt.Fprintf(w, "\nSweep order, bottom to top (%d nodes):\n", len(nodes))
	for i, n := range nodes {
		deps := "-"
		if len(n.DependsOn) > 0 {
			deps = strings.Join(n.DependsOn, ", ")
		}
		fmt.Fprintf(w, "  %3d  %-40s after: %s\n", i+1, n.Title, deps)
	}

	fmt.Fprintf(w, "\nGates (%d runnable):\n", len(set.Gates))
	if len(set.Gates) == 0 {
		fmt.Fprintln(w, "  none: every node is /unverified until nerd.md declares commands or gates")
	}
	for _, g := range set.Gates {
		fmt.Fprintf(w, "  %s   [%s]\n", g, g.Source)
	}
	if len(set.Unavailable) > 0 {
		fmt.Fprintf(w, "\nGates that cannot run here (%d; what they cover is /unverified, never a pass):\n", len(set.Unavailable))
		for _, u := range set.Unavailable {
			fmt.Fprintf(w, "  %s   (%s)\n", u.Gate, u.Reason)
		}
	}

	passes := "until stopped"
	if cfg.MaxWaves > 0 {
		passes = fmt.Sprintf("%d", cfg.MaxWaves)
	}
	fmt.Fprintf(w, "\nEach pass visits these nodes in order (passes: %s). A visit runs the node's gates,\n", passes)
	fmt.Fprintln(w, "the kernel picks a finding (policy/recurse.mg), the model gets one campaign to fix it,")
	fmt.Fprintln(w, "and the fix is kept only if its finding is gone and no gate got worse.")
	return nil
}

// recurseGateMeasure is the error-free gate measurement --gates asks for, or
// nil when it was not asked for. "all" measures every gate.
func recurseGateMeasure(root string, only, tests []string) (func(context.Context, []string) gates.Snapshot, error) {
	if len(only) == 0 {
		return nil, nil
	}
	if len(only) == 1 && strings.EqualFold(strings.TrimSpace(only[0]), "all") {
		only = nil
	}
	opts := codeNERDGateOptions(only, tests)
	if unknown := gates.UnknownGates(opts); len(unknown) > 0 {
		return nil, fmt.Errorf("--gates names no gate: %s", strings.Join(unknown, ", "))
	}
	return func(ctx context.Context, packages []string) gates.Snapshot {
		scoped := opts
		scoped.ScopedPackages = packages
		snap := gates.MeasureErrorFree(ctx, root, scoped)
		if _, err := snap.Save(root); err != nil {
			fmt.Fprintf(os.Stderr, "recurse: the gate snapshot %s was measured but not saved: %v\n", snap.ID, err)
		}
		return snap
	}, nil
}
