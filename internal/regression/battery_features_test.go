package regression

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell assertions target the bash path")
	}
}

func intPtr(n int) *int { return &n }

// =============================================================================
// Validation / empty-suite policy
// =============================================================================

func TestValidate_ShouldRejectEmptySuite(t *testing.T) {
	err := (&Battery{Version: 1}).Validate()
	if err == nil {
		t.Fatal("an empty battery must be a configuration error, not a vacuous pass")
	}
	if !strings.Contains(err.Error(), "no tasks") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidate_ShouldRejectMalformedTasks(t *testing.T) {
	tests := map[string]Battery{
		"missing id": {Tasks: []Task{{Type: "shell", Command: "echo hi"}}},
		"empty command": {Tasks: []Task{
			{ID: "a", Type: "shell", Command: "   "},
		}},
		"unsupported type": {Tasks: []Task{
			{ID: "a", Type: "python", Command: "print(1)"},
		}},
		"duplicate id": {Tasks: []Task{
			{ID: "a", Type: "shell", Command: "echo 1"},
			{ID: "a", Type: "shell", Command: "echo 2"},
		}},
		"negative timeout": {Tasks: []Task{
			{ID: "a", Type: "shell", Command: "echo 1", TimeoutSec: -5},
		}},
		"bad version": {Version: 99, Tasks: []Task{
			{ID: "a", Type: "shell", Command: "echo 1"},
		}},
	}
	for name, b := range tests {
		t.Run(name, func(t *testing.T) {
			battery := b
			if err := battery.Validate(); err == nil {
				t.Errorf("expected %s to be rejected", name)
			}
		})
	}
}

func TestValidate_ShouldAcceptOmittedTypeAndVersion(t *testing.T) {
	b := &Battery{Tasks: []Task{{ID: "a", Command: "echo hi"}}}
	if err := b.Validate(); err != nil {
		t.Errorf("type and version should default: %v", err)
	}
}

func TestLoadBattery_ShouldRejectMissingFile(t *testing.T) {
	if _, err := LoadBattery(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Fatal("expected an error for a missing battery file")
	}
}

func TestLoadBattery_ShouldRejectBadYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "battery.yaml")
	if err := os.WriteFile(path, []byte("version: 1\ntasks: [oops"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := LoadBattery(path); err == nil {
		t.Fatal("expected a parse error")
	}
}

func TestLoadBattery_ShouldRejectEmptyTaskList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "battery.yaml")
	if err := os.WriteFile(path, []byte("version: 1\ntasks: []\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := LoadBattery(path); err == nil {
		t.Fatal("an empty task list must be rejected at load time")
	}
}

// =============================================================================
// Expectations
// =============================================================================

func TestExpectContains_ShouldFailWhenAbsent(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Tasks: []Task{
		{ID: "t", Command: "echo hello", ExpectContains: []string{"goodbye"}, TimeoutSec: 20},
	}}
	s, err := RunBatteryWithOptions(context.Background(), b, RunOptions{})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if s.Results[0].Success {
		t.Fatal("expected failure when expect_contains is not satisfied")
	}
	if !strings.Contains(s.Results[0].Error, "goodbye") {
		t.Errorf("error should name the missing substring: %s", s.Results[0].Error)
	}
}

func TestExpectContains_ShouldPassWhenAllPresent(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Tasks: []Task{
		{ID: "t", Command: "echo alpha; echo beta", ExpectContains: []string{"alpha", "beta"}, TimeoutSec: 20},
	}}
	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{})
	if !s.Results[0].Success {
		t.Fatalf("expected pass, got %s", s.Results[0].Error)
	}
}

func TestExpectNotContains_ShouldFailWhenPresent(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Tasks: []Task{
		{ID: "t", Command: "echo FAILURE", ExpectNotContains: []string{"FAILURE"}, TimeoutSec: 20},
	}}
	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{})
	if s.Results[0].Success {
		t.Fatal("expected failure when a forbidden substring appears")
	}
}

// TestExpectExit_ShouldAllowIntentionalNonZero is the case an exit-code-only
// harness cannot express: a task that is supposed to fail.
func TestExpectExit_ShouldAllowIntentionalNonZero(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Tasks: []Task{
		{ID: "t", Command: "exit 3", ExpectExit: intPtr(3), TimeoutSec: 20},
	}}
	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{})
	if !s.Results[0].Success {
		t.Fatalf("expected pass for an expected non-zero exit, got %s", s.Results[0].Error)
	}
	if s.Results[0].ExitCode != 3 {
		t.Errorf("ExitCode = %d, want 3", s.Results[0].ExitCode)
	}
}

func TestExpectExit_ShouldFailOnUnexpectedCode(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Tasks: []Task{
		{ID: "t", Command: "exit 1", TimeoutSec: 20},
	}}
	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{})
	if s.Results[0].Success {
		t.Fatal("a non-zero exit with no expect_exit must fail")
	}
	if s.Results[0].ExitCode != 1 {
		t.Errorf("ExitCode = %d, want 1", s.Results[0].ExitCode)
	}
}

// TestExitCodeZero_WithFailingOutput demonstrates why expect_contains exists:
// plenty of tools exit 0 while printing the failure.
func TestExitCodeZero_WithFailingOutput(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Tasks: []Task{
		{ID: "t", Command: "echo 'FAIL: 3 tests failed'; exit 0",
			ExpectNotContains: []string{"FAIL:"}, TimeoutSec: 20},
	}}
	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{})
	if s.Results[0].Success {
		t.Fatal("expected the output assertion to catch a lying exit code")
	}
}

// =============================================================================
// Timeout, workdir, env
// =============================================================================

func TestRunTask_ShouldTimeOut(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Tasks: []Task{{ID: "slow", Command: "sleep 30", TimeoutSec: 1}}}

	start := time.Now()
	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{})
	elapsed := time.Since(start)

	if s.Results[0].Success {
		t.Fatal("expected the task to fail on timeout")
	}
	if !s.Results[0].TimedOut {
		t.Errorf("TimedOut should be set, got %+v", s.Results[0])
	}
	if elapsed > 20*time.Second {
		t.Errorf("timeout was not enforced: took %s", elapsed)
	}
}

func TestRunTask_ShouldHonorWorkdir(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "marker.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	b := &Battery{Tasks: []Task{
		{ID: "ls", Command: "ls", ExpectContains: []string{"marker.txt"}, TimeoutSec: 20},
	}}
	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{Workdir: dir})
	if !s.Results[0].Success {
		t.Fatalf("workdir not applied: %s (output %q)", s.Results[0].Error, s.Results[0].Output)
	}
}

func TestRunTask_ShouldInjectEnv(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Tasks: []Task{
		{ID: "env", Command: "echo $NERD_TEST_VAR", ExpectContains: []string{"sentinel"}, TimeoutSec: 20},
	}}
	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{Env: []string{"NERD_TEST_VAR=sentinel"}})
	if !s.Results[0].Success {
		t.Fatalf("env not injected: %s", s.Results[0].Error)
	}
}

// =============================================================================
// Fail-fast vs continue
// =============================================================================

func TestContinueOnFailure_ShouldRunEveryTask(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Tasks: []Task{
		{ID: "a", Command: "exit 1", TimeoutSec: 20},
		{ID: "b", Command: "echo ok", TimeoutSec: 20},
		{ID: "c", Command: "echo ok", TimeoutSec: 20},
	}}

	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{ContinueOnFailure: true})
	if s.Total != 3 {
		t.Fatalf("Total = %d, want 3", s.Total)
	}
	if s.Failed != 1 || s.Passed != 2 || s.Skipped != 0 {
		t.Errorf("summary = %+v; want 1 failed, 2 passed, 0 skipped", s)
	}
	if s.OK() {
		t.Error("OK() must be false when a task failed")
	}
}

func TestFailFast_ShouldSkipRemainder(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Tasks: []Task{
		{ID: "a", Command: "exit 1", TimeoutSec: 20},
		{ID: "b", Command: "echo ok", TimeoutSec: 20},
	}}
	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{})
	if s.Failed != 1 || s.Skipped != 1 {
		t.Errorf("summary = %+v; want 1 failed, 1 skipped", s)
	}
}

func TestSummary_OK_ShouldRejectSkips(t *testing.T) {
	s := Summary{Total: 2, Passed: 1, Skipped: 1}
	if s.OK() {
		t.Error("a skipped task is an unanswered question, not a pass")
	}
}

// TestRunBattery_ShouldStopOnCancelledContext keeps a cancelled run from
// recording a cascade of spurious failures.
func TestRunBattery_ShouldStopOnCancelledContext(t *testing.T) {
	skipOnWindows(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	b := &Battery{Tasks: []Task{
		{ID: "a", Command: "echo one", TimeoutSec: 20},
		{ID: "b", Command: "echo two", TimeoutSec: 20},
	}}
	s, err := RunBatteryWithOptions(ctx, b, RunOptions{})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if s.Failed != 0 {
		t.Errorf("cancelled run recorded %d failures; want skips only", s.Failed)
	}
	if s.Skipped != 2 {
		t.Errorf("Skipped = %d, want 2", s.Skipped)
	}
}

// =============================================================================
// Persistence and reporting
// =============================================================================

func TestSaveRun_AndListRuns(t *testing.T) {
	ws := t.TempDir()
	summary := Summary{
		StartedAt: time.Date(2026, 8, 15, 10, 30, 0, 0, time.UTC),
		Total:     1, Passed: 1, DurationMs: 42,
		Results: []Result{{TaskID: "smoke", Success: true, DurationMs: 42}},
	}

	path, err := SaveRun(ws, summary)
	if err != nil {
		t.Fatalf("SaveRun: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var restored Summary
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatalf("run record does not round-trip: %v", err)
	}
	if restored.Passed != 1 || restored.Results[0].TaskID != "smoke" {
		t.Errorf("restored = %+v", restored)
	}

	runs, err := ListRuns(ws)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("ListRuns returned %d entries, want 1", len(runs))
	}
}

func TestListRuns_WhenNoDirectory_ShouldReturnEmpty(t *testing.T) {
	runs, err := ListRuns(t.TempDir())
	if err != nil {
		t.Fatalf("ListRuns should tolerate a missing directory: %v", err)
	}
	if len(runs) != 0 {
		t.Errorf("expected no runs, got %d", len(runs))
	}
}

func TestFormatSummary_ShouldReportEveryStatus(t *testing.T) {
	out := FormatSummary(Summary{
		Total: 3, Passed: 1, Failed: 1, Skipped: 1, DurationMs: 100,
		Results: []Result{
			{TaskID: "ok", Success: true, DurationMs: 10},
			{TaskID: "broken", Error: "expected exit code 0, got 1", DurationMs: 20},
			{TaskID: "later", Skipped: true, Error: "skipped after an earlier failure"},
		},
	})

	for _, want := range []string{"PASS", "FAIL", "SKIP", "ok", "broken", "later", "1 passed, 1 failed, 1 skipped"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q:\n%s", want, out)
		}
	}
}

func TestFormatSummary_ShouldCollapseMultilineErrors(t *testing.T) {
	out := FormatSummary(Summary{
		Total: 1, Failed: 1,
		Results: []Result{{TaskID: "t", Error: "line one\nline two\nline three"}},
	})
	if strings.Contains(out, "line two") {
		t.Errorf("multi-line error broke table alignment:\n%s", out)
	}
}

func TestFormatSummary_WhenEmpty(t *testing.T) {
	if out := FormatSummary(Summary{}); !strings.Contains(out, "No tasks ran") {
		t.Errorf("unexpected output: %q", out)
	}
}

// =============================================================================
// Determinism
// =============================================================================

// TestRunShell_ShouldNotLoadProfileByDefault pins the determinism decision: a
// battery result must not depend on the operator's dotfiles.
func TestRunShell_ShouldNotLoadProfileByDefault(t *testing.T) {
	skipOnWindows(t)
	home := t.TempDir()
	// A profile that would corrupt output if it were sourced.
	for _, name := range []string{".bashrc", ".bash_profile", ".profile"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte("echo PROFILE_LEAKED\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	b := &Battery{Tasks: []Task{
		{ID: "t", Command: "echo clean", ExpectNotContains: []string{"PROFILE_LEAKED"}, TimeoutSec: 20},
	}}
	s, _ := RunBatteryWithOptions(context.Background(), b, RunOptions{Env: []string{"HOME=" + home}})
	if !s.Results[0].Success {
		t.Errorf("shell profile leaked into a battery run: %s (output %q)",
			s.Results[0].Error, s.Results[0].Output)
	}
}

// =============================================================================
// Backward compatibility
// =============================================================================

func TestRunBattery_LegacySignature_ShouldStillWork(t *testing.T) {
	skipOnWindows(t)
	b := &Battery{Version: 1, Tasks: []Task{{ID: "smoke", Type: "shell", Command: "echo ok", TimeoutSec: 20}}}

	results, err := RunBattery(context.Background(), b, "")
	if err != nil {
		t.Fatalf("RunBattery: %v", err)
	}
	if len(results) != 1 || !results[0].Success {
		t.Fatalf("unexpected results: %+v", results)
	}
}

func TestValidate_ShouldRejectNilBattery(t *testing.T) {
	var b *Battery
	err := b.Validate()
	if err == nil {
		t.Fatal("a nil battery must be rejected, not treated as valid")
	}
	if !strings.Contains(err.Error(), "nil") {
		t.Errorf("nil battery error should name the cause, got: %v", err)
	}
}

func TestValidate_ShouldNormalizeTypeCaseAndWhitespace(t *testing.T) {
	for _, typ := range []string{"shell", " SHELL ", "Shell", "", "  "} {
		b := &Battery{Tasks: []Task{{ID: "a", Type: typ, Command: "echo hi"}}}
		if err := b.Validate(); err != nil {
			t.Errorf("type %q should normalize to shell, got: %v", typ, err)
		}
	}
	bad := &Battery{Tasks: []Task{{ID: "a", Type: " Python ", Command: "echo hi"}}}
	if err := bad.Validate(); err == nil {
		t.Error("a non-shell type with surrounding spaces must still be rejected")
	}
}

func TestSummary_OK_ShouldPassWhenClean(t *testing.T) {
	if !(Summary{Total: 2, Passed: 2}.OK()) {
		t.Error("a run with only passes should report OK")
	}
	if (Summary{Total: 2, Passed: 1, Failed: 1}.OK()) {
		t.Error("a run with a failure must not report OK")
	}
}

func TestRunBatteryWithOptions_WhenBatteryIsNil_ShouldReturnEmptySummary(t *testing.T) {
	s, err := RunBatteryWithOptions(context.Background(), nil, RunOptions{})
	if err != nil {
		t.Fatalf("nil battery must not be a run-level error: %v", err)
	}
	if s.Total != 0 || len(s.Results) != 0 {
		t.Errorf("nil battery should yield an empty summary, got %+v", s)
	}
	if s.Failed != 0 || s.Skipped != 0 {
		t.Errorf("empty summary must record no failures or skips, got %+v", s)
	}
}

func TestRunTask_ShouldFailOnEmptyCommandWithoutSpawningShell(t *testing.T) {
	if err := CheckShell(); err != nil {
		t.Skipf("shell preflight fails here: %v", err)
	}
	b := &Battery{Tasks: []Task{{ID: "blank", Type: "shell", Command: "   ", TimeoutSec: 20}}}
	s, err := RunBatteryWithOptions(context.Background(), b, RunOptions{})
	if err != nil {
		t.Fatalf("empty command is a task failure, not a run error: %v", err)
	}
	if len(s.Results) != 1 {
		t.Fatalf("expected 1 result, got %+v", s.Results)
	}
	r := s.Results[0]
	if r.Success {
		t.Fatal("a blank command must fail")
	}
	if !strings.Contains(r.Error, "empty command") {
		t.Errorf("error should name the empty command, got %q", r.Error)
	}
	if r.TimedOut {
		t.Errorf("a blank command must not report a timeout: %+v", r)
	}
	if r.ExitCode != -1 {
		t.Errorf("ExitCode = %d, want -1 for a command that never started", r.ExitCode)
	}
}

func TestLoadBattery_ShouldWrapValidationFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "battery.yaml")
	content := "version: 1\ntasks:\n  - id: a\n    type: shell\n    command: echo 1\n  - id: a\n    type: shell\n    command: echo 2\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := LoadBattery(path)
	if err == nil {
		t.Fatal("a battery with duplicate ids must be rejected at load time")
	}
	if !strings.Contains(err.Error(), "invalid battery") {
		t.Errorf("load error should wrap the validation failure, got: %v", err)
	}
	if !strings.Contains(err.Error(), "duplicates") {
		t.Errorf("load error should preserve the duplicate-id cause, got: %v", err)
	}
}

func TestListRuns_ShouldIgnoreNonRunFilesAndOrderNewestFirst(t *testing.T) {
	ws := t.TempDir()
	dir := RunsDir(ws)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for _, name := range []string{"20260101-000000.json", "20260102-000000.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not a run"), 0o644); err != nil {
		t.Fatalf("write notes: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "20260103-000000.json"), 0o755); err != nil {
		t.Fatalf("mkdir dir decoy: %v", err)
	}
	runs, err := ListRuns(ws)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("ListRuns should return only the 2 JSON files, got %v", runs)
	}
	if !strings.HasSuffix(runs[0], "20260102-000000.json") || !strings.HasSuffix(runs[1], "20260101-000000.json") {
		t.Errorf("ListRuns should order newest first, got %v", runs)
	}
	for _, p := range runs {
		if strings.HasSuffix(p, ".txt") {
			t.Errorf("ListRuns leaked a non-JSON file: %v", runs)
		}
	}
}

func TestFormatSummary_ShouldUseDashForPassAndHideNonFailureOutput(t *testing.T) {
	out := FormatSummary(Summary{
		Total: 4, Passed: 1, Failed: 2, Skipped: 1,
		Results: []Result{
			{TaskID: "ok", Success: true, DurationMs: 5},
			{TaskID: "bad", Error: "boom", Output: "some output", DurationMs: 5},
			{TaskID: "quiet-fail", Error: "boom", Output: "   \n", DurationMs: 5},
			{TaskID: "skip", Skipped: true, Error: "skipped", Output: "must stay hidden", DurationMs: 0},
		},
	})
	// The passing row renders an empty detail as "-".
	foundDash := false
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "ok") && strings.Contains(line, "PASS") {
			if strings.Contains(line, "-") {
				foundDash = true
			} else {
				t.Errorf("passing row should render detail as -, got %q", line)
			}
		}
	}
	if !foundDash {
		t.Errorf("no PASS row found in summary:\n%s", out)
	}
	if !strings.Contains(out, "--- bad output ---") {
		t.Errorf("failed task output missing:\n%s", out)
	}
	if strings.Contains(out, "--- ok output ---") {
		t.Errorf("passing task output must not be printed:\n%s", out)
	}
	if strings.Contains(out, "--- skip output ---") || strings.Contains(out, "must stay hidden") {
		t.Errorf("skipped task output must not be printed:\n%s", out)
	}
	if strings.Contains(out, "--- quiet-fail output ---") {
		t.Errorf("failed task with blank output must not emit a block:\n%s", out)
	}
}

func TestFirstLine_ShouldHandleCarriageReturnAndSingleLine(t *testing.T) {
	if got := firstLine("a\rb"); got != "a …" {
		t.Errorf("firstLine(%q) = %q, want %q", "a\rb", got, "a …")
	}
	if got := firstLine("a\r\nb"); got != "a …" {
		t.Errorf("firstLine CRLF = %q, want %q", got, "a …")
	}
	if got := firstLine("single"); got != "single" {
		t.Errorf("single-line input must pass through, got %q", got)
	}
	if got := firstLine(""); got != "" {
		t.Errorf("empty input must stay empty, got %q", got)
	}
}

func TestConcurrentSaveRetainsEachRun(t *testing.T) {
	ws := t.TempDir()
	start := time.Date(2026, 8, 15, 10, 30, 0, 123, time.UTC)
	if err := os.MkdirAll(RunsDir(ws), 0755); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(RunsDir(ws), "20260815-103000.json")
	original := []byte(`{"started_at":"2026-08-15T10:30:00.000000001Z","total":1}`)
	if err := os.WriteFile(legacy, original, 0644); err != nil {
		t.Fatal(err)
	}

	const saves = 16
	var group sync.WaitGroup
	for i := range saves {
		group.Go(func() {
			id := fmt.Sprintf("task-%d", i)
			summ := Summary{StartedAt: start, Total: 1, Results: []Result{{TaskID: id}}}
			path, err := SaveRun(ws, summ)
			if err != nil {
				t.Error(err)
				return
			}
			raw, err := os.ReadFile(path)
			var restored Summary
			if err != nil || json.Unmarshal(raw, &restored) != nil || len(restored.Results) != 1 || restored.Results[0].TaskID != id {
				t.Errorf("save %d returned another or incomplete record: %s", i, raw)
			}
		})
	}
	group.Wait()
	runs, err := ListRuns(ws)
	if err != nil || len(runs) != saves+1 || runs[len(runs)-1] != legacy {
		t.Fatalf("wanted %d distinct saves followed by the older legacy record: %v, %v", saves, runs, err)
	}
	if got, err := os.ReadFile(legacy); err != nil || string(got) != string(original) {
		t.Errorf("old record changed: %s, %v", got, err)
	}
}

func TestRunBattery_CancelledRunningTaskIsSkipped(t *testing.T) {
	ws := t.TempDir()
	marker := filepath.Join(ws, "marker")
	opts := RunOptions{Workdir: ws}
	command := "printf started > marker; exec sleep 10"
	timeoutSeconds, expectedExit := 15, -1
	startupWait, canceledWait := 5*time.Second, 5*time.Second
	if runtime.GOOS == "windows" {
		// PowerShell's .NET APIs receive the absolute marker path directly.
		opts.Env = []string{"CODENERD_REGRESSION_TEST_MARKER=" + marker}
		command = "[IO.File]::WriteAllText($env:CODENERD_REGRESSION_TEST_MARKER, 'started'); Start-Sleep -Seconds 15"
		// A Windows Process.Kill exits with code 1. If the runner treats
		// this as an ordinary exit, the canceled task appears to pass.
		timeoutSeconds, expectedExit = 20, 1
		startupWait, canceledWait = 10*time.Second, 7*time.Second
	}
	ctx, cancel := context.WithCancel(t.Context())
	battery := &Battery{Tasks: []Task{
		{ID: "running", Command: command, TimeoutSec: timeoutSeconds, ExpectExit: intPtr(expectedExit)},
		{ID: "after", Command: "echo must not run", TimeoutSec: timeoutSeconds},
	}}
	type outcome struct {
		summary Summary
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		defer close(done)
		summary, err := RunBatteryWithOptions(ctx, battery, opts)
		done <- outcome{summary, err}
	}()
	t.Cleanup(func() {
		cancel()
		<-done // Join the runner before the temp directory cleanup.
	})

	deadline := time.NewTimer(startupWait)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
watch:
	for {
		select {
		case result := <-done:
			t.Fatalf("fixture exited before cancellation: %+v", result)
		case <-deadline.C:
			t.Fatal("fixture did not start")
		case <-ticker.C:
			if raw, err := os.ReadFile(marker); err == nil && string(raw) == "started" {
				cancel()
				break watch
			}
		}
	}
	select {
	case result := <-done:
		s := result.summary
		if result.err != nil || s.Passed != 0 || s.Failed != 0 || s.Skipped != 2 ||
			len(s.Results) != 2 || !s.Results[0].Skipped || !s.Results[1].Skipped ||
			s.Results[0].TimedOut || s.Results[0].ExitCode != -1 || !strings.Contains(s.Results[0].Error, "context canceled") {
			t.Fatalf("canceled running battery = %+v, err = %v", s, result.err)
		}
	case <-time.After(canceledWait):
		t.Fatal("canceled fixture did not finish")
	}

	if runtime.GOOS == "windows" {
		ordinary := &Battery{Tasks: []Task{
			{ID: "ordinary", Command: "exit 1", TimeoutSec: timeoutSeconds, ExpectExit: intPtr(expectedExit)},
		}}
		s, err := RunBatteryWithOptions(t.Context(), ordinary, opts)
		if err != nil || s.Passed != 1 || len(s.Results) != 1 || s.Results[0].ExitCode != 1 {
			t.Fatalf("ordinary PowerShell exit 1 = %+v, err = %v", s, err)
		}
	}
}

func TestRunBattery_RejectsUnrepresentableTimeout(t *testing.T) {
	seconds := int64(math.MaxInt64)/int64(time.Second) + 1
	if int64(int(seconds)) != seconds {
		t.Skip("the native int cannot represent an overflowing seconds value")
	}
	battery := &Battery{Tasks: []Task{{ID: "overflow", Command: "echo should not run", TimeoutSec: int(seconds)}}}
	if err := battery.Validate(); err == nil || !strings.Contains(err.Error(), "timeout_sec") {
		t.Errorf("battery validation = %v, want timeout_sec diagnostic", err)
	}
	summary, err := RunBatteryWithOptions(t.Context(), battery, RunOptions{})
	if err != nil || summary.Failed != 1 || len(summary.Results) != 1 ||
		summary.Results[0].Output != "" || !strings.Contains(summary.Results[0].Error, "timeout_sec") {
		t.Fatalf("battery with invalid timeout = %+v, %v", summary, err)
	}
}
