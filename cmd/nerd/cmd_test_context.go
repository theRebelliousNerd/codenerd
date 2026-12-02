package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	internalcontext "codenerd/internal/context"
	"codenerd/internal/core"
	coresys "codenerd/internal/system"
	"codenerd/internal/testing/context_harness"

	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

var (
	testContextScenario        string
	testContextAll             bool
	testContextFormat          string
	testContextMaxTurns        int
	testContextBudget          int
	testContextWithPaging      bool
	testContextVerbose         bool
	testContextInspectPrompts  bool
	testContextTraceJIT        bool
	testContextTraceActivation bool
	testContextVisCompression  bool
	testContextTracePiggyback  bool
	testContextTraceFeedback   bool
	testContextLogDir          string
	testContextConsoleOutput   bool
	testContextMode            string // "mock" or "real"
	testContextCategory        string // Scenario category filter
	testContextLiveLLM         bool   // Use live LLM for assistant responses
)

// testContextCmd runs context system stress tests
var testContextCmd = &cobra.Command{
	Use:   "test-context",
	Short: "Test the infinite context system with realistic simulations",
	Long:  testContextLongHelp(),
	RunE:  runTestContext,
}

func init() {
	testContextCmd.Flags().StringVar(&testContextScenario, "scenario", "", "Run a specific scenario (use --list to see available)")
	testContextCmd.Flags().BoolVar(&testContextAll, "all", false, "Run all scenarios")
	testContextCmd.Flags().StringVar(&testContextFormat, "format", "console", "Output format (console, json)")
	testContextCmd.Flags().IntVar(&testContextMaxTurns, "max-turns", 0, "Override scenario turn count")
	testContextCmd.Flags().IntVar(&testContextBudget, "token-budget", 8000, "Token budget for context retrieval")
	testContextCmd.Flags().BoolVar(&testContextWithPaging, "paging", true, "Enable context paging")

	// Mode selection
	testContextCmd.Flags().StringVar(&testContextMode, "mode", "mock", "Engine mode: 'mock' (fast, for CI) or 'real' (uses real components)")
	testContextCmd.Flags().StringVar(&testContextCategory, "category", "", "Filter by scenario category: 'mock' or 'integration'")
	testContextCmd.Flags().BoolVar(&testContextLiveLLM, "live", false, "Use live LLM for assistant responses (requires --mode=real, calls real Gemini)")

	// Observability flags
	testContextCmd.Flags().BoolVarP(&testContextVerbose, "verbose", "v", false, "Verbose output (show all details)")
	testContextCmd.Flags().BoolVar(&testContextInspectPrompts, "inspect-prompts", true, "Log full prompts sent to LLM")
	testContextCmd.Flags().BoolVar(&testContextTraceJIT, "trace-jit", true, "Trace JIT prompt compilation")
	testContextCmd.Flags().BoolVar(&testContextTraceActivation, "trace-activation", true, "Trace spreading activation")
	testContextCmd.Flags().BoolVar(&testContextVisCompression, "vis-compression", true, "Visualize compression (before/after)")
	testContextCmd.Flags().BoolVar(&testContextTracePiggyback, "trace-piggyback", true, "Trace Piggyback protocol")
	testContextCmd.Flags().BoolVar(&testContextTraceFeedback, "trace-feedback", true, "Trace context feedback learning")
	testContextCmd.Flags().StringVar(&testContextLogDir, "log-dir", ".nerd/context-tests", "Directory for log files")
	testContextCmd.Flags().BoolVar(&testContextConsoleOutput, "console", true, "Also print to console (in addition to files)")

	// Add to root command
	rootCmd.AddCommand(testContextCmd)
}

// testContextLongHelp is the command's help, with the scenario list drawn
// from the registry. It was a hand-written list that named four of the eight
// mock scenarios and six of the seven integration ones.
func testContextLongHelp() string {
	var sb strings.Builder
	sb.WriteString(`Stress-tests codeNERD's infinite context system (compression, retrieval, paging)
with realistic coding session simulations.

Modes:
  --mode=mock    Fast mock engine on a fresh in-memory kernel; boots no Cortex (default)
  --mode=real    Real ActivationEngine with isolated workspace Cortex facts (slower)

JSON output writes one report to stdout. A suite includes passed, failed, and
skipped counts. Progress and diagnostics go to stderr.
`)
	for _, group := range []struct {
		category context_harness.ScenarioCategory
		title    string
	}{
		{context_harness.CategoryMock, "Mock scenarios (--category=mock)"},
		{context_harness.CategoryIntegration, "Integration scenarios (--category=integration, need --mode=real)"},
	} {
		fmt.Fprintf(&sb, "\n%s:\n", group.title)
		for _, sc := range context_harness.ScenariosByCategory(group.category) {
			fmt.Fprintf(&sb, "  %-26s %s\n", sc.ScenarioID, sc.Description)
		}
	}
	sb.WriteString(`
Examples:
  nerd test-context --scenario debugging-marathon
  nerd test-context --all
  nerd test-context --category=mock
  nerd test-context --category=integration --mode=real
  nerd test-context --scenario debugging-marathon --format json > results.json`)
	return sb.String()
}

// selectTestContextRun applies --category to the harness and says whether the
// invocation runs every selected scenario (--all, or --category without
// --scenario). --category used to be parsed and never read.
func selectTestContextRun(harness *context_harness.Harness, scenario string, all bool, category string) (bool, error) {
	if category != "" {
		if err := harness.SelectCategory(context_harness.ScenarioCategory(category)); err != nil {
			return false, err
		}
	}
	return all || (category != "" && scenario == ""), nil
}

type testContextReport struct {
	*context_harness.TestResult
	*context_harness.SuiteResult
	Scenarios []string `json:"scenarios,omitempty"`
	Error     string   `json:"error,omitempty"`
}

func runTestContext(cmd *cobra.Command, _ []string) error {
	report := &testContextReport{}
	if testContextFormat != "json" {
		return runTestContextReport(cmd, cmd.OutOrStdout(), report)
	}
	if testContextAll || (testContextCategory != "" && testContextScenario == "") {
		report.SuiteResult = &context_harness.SuiteResult{Results: []*context_harness.TestResult{}}
	}
	err := runTestContextReport(cmd, cmd.ErrOrStderr(), report)
	if err != nil {
		report.Error = err.Error()
	}
	encoder := json.NewEncoder(cmd.OutOrStdout())
	encoder.SetIndent("", "  ")
	return errors.Join(err, encoder.Encode(report))
}

func runTestContextReport(cmd *cobra.Command, progress io.Writer, report *testContextReport) error {
	ctx, cancel := commandContext(cmd)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}

	var engineMode context_harness.EngineMode
	switch testContextMode {
	case "mock", "":
		engineMode = context_harness.MockMode
	case "real":
		engineMode = context_harness.RealMode
	default:
		return fmt.Errorf("unknown --mode %q (mock or real)", testContextMode)
	}
	// Live LLM mode requires real mode
	if testContextLiveLLM && engineMode != context_harness.RealMode {
		fmt.Fprintln(progress, "⚠️  --live requires --mode=real, enabling real mode")
		engineMode = context_harness.RealMode
	}

	// Set up file logging
	var consoleWriter io.Writer = progress
	if !testContextConsoleOutput {
		consoleWriter = nil
	}

	fileLogger, err := context_harness.NewFileLogger(testContextLogDir, consoleWriter)
	if err != nil {
		return fmt.Errorf("failed to create file logger: %w", err)
	}
	defer func() {
		if err := fileLogger.Close(); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "Warning: failed to close file logger: %v\n", err)
		} else {
			fmt.Fprintf(progress, "\n📁 Logs saved to: %s\n", fileLogger.GetSessionDir())
		}
	}()

	// Create tracers/visualizers
	var promptInspector *context_harness.PromptInspector
	var jitTracer *context_harness.JITTracer
	var activationTracer *context_harness.ActivationTracer
	var compressionViz *context_harness.CompressionVisualizer
	var piggybackTracer *context_harness.PiggybackTracer
	var feedbackTracer *context_harness.FeedbackTracer

	if testContextInspectPrompts {
		promptInspector = context_harness.NewPromptInspector(
			fileLogger.GetPromptWriter(),
			testContextVerbose,
		)
	}

	if testContextTraceJIT {
		jitTracer = context_harness.NewJITTracer(
			fileLogger.GetJITWriter(),
			testContextVerbose,
		)
	}

	if testContextTraceActivation {
		activationTracer = context_harness.NewActivationTracer(
			fileLogger.GetActivationWriter(),
			testContextVerbose,
		)
	}

	if testContextVisCompression {
		compressionViz = context_harness.NewCompressionVisualizer(
			fileLogger.GetCompressionWriter(),
			testContextVerbose,
		)
	}

	if testContextTracePiggyback {
		piggybackTracer = context_harness.NewPiggybackTracer(
			fileLogger.GetPiggybackWriter(),
			testContextVerbose,
		)
	}

	if testContextTraceFeedback {
		feedbackTracer = context_harness.NewFeedbackTracer(
			fileLogger.GetFeedbackWriter(),
			testContextVerbose,
		)
	}

	fmt.Fprintf(progress, "📊 Observability Enabled:\n")
	if testContextInspectPrompts {
		fmt.Fprintln(progress, "  ✓ Prompt Inspection")
	}
	if testContextTraceJIT {
		fmt.Fprintln(progress, "  ✓ JIT Compilation Tracing")
	}
	if testContextTraceActivation {
		fmt.Fprintln(progress, "  ✓ Spreading Activation Tracing")
	}
	if testContextVisCompression {
		fmt.Fprintln(progress, "  ✓ Compression Visualization")
	}
	if testContextTracePiggyback {
		fmt.Fprintln(progress, "  ✓ Piggyback Protocol Tracing")
	}
	if testContextTraceFeedback {
		fmt.Fprintln(progress, "  ✓ Context Feedback Learning Tracing")
	}
	fmt.Fprintln(progress)

	// Configure simulator
	simConfig := context_harness.SimulatorConfig{
		MaxTurns:           testContextMaxTurns,
		TokenBudget:        testContextBudget,
		CompressionEnabled: true,
		PagingEnabled:      testContextWithPaging,
		VectorStoreEnabled: true,
		Mode:               engineMode,
		UseLiveLLM:         testContextLiveLLM,
	}
	if testContextLiveLLM {
		fmt.Fprintln(progress, "🔴 LIVE LLM MODE: Assistant responses will use the configured model")
	}

	var realKernel *core.RealKernel
	var contextEngine context_harness.ContextEngine
	if engineMode == context_harness.RealMode {
		// Real mode runs the production activation engine and needs the
		// Cortex's store and LLM client.
		fmt.Fprintln(progress, "🚀 Booting codeNERD Cortex...")
		cortex, err := coresys.GetOrBootCortex(ctx, workspace, resolveAPIKey(apiKey, workspace), nil)
		if err != nil {
			return fmt.Errorf("failed to boot cortex: %w", err)
		}
		defer cortex.Close()

		// Resolve the kernel that the harness snapshots as its baseline.
		//
		// Cortex.Kernel is a *core.CortexKernel -- a sharded kernel that routes
		// predicates to per-domain RealKernels -- and GetPrimaryRealKernel
		// exposes the primary one for exactly this case.
		switch k := cortex.Kernel.(type) {
		case *core.RealKernel:
			realKernel = k
		case *core.CortexKernel:
			realKernel = k.GetPrimaryRealKernel()
		}
		if realKernel == nil {
			return fmt.Errorf("test-context: could not resolve a *core.RealKernel from cortex.Kernel (%T)", cortex.Kernel)
		}
		fmt.Fprintln(progress, "🔬 Using RealIntegrationEngine with 9-component activation scoring")
		contextEngine = context_harness.NewRealIntegrationEngine(
			realKernel,
			cortex.LocalDB,
			cortex.LLMClient,
			internalcontext.DefaultConfig(),
		)
	} else {
		// Mock mode needs no Cortex, and must not borrow the workspace's
		// kernel: scenario facts would be asserted into the kernel a chat
		// session on this workspace is using. A fresh kernel isolates it.
		k, err := core.NewRealKernel()
		if err != nil {
			return fmt.Errorf("test-context: fresh kernel: %w", err)
		}
		realKernel = k
		contextEngine = context_harness.NewMockContextEngine(realKernel)
	}

	// Create harness with observability
	// Use file logger's summary writer so reports go to file + console
	harness := context_harness.NewHarnessWithObservability(
		realKernel,
		simConfig,
		fileLogger.GetSummaryWriter(), // Write reports to summary.log (+ console via MultiWriter)
		"console",
		promptInspector,
		jitTracer,
		activationTracer,
		compressionViz,
		piggybackTracer,
		feedbackTracer,
		contextEngine,
	)

	runAll, err := selectTestContextRun(harness, testContextScenario, testContextAll, testContextCategory)
	if err != nil {
		return err
	}

	// List scenarios if requested
	if testContextScenario == "" && !runAll {
		fmt.Fprintln(progress, "📋 Available Test Scenarios:")
		scenarios := harness.ListScenarios()
		report.Scenarios = scenarios
		for i, name := range scenarios {
			fmt.Fprintf(progress, "  %d. %s\n", i+1, name)
		}
		fmt.Fprintln(progress, "\nUsage:")
		fmt.Fprintln(progress, "  nerd test-context --scenario <name>")
		fmt.Fprintln(progress, "  nerd test-context --all")
		fmt.Fprintln(progress, "\nObservability Options:")
		fmt.Fprintln(progress, "  --inspect-prompts      Log full prompts sent to LLM")
		fmt.Fprintln(progress, "  --trace-jit            Trace JIT prompt compilation")
		fmt.Fprintln(progress, "  --trace-activation     Trace spreading activation")
		fmt.Fprintln(progress, "  --vis-compression      Visualize compression (before/after)")
		fmt.Fprintln(progress, "  --trace-piggyback      Trace Piggyback protocol")
		fmt.Fprintln(progress, "  --trace-feedback       Trace context feedback learning")
		fmt.Fprintln(progress, "  --verbose, -v          Show all internal details")
		return nil
	}

	// Run scenarios
	if runAll {
		logger.Info("Running all context test scenarios")
		fmt.Fprintln(progress, "🧪 Running All Context Test Scenarios")
		fmt.Fprintln(progress, "This may take several minutes...")

		suite, err := harness.RunSuite(ctx)
		report.SuiteResult = &suite
		if err != nil {
			return fmt.Errorf("test suite failed: %w", err)
		}

		// Print summary
		if promptInspector != nil {
			promptInspector.Summary()
		}

		if suite.Failed > 0 {
			return fmt.Errorf("%d scenarios failed", suite.Failed)
		}

		fmt.Fprintf(progress, "\n✅ All %d scenarios run passed!\n", suite.Passed)
		return nil

	} else {
		logger.Info("Running context test scenario", zap.String("scenario", testContextScenario))
		fmt.Fprintf(progress, "🧪 Running Scenario: %s\n\n", testContextScenario)

		result, err := harness.RunScenario(ctx, testContextScenario)
		report.TestResult = result
		if err != nil {
			return fmt.Errorf("scenario failed: %w", err)
		}

		// Print summary
		if promptInspector != nil {
			promptInspector.Summary()
		}

		if !result.Passed {
			return fmt.Errorf("scenario failed validation")
		}

		fmt.Fprintln(progress, "\n✅ Scenario passed!")
		return nil
	}
}
