package knowledge

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGoDocHostRejectsWrongGoAndRechecksReplacement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX launcher")
	}
	bin := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "calls")
	t.Setenv("PATH", bin)
	t.Setenv("CODENERD_GO_DOC_PROBE_CALLS", logPath)
	path := filepath.Join(bin, "go")
	write := func(command string) {
		t.Helper()
		const prelude = "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$CODENERD_GO_DOC_PROBE_CALLS\"\n"
		temp := filepath.Join(bin, "replacement")
		if err := os.WriteFile(temp, []byte(prelude+command), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(temp, path); err != nil {
			t.Fatal(err)
		}
	}
	write("printf 'Go: Unknown option: %s\\n' \"$1\" >&2\nexit 1\n")

	src := GoDocSource{Workspace: t.TempDir()}
	acquirer := Acquirer{Sources: []Source{src}}
	if got := acquirer.Available(); len(got) != 0 {
		t.Fatalf("wrong Go was advertised: %v", got)
	}
	subject := Subject{Topic: "dependency", Module: "example.test/dependency", Version: "v1.2.3", Ecosystem: "go"}
	if atoms, err := src.Acquire(t.Context(), subject); len(atoms) != 0 || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("wrong Go returned atoms=%v err=%v", atoms, err)
	}
	if atoms, rows := acquirer.Acquire(t.Context(), subject); len(atoms) != 0 || len(rows) != 1 || rows[0].Status != StatusUnavailable {
		t.Fatalf("wrong Go acquisition: atoms=%v outcomes=%+v", atoms, rows)
	}

	write(`case "$1" in
	version) printf 'go version go1.27.3 linux/amd64\n';;
	list) printf 'v1.2.3\n';;
	doc) printf 'package dependency // authoritative fixture\n';;
	*) exit 2;;
	esac
	`)
	if got := acquirer.Available(); len(got) != 1 || got[0] != "godoc" {
		t.Fatalf("replaced Go was unavailable: %v", got)
	}
	for i := 0; i < 2; i++ {
		atoms, err := src.Acquire(t.Context(), subject)
		if err != nil || len(atoms) != 1 || atoms[0].Source != "godoc/example.test/dependency@v1.2.3" {
			t.Fatalf("pinned acquisition %d: atoms=%v err=%v", i, atoms, err)
		}
	}
	subject.Version = "v9.0.0"
	if atoms, err := src.Acquire(t.Context(), subject); len(atoms) != 0 || err == nil || errors.Is(err, ErrUnavailable) ||
		!strings.Contains(err.Error(), "resolved to v1.2.3, requested v9.0.0") {
		t.Fatalf("pin mismatch atoms=%v err=%v", atoms, err)
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(calls), "version\nversion\nlist\ndoc\nlist\ndoc\nlist\n"; got != want {
		t.Fatalf("Go invocations = %q, want %q", got, want)
	}
}
