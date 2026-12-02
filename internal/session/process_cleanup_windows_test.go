package session

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsVerificationCancelJoinsDescendants(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, _ = runVerificationProcess(ctx, dir, append(os.Environ(), "CODENERD_VERIFY_TREE_ROLE=parent"), exe, []string{"-test.run=^TestWindowsVerificationHelper$"})
	}()

	// The child's own PID is the readiness signal, so it has already been
	// created before cancellation and the handle names that exact process.
	var handle windows.Handle
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(filepath.Join(dir, "ready.pid")); err == nil {
			if pid, err := strconv.ParseUint(string(data), 10, 32); err == nil && pid > 0 {
				handle, err = windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
				if err != nil {
					t.Fatal(err)
				}
				break
			}
		}
		select {
		case <-returned:
			t.Fatal("verification exited before the child was ready")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if handle == 0 {
		t.Fatal("the verification descendant never signaled readiness")
	}
	defer windows.CloseHandle(handle)
	defer windows.TerminateProcess(handle, 1)
	if state, err := windows.WaitForSingleObject(handle, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("descendant before cancellation: state=%d err=%v", state, err)
	}
	stop()
	select {
	case <-returned:
	case <-time.After(15 * time.Second):
		t.Fatal("verification did not return after cancellation")
	}
	if state, err := windows.WaitForSingleObject(handle, 5000); err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("descendant after cancellation: state=%d err=%v", state, err)
	}
}

func TestWindowsVerificationHelper(t *testing.T) {
	switch os.Getenv("CODENERD_VERIFY_TREE_ROLE") {
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=^TestWindowsVerificationHelper$")
		child.Env = append(os.Environ(), "CODENERD_VERIFY_TREE_ROLE=child")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Run(); err != nil {
			t.Fatal(err)
		}
	case "child":
		if err := os.WriteFile("ready.pid", []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(45 * time.Second)
	default:
		t.Skip("subprocess fixture")
	}
}
