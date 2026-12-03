//go:build windows

package browser

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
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
	if err := checkChromeTermination(handle, err); err != nil {
		t.Fatalf("reporting an error for exited process: %v", err)
	}
	if err := checkChromeTermination(handle, windows.ERROR_INVALID_HANDLE); !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
		t.Fatalf("ignored unexpected termination error: %v", err)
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
	if err := checkChromeTermination(handle, err); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("lost access denial for a live process: %v", err)
	}
	requireWindowsTerminationFixtureAlive(t, handle)
	exit()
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
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWindowsChromeTerminationAcceptsAlreadyExitedOwnedProcess$")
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
