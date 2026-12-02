//go:build linux || darwin

package processutil

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunContext_CancelAfterDriverExitStillKillsPipeOwner(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh unavailable")
	}
	root := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	cmd := exec.CommandContext(ctx, sh, "-c", `printf '%s' "$$" > pid; (touch ready; sleep 2; touch late) & exit 0`)
	cmd.Dir = root
	done := make(chan error, 1)
	go func() {
		_, err := CombinedOutputContext(ctx, cmd)
		done <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		parent, _ := os.ReadFile(filepath.Join(root, "pid"))
		pid, _ := strconv.Atoi(strings.TrimSpace(string(parent)))
		if _, err := os.Stat(filepath.Join(root, "ready")); err == nil && pid > 0 && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("driver was not reaped while its descendant held the pipe")
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("owned pipe returned outcome %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled command stayed blocked on its pipe owner")
	}
	time.Sleep(time.Until(start.Add(2100 * time.Millisecond)))
	if _, err := os.Stat(filepath.Join(root, "late")); !os.IsNotExist(err) {
		t.Fatalf("descendant survived cancellation: %v", err)
	}
}
