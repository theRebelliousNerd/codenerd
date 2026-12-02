//go:build unix

package session

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A canceled verification command takes its whole process tree with it.
// The runners used to call exec.Cmd.CombinedOutput directly: a cancel killed
// only the direct child, and a grandchild (the test binary `go test` starts,
// here a backgrounded sleep) kept the output pipe open, so the runner blocked
// until it exited and then left it running (audit
// verification-process-cleanup-parity).
func TestVerificationRunners_CancelKillsTheProcessTree(t *testing.T) {
	cases := []struct {
		name string
		run  func(ctx context.Context, dir, script string) ([]byte, error)
	}{
		{"build", func(ctx context.Context, dir, script string) ([]byte, error) {
			return runVerificationProcess(ctx, dir, os.Environ(), "sh", []string{script})
		}},
		{"test", func(ctx context.Context, dir, script string) ([]byte, error) {
			return runVerificationProcess(ctx, dir, os.Environ(), "sh", []string{script})
		}},
		{"gopls", func(ctx context.Context, dir, script string) ([]byte, error) {
			// goplsCheckProcess runs `<bin> check main.go`. With bin = sh and the
			// fixture saved as dir/check, sh reads the script instead of the
			// kernel executing it: executing a file this process just wrote
			// fails with ETXTBSY whenever a parallel subtest forks while the
			// write is open (the child inherits the descriptor), and the
			// fixture then never starts.
			if err := os.Link(script, filepath.Join(dir, "check")); err != nil {
				return nil, err
			}
			return goplsCheckProcess(ctx, "sh", dir, []string{"main.go"})
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "grandchild.pid")
			script := filepath.Join(dir, "tool.sh")
			body := "#!/bin/sh\nsleep 60 &\necho $! > " + strconv.Quote(pidFile) + "\nwait\n"
			if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				_, _ = tc.run(ctx, dir, script)
			}()
			pid := waitForPID(t, pidFile)
			cancel()

			select {
			case <-returned:
			case <-time.After(15 * time.Second):
				t.Fatal("the runner stayed blocked after cancel: a grandchild kept its output pipe open")
			}
			deadline := time.Now().Add(5 * time.Second)
			for processLive(pid) {
				if time.Now().After(deadline) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Fatalf("grandchild %d outlived the canceled command", pid)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

func waitForPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the fixture never started its grandchild")
	return 0
}

// processLive reports whether pid is a running (not zombie) process.
func processLive(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return false
	}
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return runtime.GOOS != "linux" // no /proc: kill(0) succeeding is all we know
	}
	// The state follows the parenthesised command name.
	s := string(stat)
	if i := strings.LastIndexByte(s, ')'); i >= 0 && i+2 < len(s) {
		return s[i+2] != 'Z'
	}
	return true
}
