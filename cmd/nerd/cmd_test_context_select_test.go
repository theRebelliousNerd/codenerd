package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"codenerd/internal/testing/context_harness"
)

func TestTestContextJSONActualCommand(t *testing.T) {
	const child = "CODENERD_TEST_CONTEXT_JSON_CHILD"
	if os.Getenv(child) == "1" {
		rootCmd.SetArgs(os.Args[slices.Index(os.Args, "--")+1:])
		if err := rootCmd.Execute(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		args    []string
		wantErr string
		check   func(*testing.T, []byte)
	}{
		{
			name: "listing",
			check: func(t *testing.T, stdout []byte) {
				var report struct{ Scenarios []string }
				if err := json.Unmarshal(stdout, &report); err != nil || len(report.Scenarios) != len(context_harness.AllScenarios()) {
					t.Fatalf("listing = %+v, decode error = %v", report, err)
				}
			},
		},
		{
			name:    "single verdict",
			args:    []string{"--scenario", "debugging-marathon", "--max-turns", "1"},
			wantErr: "failed validation",
			check: func(t *testing.T, stdout []byte) {
				var report context_harness.TestResult
				if err := json.Unmarshal(stdout, &report); err != nil || report.Scenario == nil ||
					report.Scenario.ScenarioID != "debugging-marathon" || report.Passed || len(report.FailureReasons) == 0 {
					t.Fatalf("single scenario = %+v, decode error = %v", report, err)
				}
			},
		},
		{
			name:    "suite",
			args:    []string{"--all", "--max-turns", "1"},
			wantErr: "scenarios failed",
			check: func(t *testing.T, stdout []byte) {
				report := decodeContextSuite(t, stdout)
				mockCount := len(context_harness.ScenariosByCategory(context_harness.CategoryMock))
				realCount := len(context_harness.ScenariosByCategory(context_harness.CategoryIntegration))
				if report.Passed+report.Failed != mockCount || report.Failed == 0 || len(report.Results) != mockCount ||
					report.Skipped != realCount || len(report.SkippedScenarios) != realCount {
					t.Fatalf("suite = %+v", report)
				}
			},
		},
		{
			name:    "all selected scenarios skipped",
			args:    []string{"--category", "integration"},
			wantErr: "requires the real context engine",
			check: func(t *testing.T, stdout []byte) {
				report := decodeContextSuite(t, stdout)
				if report.Passed != 0 || report.Failed != 0 || report.Skipped == 0 || len(report.Results) != 0 {
					t.Fatalf("all-skipped suite = %+v", report)
				}
			},
		},
		{
			name:    "empty selection",
			args:    []string{"--category", "nonexistent"},
			wantErr: "no scenarios in category",
			check: func(t *testing.T, stdout []byte) {
				report := decodeContextSuite(t, stdout)
				if report.Passed != 0 || report.Failed != 0 || report.Skipped != 0 || len(report.Results) != 0 {
					t.Fatalf("unmatched suite = %+v", report)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			args := []string{"-test.run=^TestTestContextJSONActualCommand$", "--", "test-context",
				"--workspace", ws, "--format", "json", "--log-dir", filepath.Join(ws, "logs")}
			cmd := exec.CommandContext(ctx, bin, append(args, tc.args...)...)
			cmd.Dir = ws
			cmd.Env = append(os.Environ(), child+"=1")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr

			stdout, err := cmd.Output()
			var status struct {
				Error string `json:"error"`
			}
			if decodeErr := json.Unmarshal(stdout, &status); decodeErr != nil {
				t.Fatalf("stdout is not one JSON report: %v\n%s\nstderr:\n%s", decodeErr, stdout, &stderr)
			}
			if tc.wantErr == "" {
				if err != nil || status.Error != "" {
					t.Fatalf("unexpected command failure: %v, report error %q\n%s", err, status.Error, &stderr)
				}
			} else if err == nil || !strings.Contains(status.Error, tc.wantErr) {
				t.Fatalf("exit error = %v, report error = %q, want %q\n%s", err, status.Error, tc.wantErr, &stderr)
			}
			if !strings.Contains(stderr.String(), "Observability Enabled") {
				t.Fatalf("missing human progress on stderr: %s", &stderr)
			}
			tc.check(t, stdout)
		})
	}
}

func decodeContextSuite(t *testing.T, stdout []byte) context_harness.SuiteResult {
	t.Helper()
	var report context_harness.SuiteResult
	if err := json.Unmarshal(stdout, &report); err != nil {
		t.Fatal(err)
	}
	if report.Results == nil {
		t.Fatal("suite report is missing results array")
	}
	return report
}

// The help lists every registered scenario. It was hand-written and named
// four of the eight mock scenarios and six of the seven integration ones.
func TestTestContextHelp_ShouldListEveryRegisteredScenario(t *testing.T) {
	for _, sc := range context_harness.AllScenarios() {
		if !strings.Contains(testContextCmd.Long, sc.ScenarioID) {
			t.Errorf("nerd test-context --help does not list %s", sc.ScenarioID)
		}
	}
}

// --category narrows the run and, without --scenario, runs the category. The
// flag was parsed and never read.
func TestSelectTestContextRun_ShouldApplyTheCategory(t *testing.T) {
	h := context_harness.NewHarnessWithObservability(nil, context_harness.SimulatorConfig{}, &bytes.Buffer{}, "json", nil, nil, nil, nil, nil, nil, nil)
	runAll, err := selectTestContextRun(h, "", false, "integration")
	if err != nil || !runAll {
		t.Fatalf("--category=integration: runAll=%v err=%v, want a run of the category", runAll, err)
	}
	for _, id := range h.ListScenarios() {
		if !strings.Contains(strings.Join(scenarioIDs(context_harness.ScenariosByCategory(context_harness.CategoryIntegration)), " "), id) {
			t.Errorf("--category=integration selected %s", id)
		}
	}
	if len(h.ListScenarios()) != 7 {
		t.Errorf("--category=integration selected %d scenarios, want 7", len(h.ListScenarios()))
	}

	h = context_harness.NewHarnessWithObservability(nil, context_harness.SimulatorConfig{}, &bytes.Buffer{}, "json", nil, nil, nil, nil, nil, nil, nil)
	if runAll, err := selectTestContextRun(h, "", false, ""); err != nil || runAll {
		t.Errorf("no flags: runAll=%v err=%v, want the listing", runAll, err)
	}
	if _, err := selectTestContextRun(h, "", false, "nightly"); err == nil {
		t.Error("an unknown category was accepted")
	}
}

func scenarioIDs(scs []*context_harness.Scenario) []string {
	ids := make([]string, len(scs))
	for i, sc := range scs {
		ids[i] = sc.ScenarioID
	}
	return ids
}
