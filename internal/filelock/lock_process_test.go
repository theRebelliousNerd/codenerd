package filelock

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	childRoleEnv = "CODENERD_FILELOCK_TEST_ROLE"
	childPathEnv = "CODENERD_FILELOCK_TEST_PATH"
	eventPrefix  = "filelock-test:"
)

func TestAcquireExistingCrossProcess(t *testing.T) {
	switch os.Getenv(childRoleEnv) {
	case "holder":
		runLockHolder(t, os.Getenv(childPathEnv))
		return
	case "reader":
		runLockReader(t, os.Getenv(childPathEnv))
		return
	}

	for _, ending := range []string{"release", "exit"} {
		t.Run(ending, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			t.Cleanup(cancel)
			marker := filepath.Join(t.TempDir(), "existing marker.lock")
			contents := []byte{0, 255, 'o', 'w', 'n', 'e', 'r', '\n', 0}
			if err := os.WriteFile(marker, contents, 0o600); err != nil {
				t.Fatal(err)
			}

			holder := startLockChild(t, ctx, "holder", marker)
			holder.want(t, ctx, "held")
			reader := startLockChild(t, ctx, "reader", marker)
			reader.want(t, ctx, "contended")

			// The reader already received a native lock conflict while the
			// holder waited for our command. Give its blocking AcquireExisting
			// call a chance to report incorrectly early success or error.
			blocked := time.NewTimer(200 * time.Millisecond)
			defer blocked.Stop()
			select {
			case event, ok := <-reader.events:
				if !ok {
					reader.wait(t, ctx)
				}
				t.Fatalf("reader finished while holder still owned the lock: %q", event)
			case <-blocked.C:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			holder.send(t, ending)
			if ending == "release" {
				holder.want(t, ctx, "released")
			} else {
				holder.wait(t, ctx)
			}
			reader.want(t, ctx, "acquired and released")
			reader.wait(t, ctx)
			if ending == "release" {
				// This acknowledgement requires the original holder to
				// remain alive through the reader's successful acquisition.
				holder.send(t, "done")
				holder.want(t, ctx, "done")
				holder.wait(t, ctx)
			}

			got, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, contents) {
				t.Errorf("marker bytes = %x, want %x", got, contents)
			}
		})
	}
}

func runLockHolder(t *testing.T, path string) {
	lock, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(eventPrefix + "held")
	commands := bufio.NewScanner(os.Stdin)
	switch readLockCommand(t, commands) {
	case "release":
		if err := lock.Release(); err != nil {
			t.Fatal(err)
		}
		fmt.Println(eventPrefix + "released")
		if cmd := readLockCommand(t, commands); cmd != "done" {
			t.Fatalf("unexpected command after release: %q", cmd)
		}
		fmt.Println(eventPrefix + "done")
	case "exit":
		// Keep the descriptor reachable through this point. The process
		// exits without Release or any Go cleanup.
		runtime.KeepAlive(lock)
		os.Exit(0)
	default:
		t.Fatal("unexpected holder command")
	}
}

func readLockCommand(t *testing.T, commands *bufio.Scanner) string {
	t.Helper()
	if !commands.Scan() {
		t.Fatalf("reading holder command: %v", commands.Err())
	}
	return commands.Text()
}

func runLockReader(t *testing.T, path string) {
	if err := probeLockContention(path); err != nil {
		t.Fatal(err)
	}
	fmt.Println(eventPrefix + "contended")
	lock, err := AcquireExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	fmt.Println(eventPrefix + "acquired and released")
}

type lockChild struct {
	input   io.WriteCloser
	events  chan string
	done    chan struct{}
	output  string
	waitErr error
}

func startLockChild(t *testing.T, ctx context.Context, role, path string) *lockChild {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestAcquireExistingCrossProcess$")
	cmd.Env = append(os.Environ(), childRoleEnv+"="+role, childPathEnv+"="+path)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	child := &lockChild{input: input, events: make(chan string, 4), done: make(chan struct{})}
	go func() {
		scanner := bufio.NewScanner(output)
		var log strings.Builder
		for scanner.Scan() {
			line := scanner.Text()
			fmt.Fprintln(&log, line)
			if event, ok := strings.CutPrefix(line, eventPrefix); ok {
				child.events <- event
			}
		}
		child.waitErr = cmd.Wait()
		child.output = log.String()
		close(child.done)
		close(child.events)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-child.done
	})
	return child
}

func (p *lockChild) send(t *testing.T, command string) {
	t.Helper()
	if _, err := fmt.Fprintln(p.input, command); err != nil {
		t.Fatal(err)
	}
}

func (p *lockChild) want(t *testing.T, ctx context.Context, expected string) {
	t.Helper()
	select {
	case event, ok := <-p.events:
		if !ok {
			p.wait(t, ctx)
		}
		if event != expected {
			t.Fatalf("expected child event %q, got %q", expected, event)
		}
	case <-ctx.Done():
		t.Fatalf("waiting for child event %q: %v", expected, ctx.Err())
	}
}

func (p *lockChild) wait(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-p.done:
		if p.waitErr != nil {
			t.Fatalf("child exited: %v\n%s", p.waitErr, p.output)
		}
	case <-ctx.Done():
		t.Fatalf("waiting for child exit: %v", ctx.Err())
	}
}
