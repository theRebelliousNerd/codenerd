//go:build windows

package browser

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codenerd/internal/config"
	"golang.org/x/sys/windows"
)

var _ ProcessQuerier = (*windowsProcessQuerier)(nil)

func TestDecodeChromeProcesses(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		count       int
		bad         bool
	}{
		{"missing output", "", 0, true}, {"null", "null", 0, true}, {"empty snapshot", "[]", 0, false},
		{"single", `{"ProcessId":10,"ParentProcessId":9,"CommandLine":"chrome"}`, 1, false},
		{"array", `[{"ProcessId":10,"ParentProcessId":9,"CommandLine":"chrome"}]`, 1, false},
		{"malformed", `{`, 0, true}, {"missing PID", `{}`, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeChromeProcesses([]byte(tc.input))
			if (err != nil) != tc.bad || len(got) != tc.count {
				t.Fatalf("decode = %v, %v", got, err)
			}
		})
	}
}

func TestChromeProcessQueryErrorDetailBoundsDiagnostic(t *testing.T) {
	detail := chromeProcessQueryErrorDetail([]byte("\x1b\r\nCimJob_Broken\r\n" + strings.Repeat("x", 2048)))
	if !strings.HasPrefix(detail, "CimJob_Broken ") || strings.ContainsAny(detail, "\x1b\r\n") || len(detail) > 1024 {
		t.Fatalf("unexpected helper diagnostic %q (%d bytes)", detail, len(detail))
	}
}

func TestWindowsChromeProcessQueryUsesNativeHelper(t *testing.T) {
	policy := config.DefaultBrowserReaperConfig()
	q := newProcessQuerier(policy)
	started := time.Now()
	if _, err := q.QueryChromeProcesses(t.Context()); err != nil {
		t.Fatalf("Windows PowerShell failed to report the Chrome process snapshot after %s (budget %s): %v", time.Since(started), policy.Timeout(), err)
	}
	t.Logf("Windows Chrome process snapshot after %s (budget %s)", time.Since(started), policy.Timeout())
}

func TestWindowsChromeTreeOpenDenialRequiresFreshAbsence(t *testing.T) {
	// Use an owned copy of the Go helper with the executable basename
	// expected by tree verification. It waits on stdin and never runs Chrome.
	chrome := filepath.Join(t.TempDir(), "chrome.exe")
	binary, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chrome, binary, 0o700); err != nil {
		t.Fatal(err)
	}
	const deniedPID = 1 << 30 // Synthetic, intercepted before any Windows open.
	snapshotErr := errors.New("injected incomplete process snapshot")
	self := ProcessInfo{PID: os.Getpid()}
	for _, tc := range []struct {
		name           string
		after          []ProcessInfo
		snapshotErr    error
		openErr        error
		wantErr        error
		wantIncomplete bool
		wantSnapshot   bool
	}{
		{name: "absent", after: []ProcessInfo{self}, openErr: windows.ERROR_ACCESS_DENIED, wantSnapshot: true},
		{name: "present", after: []ProcessInfo{self, {PID: deniedPID}}, openErr: windows.ERROR_ACCESS_DENIED, wantErr: windows.ERROR_ACCESS_DENIED, wantSnapshot: true},
		{name: "reused under other parent", after: []ProcessInfo{self, {PID: deniedPID, PPID: 31337}}, openErr: windows.ERROR_ACCESS_DENIED, wantErr: windows.ERROR_ACCESS_DENIED, wantSnapshot: true},
		{name: "empty snapshot", openErr: windows.ERROR_ACCESS_DENIED, wantErr: windows.ERROR_ACCESS_DENIED, wantIncomplete: true, wantSnapshot: true},
		{name: "snapshot without current PID", after: []ProcessInfo{{PID: 1}}, openErr: windows.ERROR_ACCESS_DENIED, wantErr: windows.ERROR_ACCESS_DENIED, wantIncomplete: true, wantSnapshot: true},
		{name: "unreadable", snapshotErr: snapshotErr, openErr: windows.ERROR_ACCESS_DENIED, wantErr: windows.ERROR_ACCESS_DENIED, wantSnapshot: true},
		{name: "partial", after: []ProcessInfo{{PID: 31337}}, snapshotErr: snapshotErr, openErr: windows.ERROR_ACCESS_DENIED, wantErr: windows.ERROR_ACCESS_DENIED, wantSnapshot: true},
		{name: "unrelated open error", openErr: windows.ERROR_INVALID_HANDLE, wantErr: windows.ERROR_INVALID_HANDLE},
		{name: "already absent", openErr: windows.ERROR_INVALID_PARAMETER},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := startWindowsChromeTerminationFixtureFrom(t, chrome)
			rootHandle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(root))
			if err != nil {
				t.Fatal(err)
			}
			defer windows.CloseHandle(rootHandle)
			requireWindowsTerminationFixtureAlive(t, rootHandle)
			snapshots, deniedOpens := 0, 0
			q := newProcessQuerier(config.DefaultBrowserReaperConfig()).(*windowsProcessQuerier)
			q.processTable = func() ([]ProcessInfo, error) {
				snapshots++
				if snapshots == 1 {
					return []ProcessInfo{{PID: root}, {PID: deniedPID, PPID: root}}, nil
				}
				if snapshots != 2 || !tc.wantSnapshot {
					t.Fatalf("unexpected process snapshot %d", snapshots)
				}
				return tc.after, tc.snapshotErr
			}
			q.openProcess = func(access uint32, inherit bool, pid uint32) (windows.Handle, error) {
				switch pid {
				case uint32(root):
					return windows.OpenProcess(access, inherit, pid)
				case deniedPID:
					deniedOpens++
					if deniedOpens != 1 {
						t.Fatalf("denied PID opened again")
					}
					return 0, tc.openErr
				default:
					t.Fatalf("unexpected open of PID %d", pid)
					return 0, nil
				}
			}

			err = q.KillProcessTree(root)
			if !errors.Is(err, tc.wantErr) || tc.snapshotErr != nil && !errors.Is(err, tc.snapshotErr) {
				t.Fatalf("kill result = %v, want %v and snapshot error %v", err, tc.wantErr, tc.snapshotErr)
			}
			if tc.wantIncomplete && (err == nil || !strings.Contains(err.Error(), "snapshot omits the current process")) {
				t.Fatalf("incomplete snapshot lost its diagnostic: %v", err)
			}
			wantSnapshots := 1
			if tc.wantSnapshot {
				wantSnapshots++
			}
			if snapshots != wantSnapshots || deniedOpens != 1 {
				t.Fatalf("snapshots = %d, opens = %d", snapshots, deniedOpens)
			}
			if tc.wantErr != nil {
				// Abort before terminating even the owned, held root.
				requireWindowsTerminationFixtureAlive(t, rootHandle)
			} else if status, err := windows.WaitForSingleObject(rootHandle, 0); err != nil || status != windows.WAIT_OBJECT_0 {
				t.Fatalf("owned root did not exit: wait status %#x, error %v", status, err)
			}
		})
	}
}

func TestWindowsChromeTerminationAcceptsAlreadyExitedOwnedProcess(t *testing.T) {
	if os.Getenv(windowsChromeTerminationFixtureEnv) == "1" {
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}

	pid, exit := startWindowsChromeTerminationFixture(t)
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open owned process: %v", err)
	}
	defer windows.CloseHandle(handle)
	requireWindowsTerminationFixtureAlive(t, handle)

	// Reproduce the exit between the pre-termination liveness check and
	// TerminateProcess while keeping that exact process handle open.
	exit()
	err = windows.TerminateProcess(handle, 1)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("terminate already exited process: %v, want ERROR_ACCESS_DENIED", err)
	}
	if terminateErr, waitErr := waitForChromeProcessExit(t.Context(), handle, time.Millisecond, err); terminateErr != nil || waitErr != nil {
		t.Fatalf("reporting an error for exited process: terminate %v, wait %v", terminateErr, waitErr)
	}
	if terminateErr, waitErr := waitForChromeProcessExit(t.Context(), handle, time.Millisecond, windows.ERROR_INVALID_HANDLE); !errors.Is(terminateErr, windows.ERROR_INVALID_HANDLE) || waitErr != nil {
		t.Fatalf("ignored unexpected termination error: terminate %v, wait %v", terminateErr, waitErr)
	}
	if terminateErr, waitErr := waitForChromeProcessExit(t.Context(), 0, time.Millisecond, windows.ERROR_ACCESS_DENIED); !errors.Is(terminateErr, windows.ERROR_ACCESS_DENIED) || !errors.Is(waitErr, windows.ERROR_INVALID_HANDLE) {
		t.Fatalf("invalid wait handle lost proof failure: terminate %v, wait %v", terminateErr, waitErr)
	}
}

func TestWindowsChromeTerminationRejectsAccessDeniedForLiveProcess(t *testing.T) {
	pid, exit := startWindowsChromeTerminationFixture(t)
	// A synchronization-only handle cannot request termination.
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open owned process for synchronization only: %v", err)
	}
	defer windows.CloseHandle(handle)
	requireWindowsTerminationFixtureAlive(t, handle)

	err = windows.TerminateProcess(handle, 1)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("terminate without access: %v, want ERROR_ACCESS_DENIED", err)
	}
	expired, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	if terminateErr, waitErr := waitForChromeProcessExit(expired, handle, time.Millisecond, err); !errors.Is(terminateErr, windows.ERROR_ACCESS_DENIED) || !errors.Is(waitErr, context.DeadlineExceeded) {
		t.Fatalf("lost live process denial or timeout: terminate %v, wait %v", terminateErr, waitErr)
	}
	requireWindowsTerminationFixtureAlive(t, handle)
	exit()
}

func TestWindowsChromeTerminationAcceptsCooperativeExitAfterDenial(t *testing.T) {
	pid, exit := startWindowsChromeTerminationFixture(t)
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open owned process for synchronization only: %v", err)
	}
	defer windows.CloseHandle(handle)

	err = windows.TerminateProcess(handle, 1)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("terminate without access: %v, want ERROR_ACCESS_DENIED", err)
	}
	requireWindowsTerminationFixtureAlive(t, handle)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// The child receives EOF only after the final wait first observes it
	// alive and reaches the poll. No timing assumption about child startup
	// or about the Windows scheduler is needed.
	waitContext := &windowsChromeExitOnPollContext{Context: ctx, exit: exit}
	terminateErr, waitErr := waitForChromeProcessExit(waitContext, handle, time.Millisecond, err)
	if terminateErr != nil || waitErr != nil || waitContext.exit != nil {
		t.Fatalf("cooperative exit after denial: terminate %v, wait %v, polled %t", terminateErr, waitErr, waitContext.exit == nil)
	}
}

type windowsChromeExitOnPollContext struct {
	context.Context
	exit func()
}

func (ctx *windowsChromeExitOnPollContext) Done() <-chan struct{} {
	if ctx.exit != nil {
		ctx.exit()
		ctx.exit = nil
	}
	return ctx.Context.Done()
}

func requireWindowsTerminationFixtureAlive(t *testing.T, handle windows.Handle) {
	t.Helper()
	status, err := windows.WaitForSingleObject(handle, 0)
	if err != nil || status != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("process isn't alive: wait status %#x, error %v", status, err)
	}
}

const windowsChromeTerminationFixtureEnv = "CODENERD_TEST_CHROME_TERMINATION_CHILD"

func startWindowsChromeTerminationFixture(t *testing.T) (pid int, exit func()) {
	t.Helper()
	return startWindowsChromeTerminationFixtureFrom(t, os.Args[0])
}

func startWindowsChromeTerminationFixtureFrom(t *testing.T, executable string) (pid int, exit func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestWindowsChromeTerminationAcceptsAlreadyExitedOwnedProcess$")
	cmd.Env = append(os.Environ(), windowsChromeTerminationFixtureEnv+"=1")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = input.Close()
		cancel()
		<-done
	})
	return cmd.Process.Pid, func() {
		t.Helper()
		if err := input.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
			if waitErr != nil {
				t.Fatalf("owned fixture did not exit cleanly: %v", waitErr)
			}
		case <-ctx.Done():
			t.Fatalf("owned fixture did not exit: %v", ctx.Err())
		}
	}
}
