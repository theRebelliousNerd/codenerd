package specs

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestConfirmationWritersInSeparateProcessesKeepBothUpdates(t *testing.T) {
	const childEnv = "CODENERD_SPEC_CONFIRM_WRITER_ROOT"
	childLink := LinkKey{Spec: "other-spec", Code: "other-code"}
	parentLink := LinkKey{Spec: "section", Code: "element"}
	if root := os.Getenv(childEnv); root != "" {
		fmt.Println("ready")
		_, err := OpenStore(root).Update(func(current Confirmations) (Confirmations, error) {
			fmt.Println("read")
			if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
				return nil, err
			}
			return Confirm(current, childLink.Spec, childLink.Code, "s2", "c2", 2), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}

	root := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestConfirmationWritersInSeparateProcessesKeepBothUpdates$")
	cmd.Env = append(os.Environ(), childEnv+"="+root)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	store := OpenStore(root)
	var done chan error
	_, err = store.Update(func(current Confirmations) (Confirmations, error) {
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		ready := make(chan bool, 1)
		read := make(chan struct{})
		done = make(chan error, 1)
		go func() {
			lines := bufio.NewScanner(stdout)
			ready <- lines.Scan() && lines.Text() == "ready"
			if lines.Scan() && lines.Text() == "read" {
				close(read)
			}
			for lines.Scan() {
			}
			done <- cmd.Wait()
		}()
		if !<-ready {
			return nil, fmt.Errorf("child did not start an update")
		}
		// A writer without a cross-process lock can already read the old
		// generation but cannot publish until this update has returned.
		select {
		case <-read:
		case <-time.After(20 * time.Millisecond):
		}
		return Confirm(current, parentLink.Spec, parentLink.Code, "s1", "c1", 1), nil
	})
	_ = stdin.Close()
	if done != nil {
		if waitErr := <-done; waitErr != nil {
			t.Errorf("child did not publish: %v", waitErr)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	final, err := store.Load()
	if err != nil || len(final) != 2 || final[parentLink].ConfirmedAt != 1 || final[childLink].ConfirmedAt != 2 {
		t.Fatalf("concurrent confirmations = %v, %v", final, err)
	}
}
