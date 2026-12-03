package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"time"

	"codenerd/internal/build"
	"codenerd/internal/gates"
	"codenerd/internal/ownerstop"
	"codenerd/internal/processutil"
)

// VerifyOutcome is the authoritative verdict of one verification run.
//
// Ran/OK alone cannot tell the stories that matter here: a build that timed
// out after four minutes is not "not run", and it is not "failed" either —
// the compiler never rendered a verdict. Collapsing that case into Ran=false
// once let a timed-out repair recheck overwrite a real compiler failure and
// report success. Every gate branches on this outcome; Ran and OK stay as
// derived compatibility (Ran = the command executed, OK = passed).
type VerifyOutcome string

const (
	// VerifyPassed: the command ran to completion and reported success.
	VerifyPassed VerifyOutcome = "passed"
	// VerifyFailed: the command ran to completion and reported failure.
	VerifyFailed VerifyOutcome = "failed"
	// VerifySkipped: the command never ran because there was nothing to
	// verify (no workspace, no toolchain, no packages, no Go writes).
	VerifySkipped VerifyOutcome = "skipped"
	// VerifyIndeterminate: the command produced no verdict, for example
	// because the subprocess could not start or the budget expired.
	VerifyIndeterminate VerifyOutcome = "indeterminate"
	// VerifyCanceled: explicit operator cancellation aborted the run.
	VerifyCanceled VerifyOutcome = "canceled"
)

// Verification budgets. Zero: the harness puts no wall clock on building or
// testing the workspace. Variables (not constants) so tests can bound them;
// see the seam note below.
//
// They were four minutes each, which is shorter than the suite they gate --
// internal/session's own tests take 259 s, and the test gate runs the packages
// that import what a turn wrote. Ladder run R1-18 (2026-09-19) hit it on six
// importer packages and reported "tests ok" over a check that never finished.
// Steve, on the first of these clocks: "there should not be timeouts like
// that... some agentic runs are like hours long." A run's only wall clock is
// the one the user asks for with --timeout; an operator cancel still kills a
// verification at any point.
var (
	buildVerifyTimeout time.Duration
	testVerifyTimeout  time.Duration
)

// verifyCommandRunner executes one verification subprocess. The ctx carries
// the verification budget and doubles MUST honor it: block on ctx.Done()
// rather than sleeping the budget out, or timeout tests take minutes.
//
// Production runners kill the subprocess when ctx ends (exec.CommandContext
// semantics per platform). Test doubles substitute instant or scripted
// behavior. These are package-level seams rather than Executor fields because
// verifyBuild/verifyTests are free functions with eight production call
// sites; tests that swap them must restore via t.Cleanup and must not run in
// parallel with any other verification test.
type verifyCommandRunner func(ctx context.Context, dir string, env []string, name string, args []string) ([]byte, error)

// runVerificationProcess runs one verification subprocess for real.
// processutil owns the process tree: a cancel kills the go driver and the test
// binary or compiler it started, not the driver alone (audit
// verification-process-cleanup-parity). Tests of the process itself call it
// directly; a parallel test cannot reach the seams below, which other tests
// swap.
func runVerificationProcess(ctx context.Context, dir string, env []string, name string, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := processutil.CombinedOutputContext(ctx, cmd)
	var exitErr *exec.ExitError
	if err == nil {
		return out, nil
	}
	if !errors.As(err, &exitErr) || !exitErr.Exited() {
		return out, &verificationProcessError{err}
	}
	if name == "go" && len(args) != 0 && unexplainedGoVerificationExit(args[0], dir, out) {
		// LookPath can find an executable named go that is not Go. Use the
		// exact path that just ran; an identity probe on this exceptional
		// path leaves normal results and injected runners untouched.
		if probeErr := build.ProbeGoExecutable(ctx, cmd.Path); probeErr != nil {
			return out, &verificationProcessError{fmt.Errorf("selected Go executable is unusable: %w", probeErr)}
		}
	}
	return out, err
}

func unexplainedGoVerificationExit(verb, dir string, out []byte) bool {
	switch verb {
	case "build":
		return len(gates.ParseGoDiagnostics(dir, string(out))) == 0
	case "test":
		// Normal go test -json emits an action-bearing event even for
		// compile or setup failures. Plain startup output warrants a probe.
		return !bytes.Contains(out, []byte(`"Action":`))
	}
	return false
}

type verificationProcessError struct{ error }

func (e *verificationProcessError) Unwrap() error { return e.error }

var verifyBuildRunner verifyCommandRunner = runVerificationProcess

var verifyTestRunner verifyCommandRunner = runVerificationProcess

// hasDefaultVerificationRunners reports whether both verification runners
// still point to runVerificationProcess rather than a test seam.
func hasDefaultVerificationRunners() bool {
	defaultPtr := reflect.ValueOf(runVerificationProcess).Pointer()
	return reflect.ValueOf(verifyBuildRunner).Pointer() == defaultPtr &&
		reflect.ValueOf(verifyTestRunner).Pointer() == defaultPtr
}

// verifyLookPath resolves the Go toolchain. A seam so missing-toolchain
// tests do not depend on PATH surgery.
var verifyLookPath = exec.LookPath

type verifyRunResult struct {
	out []byte
	err error
}

// runVerificationCommand executes one verification subprocess under an
// independent budget while keeping operator cancellation effective.
//
// The budget context is rooted at Background, not at the caller's context: a
// model turn running out of time must not manufacture verification failures.
// Explicit operator cancellation still aborts the run — and kills the
// subprocess — through the supervisor below. A parent soft deadline (parent
// Done with DeadlineExceeded) is ignored: verification keeps its own budget.
// Only Canceled aborts -- the parent's, or, after the parent's deadline has
// fired, the operation owner's (ownerstop.With): a context's first error is
// permanent, so the parent alone can never report a cancel that comes later.
//
// Returns the captured output (partial output survives timeouts and cancels),
// the outcome, and a human reason for non-pass outcomes.
func runVerificationCommand(parent context.Context, dir string, env []string, budget time.Duration, name string, args []string, runner verifyCommandRunner) (out []byte, outcome VerifyOutcome, reason string) {
	defer verificationSpan(parent, name, args)()
	if err := parent.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, VerifyCanceled, "verification canceled before it started"
		}
		// A pre-expired parent deadline does not apply: verification keeps
		// its own budget.
	}
	ownerDone := ownerstop.Done(parent)
	select {
	case <-ownerDone:
		return nil, VerifyCanceled, "operator canceled verification before it started"
	default:
	}
	// A non-positive budget is unbounded, not expired: context.WithTimeout
	// with zero is already done, so "no budget" would otherwise mean "no time
	// at all" and every verification would come back indeterminate before its
	// command started.
	// The command runs in the spelling of the workspace every gate hands it
	// paths in (go_paths.go). On Windows a process keeps the spelling it was
	// started in, 8.3 short names included, so a short-named directory and a
	// long-named overlay key would be two files to go.
	dir = goWorkspace(dir)
	var budgetCtx context.Context
	var cancel context.CancelFunc
	if budget > 0 {
		budgetCtx, cancel = context.WithTimeout(context.Background(), budget)
	} else {
		budgetCtx, cancel = context.WithCancel(context.Background())
	}
	defer cancel()
	done := make(chan verifyRunResult, 1)
	go func() {
		out, err := runner(budgetCtx, dir, env, name, args)
		done <- verifyRunResult{out: out, err: err}
	}()
	parentDone := parent.Done()
	for {
		select {
		case r := <-done:
			if errors.Is(parent.Err(), context.Canceled) {
				return r.out, VerifyCanceled, canceledReason(parent)
			}
			select {
			case <-ownerDone:
				return r.out, VerifyCanceled, "operator canceled verification"
			default:
			}
			if budgetCtx.Err() != nil {
				return r.out, VerifyIndeterminate, "verification exceeded its budget"
			}
			if r.err == nil {
				return r.out, VerifyPassed, ""
			}
			var processErr *verificationProcessError
			if errors.As(r.err, &processErr) {
				return r.out, VerifyIndeterminate, "verification process produced no exit verdict: " + processErr.Error()
			}
			return r.out, VerifyFailed, r.err.Error()
		case <-parentDone:
			if errors.Is(parent.Err(), context.Canceled) {
				cancel() // kills the subprocess via budgetCtx
				r := <-done
				return r.out, VerifyCanceled, canceledReason(parent)
			}
			// Parent soft deadline: keep the independent budget. A cancel
			// landing after it arrives through the owner's stop, below; it
			// used to be polled on the parent, whose error stays
			// DeadlineExceeded, so it was never seen.
			parentDone = nil
		case <-ownerDone:
			cancel() // kills the subprocess via budgetCtx
			r := <-done
			return r.out, VerifyCanceled, "operator canceled verification"
		}
	}
}

// errOwnTestsFailedFirst is the cause the test gate cancels its concurrent
// importer run with when the turn's own tests fail with a new failure: the
// gate stopped it, not the operator.
var errOwnTestsFailedFirst = errors.New("the turn's own tests failed first, so the importer run was stopped")

// canceledReason says who canceled a run whose parent context was canceled.
// A cancel with a cause the harness set names that cause; any other cancel
// (Ctrl+X, a side turn's stop, a closing session) is the operator's. Both
// read "operator canceled verification" before, so a gate's own decision
// looked like a stop nobody made.
func canceledReason(parent context.Context) string {
	if cause := context.Cause(parent); errors.Is(cause, errOwnTestsFailedFirst) {
		return "canceled: " + cause.Error()
	}
	return "operator canceled verification"
}
