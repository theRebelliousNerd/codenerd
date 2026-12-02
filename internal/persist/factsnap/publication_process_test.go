package factsnap

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"codenerd/internal/filelock"
)

func TestSnapshotReaderWaitsForCrossProcessPublication(t *testing.T) {
	const childPathEnv = "CODENERD_FACTSNAP_PUBLICATION_TEST_PATH"
	if path := os.Getenv(childPathEnv); path != "" {
		fmt.Println("reading")
		rows, err := Read(path)
		if err != nil || len(rows) != 2 {
			t.Fatalf("read across process publication: %v, %v", rows, err)
		}
		return
	}

	path, err := WritePath(filepath.Join(t.TempDir(), "target"), sampleFacts(1), Options{})
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := WritePath(filepath.Join(t.TempDir(), "replacement"), sampleFacts(2), Options{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(replacement)
	if err != nil {
		t.Fatal(err)
	}
	sidecar, err := os.ReadFile(replacement + ExtSHA256)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := filelock.Acquire(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if lock != nil {
			_ = lock.Release()
		}
	}()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestSnapshotReaderWaitsForCrossProcessPublication$")
	cmd.Env = append(os.Environ(), childPathEnv+"="+path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	ready := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		ready <- scanner.Scan() && scanner.Text() == "reading"
		for scanner.Scan() {
		}
		done <- cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
	})

	if !<-ready {
		err := <-done
		t.Fatalf("child did not start snapshot read: %v, %s", err, stderr.String())
	}
	select {
	case err := <-done:
		t.Fatalf("reader finished between file updates: %v, %s", err, stderr.String())
	case <-time.After(10 * time.Millisecond):
	}
	if err := os.WriteFile(path+ExtSHA256, sidecar, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	lock = nil
	if err := <-done; err != nil {
		t.Fatalf("reader did not observe complete generation: %v, %s", err, stderr.String())
	}
}
