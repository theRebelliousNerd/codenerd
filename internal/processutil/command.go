// Package processutil contains shared subprocess safety helpers.
package processutil

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// NonInteractive gives cmd a finite empty stdin unless the caller already
// supplied one. Besides making the subprocess contract explicit, this avoids
// os/exec opening the platform null device for a nil stdin. On Windows that
// open can block in GetConsoleMode under a heavily concurrent Go test run.
func NonInteractive(cmd *exec.Cmd) *exec.Cmd {
	if cmd != nil && cmd.Stdin == nil {
		cmd.Stdin = strings.NewReader("")
	}
	return cmd
}

// PipeWaitDelay bounds how long Run waits for output pipes after the
// process exits or is killed; a grandchild holding a pipe cannot keep a
// cancelled command's Wait blocked past it.
const PipeWaitDelay = 5 * time.Second

// Run runs cmd noninteractively with a bounded wait and whole-tree
// cancellation: when cmd's context ends, every process the command
// spawned is killed, not just the direct child, and Wait returns at most
// WaitDelay after that even if something still holds a pipe. Use it
// instead of cmd.Run for any CommandContext command.
func Run(cmd *exec.Cmd) error {
	release, err := Start(cmd)
	if err != nil {
		return err
	}
	defer release()
	return cmd.Wait()
}

// RunContext runs a command constructed with ctx. Unlike os/exec's
// cancellation watcher, the kill scope stays armed until the output pipes
// are joined, even when the immediate child has already exited.
func RunContext(ctx context.Context, cmd *exec.Cmd) error {
	release, err := StartContext(ctx, cmd)
	if err != nil {
		return err
	}
	defer release()
	err = cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Start starts cmd the way Run does — noninteractive, pipe wait bounded by
// PipeWaitDelay, the child in a kill scope so a cancel kills the whole tree —
// for callers that must act between Start and Wait. The caller must Wait
// and then call release.
func Start(cmd *exec.Cmd) (release func(), err error) {
	NonInteractive(cmd)
	cmd.WaitDelay = PipeWaitDelay
	// os/exec only permits a cancellation hook on a context command. Keep
	// the same noninteractive and pipe bounds for ordinary exec.Command.
	if cmd.Cancel == nil {
		return func() {}, cmd.Start()
	}
	return startKillScope(cmd)
}

// StartContext starts a context command with cancellation armed through the
// caller's Wait. Pass the same context used to construct cmd, then call
// release after Wait so the scope cannot outlive the operation.
func StartContext(ctx context.Context, cmd *exec.Cmd) (func(), error) {
	release, err := Start(cmd)
	if err != nil || cmd.Cancel == nil {
		return release, err
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = cmd.Cancel()
	})
	return func() {
		if !stop() {
			<-done
		}
		release()
	}, nil
}

// CombinedOutput is Run with stdout and stderr captured together, like
// exec.Cmd.CombinedOutput (it returns an error if Stdout or Stderr is already set).
func CombinedOutput(cmd *exec.Cmd) ([]byte, error) {
	return combinedOutput(cmd, Run)
}

// CombinedOutputContext captures both streams and keeps cancellation armed
// until they have been joined, including after the immediate child exits.
func CombinedOutputContext(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	return combinedOutput(cmd, func(cmd *exec.Cmd) error { return RunContext(ctx, cmd) })
}

func combinedOutput(cmd *exec.Cmd, run func(*exec.Cmd) error) ([]byte, error) {
	if cmd.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	if cmd.Stderr != nil {
		return nil, errors.New("exec: Stderr already set")
	}
	var b bytes.Buffer
	cmd.Stdout = &b
	cmd.Stderr = &b
	err := run(cmd)
	return b.Bytes(), err
}
