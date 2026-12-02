//go:build linux || darwin

package gates

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"codenerd/internal/lintreport"
)

func TestErrorFree_CancelStopsTheCommandTree(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is unavailable")
	}
	root := t.TempDir()
	command := commandGate{
		binary: sh,
		args:   []string{"-c", `(touch ready; sleep 2; touch escaped) & wait`},
		read: func(string, string, string) ([]lintreport.Finding, string, error) {
			return nil, "", nil
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan Measurement, 1)
	go func() { done <- command.Measure(ctx, root) }()

	started := time.Now()
	for {
		if _, err := os.Stat(filepath.Join(root, "ready")); err == nil {
			break
		}
		if time.Since(started) > 5*time.Second {
			t.Fatal("gate child did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case result := <-done:
		if result.Status != MeasureUnverified || result.ExitCode != nil {
			t.Fatalf("canceled gate reported a verdict: %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("gate stayed blocked on a descendant's output pipes")
	}
	if _, err := os.Stat(filepath.Join(root, "escaped")); !os.IsNotExist(err) {
		t.Fatalf("unexpected descendant marker state: %v", err)
	}
}

func TestErrorFree_OversizedReportHasNoVerdict(t *testing.T) {
	head, err := exec.LookPath("head")
	if err != nil {
		t.Skip("head is unavailable")
	}
	command := commandGate{
		binary: head,
		args:   []string{"-c", strconv.Itoa(errorFreeStreamLimit + 1), "/dev/zero"},
		read: func(string, string, string) ([]lintreport.Finding, string, error) {
			t.Fatal("a truncated report reached the finding parser")
			return nil, "", nil
		},
	}
	got := command.Measure(t.Context(), t.TempDir())
	if got.Status != MeasureUnverified || got.ExitCode == nil || *got.ExitCode != 0 ||
		!strings.Contains(got.Reason, "1 bytes omitted") || !strings.Contains(got.Output, "1 bytes dropped") {
		t.Fatalf("oversized report: status=%s exit=%v reason=%q output length=%d", got.Status, got.ExitCode, got.Reason, len(got.Output))
	}
}
