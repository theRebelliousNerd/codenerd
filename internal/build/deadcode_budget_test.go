//go:build linux

package build

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeadcodeBudgetScript(t *testing.T) {
	root := repoRoot(t)
	script, err := os.ReadFile(filepath.Join(root, "scripts", "deadcode-budget.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const old = "cmd/a.go\tFormer\ncmd/a.go\tKnown\n"
	const updated = "cmd/a.go\tKnown\ncmd/b.go\tNew\n"
	const equivalent = "cmd/b.go\tNew\r\ncmd/a.go\tKnown\r\n"
	for _, tc := range []struct {
		name, mode, initial, want string
		update                    bool
		status                    int
		messages                  []string
	}{
		{"install failure", "install-failure", old, old, true, 42, []string{"fixture install failure"}},
		{"install interrupted", "install-interrupted", old, old, true, 143, nil},
		{"analysis failure", "analysis-failure", old, old, true, 1, []string{"deadcode analysis failed", "fixture analysis failure"}},
		{"first update analysis failure", "analysis-failure", "", "", true, 1, []string{"deadcode analysis failed"}},
		{"failed check", "analysis-failure", old, old, false, 1, []string{"deadcode analysis failed"}},
		{"publication failure", "publication-failure", old, old, true, 41, []string{"fixture publication failure"}},
		{"update", "success", old, updated, true, 0, []string{"Wrote scripts/testdata/deadcode-baseline.txt (2 entries)."}},
		{"first update", "success", "", updated, true, 0, []string{"Wrote scripts/testdata/deadcode-baseline.txt (2 entries)."}},
		{"drift", "success", old, old, false, 1, []string{"New unreachable functions (1)", "cmd/b.go:1: unreachable function: New", "Functions that are no longer unreachable (1)", "cmd/a.go\tFormer"}},
		{"no drift", "success", equivalent, equivalent, false, 0, []string{"Dead-code budget holds: 2 known unreachable functions, no drift."}},
		{"missing baseline", "install-failure", "", "", false, 2, []string{"No baseline at scripts/testdata/deadcode-baseline.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			scripts := filepath.Join(dir, "scripts")
			data := filepath.Join(scripts, "testdata")
			bin := filepath.Join(dir, "bin")
			tmp := filepath.Join(dir, "tmp")
			for _, path := range []string{data, bin, tmp} {
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path string, contents []byte, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, contents, mode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, mode); err != nil {
					t.Fatal(err)
				}
			}
			scriptPath := filepath.Join(scripts, "deadcode-budget.sh")
			write(scriptPath, script, 0o700)
			write(filepath.Join(bin, "go"), []byte(deadcodeBudgetFixtureGo), 0o700)
			analyzer := filepath.Join(bin, "deadcode-fixture")
			write(analyzer, []byte(deadcodeBudgetFixtureAnalyzer), 0o700)
			if tc.mode == "publication-failure" {
				write(filepath.Join(bin, "mv"), []byte("#!/usr/bin/env bash\necho 'fixture publication failure' >&2\nexit 41\n"), 0o700)
			}
			baseline := filepath.Join(data, "deadcode-baseline.txt")
			var reader *os.File
			if tc.initial != "" {
				write(baseline, []byte(tc.initial), 0o640)
				opened, err := os.Open(baseline)
				if err != nil {
					t.Fatal(err)
				}
				reader = opened
				defer reader.Close()
			}
			args := []string{"-c", `umask 022; exec bash "$@"`, "deadcode-budget-fixture", scriptPath}
			if tc.update {
				args = append(args, "--update")
			}
			cmd := exec.CommandContext(t.Context(), "bash", args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "TMPDIR="+tmp,
				"DEADCODE_GOOS=linux", "DEADCODE_GOARCH=amd64", "DEADCODE_FIXTURE_MODE="+tc.mode,
				"DEADCODE_FIXTURE_ANALYZER="+analyzer, "LC_ALL=C")
			output, err := cmd.CombinedOutput()
			status := 0
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Fatalf("run gate: %v", err)
				}
				status = exit.ExitCode()
			}
			if status != tc.status {
				t.Errorf("exit = %d, want %d\n%s", status, tc.status, output)
			}
			for _, message := range tc.messages {
				if !strings.Contains(string(output), message) {
					t.Errorf("missing %q in output:\n%s", message, output)
				}
			}
			got, err := os.ReadFile(baseline)
			if tc.want == "" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("baseline should still be absent, got %q, %v", got, err)
				}
			} else {
				if err != nil || string(got) != tc.want {
					t.Errorf("baseline = %q, %v; want %q", got, err, tc.want)
				}
				info, err := os.Stat(baseline)
				wantMode := os.FileMode(0o640)
				if tc.initial == "" {
					wantMode = 0o644
				}
				if err != nil || info.Mode().Perm() != wantMode {
					t.Errorf("baseline permissions = %v, %v; want %o", info, err, wantMode)
				}
			}
			if reader != nil {
				got, err := io.ReadAll(reader)
				if err != nil || string(got) != tc.initial {
					t.Errorf("reader opened before the invocation saw %q, %v; want %q", got, err, tc.initial)
				}
			}
			for _, path := range []string{tmp, data} {
				entries, err := os.ReadDir(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if path != data || entry.Name() != filepath.Base(baseline) {
						t.Errorf("left temporary file or directory %s", filepath.Join(path, entry.Name()))
					}
				}
			}
		})
	}
}

const deadcodeBudgetFixtureGo = `#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  install)
    [[ "$#" == 2 && "$2" == golang.org/x/tools/cmd/deadcode@v0.50.0 ]]
    cp "$DEADCODE_FIXTURE_ANALYZER" "$GOBIN/deadcode"
    if [[ "$DEADCODE_FIXTURE_MODE" == install-failure ]]; then
      echo 'fixture install failure' >&2
      exit 42
    fi
    if [[ "$DEADCODE_FIXTURE_MODE" == install-interrupted ]]; then
      kill -TERM "$PPID"
    fi
    ;;
  env)
    [[ "$#" == 2 && "$2" == GOOS ]]
    echo linux
    ;;
  *) exit 44 ;;
esac
`

const deadcodeBudgetFixtureAnalyzer = `#!/usr/bin/env bash
set -euo pipefail
[[ "$#" == 1 && "$1" == ./cmd/... && "$GOOS" == linux && "$GOARCH" == amd64 ]]
if [[ "$DEADCODE_FIXTURE_MODE" == analysis-failure ]]; then
  echo 'cmd/partial.go:2:3: unreachable func: Partial'
  echo 'fixture analysis failure' >&2
  exit 43
fi
printf '%s\r\n' 'cmd\b.go:10:3: unreachable func: New' 'cmd/a.go:45:17: unreachable func: Known' 'cmd/a.go:99:4: unreachable func: Known'
`
