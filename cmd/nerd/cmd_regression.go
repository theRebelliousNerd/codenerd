package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"codenerd/internal/core"
	"codenerd/internal/regression"
	"codenerd/internal/types"

	"github.com/spf13/cobra"
)

var (
	regressionFile     string
	regressionContinue bool
	regressionJSON     bool
	regressionLogin    bool
	regressionNoSave   bool
)

var regressionCmd = &cobra.Command{
	Use:   "regression",
	Short: "Run and inspect regression batteries",
	Long: `Regression batteries are YAML-defined shell suites kept under
.nerd/regression/. They exist to answer one question repeatedly and identically:
does this workspace still behave.

Tasks run in a non-login shell so a battery result never depends on the
operator's dotfiles.`,
}

var regressionRunCmd = &cobra.Command{
	Use:   "run",
	Short: "Execute the workspace regression battery",
	RunE: func(cmd *cobra.Command, args []string) error {
		root := workspaceRootOrCwd()

		path := regressionFile
		if path == "" {
			path = regression.DefaultBatteryPath(root)
		}

		battery, err := regression.LoadBattery(path)
		if err != nil {
			// Point at `init` rather than just failing: a missing battery is
			// the common first-run case, not a broken workspace.
			if os.IsNotExist(err) {
				return fmt.Errorf("no battery at %s — run `nerd regression init` to create one", path)
			}
			return err
		}

		// What the constitution would say to an agent that submitted this
		// battery. Informational: the operator asked for the run, and runs it.
		if reasons, perr := batteryPolicyRefusals(path, battery); perr != nil {
			fmt.Fprintf(os.Stderr, "note: the battery policy could not be evaluated: %v\n", perr)
		} else if len(reasons) > 0 {
			fmt.Fprintf(os.Stderr, "note: the constitution would refuse this battery to an agent (%s); it runs because you asked for it\n",
				strings.Join(reasons, "; "))
		}

		summary, err := regression.RunBatteryWithOptions(context.Background(), battery, regression.RunOptions{
			Workdir:           root,
			ContinueOnFailure: regressionContinue,
			LoginShell:        regressionLogin,
		})
		if err != nil {
			return err
		}

		if !regressionNoSave {
			if runPath, saveErr := regression.SaveRun(root, summary); saveErr != nil {
				// A failure to persist must not change the verdict of the run.
				fmt.Fprintf(os.Stderr, "warning: could not persist run record: %v\n", saveErr)
			} else if !regressionJSON {
				defer fmt.Printf("\nRun record: %s\n", runPath)
			}
		}

		if regressionJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(summary); err != nil {
				return err
			}
		} else {
			fmt.Print(regression.FormatSummary(summary))
		}

		if !summary.OK() {
			// A non-zero exit lets CI gate on this without parsing output.
			return fmt.Errorf("regression battery failed: %d failed, %d skipped",
				summary.Failed, summary.Skipped)
		}
		return nil
	},
}

var regressionInitCmd = &cobra.Command{
	Use:   "init",
	Short: "Write a starter battery to .nerd/regression/battery.yaml",
	RunE: func(cmd *cobra.Command, args []string) error {
		root := workspaceRootOrCwd()

		path, created, err := regression.Seed(root)
		if err != nil {
			return err
		}
		if !created {
			// Explicit command, existing file: refusing is right here even
			// though regression.Seed treats it as a no-op for `nerd init`,
			// which calls it unconditionally.
			return fmt.Errorf("battery already exists at %s (delete it first to regenerate)", path)
		}

		fmt.Printf("Wrote starter battery to %s\n", path)
		fmt.Println("Edit it, then run: nerd regression run")
		return nil
	},
}

var regressionListCmd = &cobra.Command{
	Use:   "list",
	Short: "List persisted regression run records, newest first",
	RunE: func(cmd *cobra.Command, args []string) error {
		root := workspaceRootOrCwd()

		runs, err := regression.ListRuns(root)
		if err != nil {
			return err
		}
		if len(runs) == 0 {
			fmt.Printf("No regression runs recorded under %s\n", regression.RunsDir(root))
			return nil
		}

		for _, path := range runs {
			raw, err := os.ReadFile(path)
			if err != nil {
				fmt.Printf("%s  (unreadable: %v)\n", filepath.Base(path), err)
				continue
			}
			var summary regression.Summary
			if err := json.Unmarshal(raw, &summary); err != nil {
				fmt.Printf("%s  (unparseable: %v)\n", filepath.Base(path), err)
				continue
			}
			if err := summary.ValidateRunRecord(); err != nil {
				fmt.Printf("%s  (invalid record: %v)\n", filepath.Base(path), err)
				continue
			}
			verdict := "PASS"
			if !summary.OK() {
				verdict = "FAIL"
			}
			fmt.Printf("%s  %s  %d passed, %d failed, %d skipped  (%dms)\n",
				filepath.Base(path), verdict, summary.Passed, summary.Failed, summary.Skipped, summary.DurationMs)
		}
		return nil
	},
}

// workspaceRootOrCwd resolves the --workspace flag, falling back to the
// current directory.
func workspaceRootOrCwd() string {
	if workspace != "" {
		return workspace
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

func init() {
	regressionRunCmd.Flags().StringVarP(&regressionFile, "file", "f", "",
		"battery file to run (default .nerd/regression/battery.yaml)")
	regressionRunCmd.Flags().BoolVar(&regressionContinue, "continue", false,
		"run every task even after one fails")
	regressionRunCmd.Flags().BoolVar(&regressionJSON, "json", false,
		"emit the run summary as JSON")
	regressionRunCmd.Flags().BoolVar(&regressionLogin, "login-shell", false,
		"use a profile-loading login shell (non-deterministic; off by default)")
	regressionRunCmd.Flags().BoolVar(&regressionNoSave, "no-save", false,
		"do not persist a run record under .nerd/regression/runs/")

	regressionCmd.AddCommand(regressionRunCmd, regressionInitCmd, regressionListCmd)
}

// batteryPolicyRefusals asks the kernel whether the constitution would let an
// agent run this battery, and returns the reasons it would not.
//
// policy/regression_battery.mg derives regression_battery_refused from a
// battery's projected commands (regression.PolicyFacts), because a battery is a
// file of shell commands the content gate cannot otherwise see. No agent-facing
// host submits batteries -- that was decided against -- so the rules had no
// producer and decided nothing. The operator's own run is where a battery is
// written and edited, so that is where its verdict is shown.
func batteryPolicyRefusals(path string, battery *regression.Battery) ([]string, error) {
	kernel, err := core.NewRealKernel()
	if err != nil {
		return nil, err
	}
	if err := kernel.LoadFacts(regression.PolicyFacts(path, battery)); err != nil {
		return nil, err
	}
	rows, err := kernel.Query(regression.PredBatteryRefused)
	if err != nil {
		return nil, err
	}
	var reasons []string
	for _, row := range rows {
		if types.ArgString(row, 0) == path {
			reasons = append(reasons, types.ArgString(row, 1))
		}
	}
	return reasons, nil
}
