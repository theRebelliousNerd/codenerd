package build

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/config"
)

func TestTestTagsUseExactParsedModuleAndAHeader(t *testing.T) {
	t.Setenv("GOFLAGS", "")
	for _, tc := range []struct {
		name, manifest   string
		headerFile, want bool
	}{
		{"lookalike", "module example.org/mycodenerdtools\n", true, false},
		{"comment and tab", "module\t\"example.org/fork/codenerd\" // local fork\n", true, true},
		{"directory called header", "module codenerd\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, filepath.Join(root, "go.mod"), tc.manifest)
			header := filepath.Join(root, "sqlite_headers", "sqlite3.h")
			if tc.headerFile {
				write(t, header, "/* placeholder */")
			} else {
				mustMkdir(t, header)
			}
			if got := TestTagsForWorkspace(root); (len(got) > 0) != tc.want {
				t.Fatalf("tags = %v, want detected: %v", got, tc.want)
			}
			env, _ := GoInvocation(root, root, []string{"test", "./..."})
			if got := envValue(env, "GOFLAGS"); strings.Contains(got, "-tags=sqlite_vec") != tc.want {
				t.Errorf("verification environment flags = %q, want detected: %v", got, tc.want)
			}
		})
	}
}

func TestAppendGoFlagsRetainsValuesAndSeparatesForwardedArguments(t *testing.T) {
	cfg := &config.UserConfig{Build: &config.BuildConfig{GoFlags: []string{"-tags", "integration", "-ldflags", "-s", "-count", "2"}}}
	args := []string{"test", "--count=5", "./...", "-args", "-tags", "test-parameter"}
	want := []string{"test", "-tags", "integration", "-ldflags", "-s", "--count=5", "./...", "-args", "-tags", "test-parameter"}
	if got := AppendGoFlags(cfg, t.TempDir(), args); !slices.Equal(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestWithCountOneChecksRealFlagTokens(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`-ldflags=-X=value-count=7`, `-ldflags=-X=value-count=7 -count=1`},
		{`'-ldflags=-X hello=-count=7'`, `'-ldflags=-X hello=-count=7' -count=1`},
		{`'-count=7'`, `'-count=7'`},
	} {
		if got := withCountOne(tc.input); got != tc.want {
			t.Errorf("withCountOne(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestGoInvocationRunsConfiguredTaggedTestWithForwardedFlag(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "module example.org/fixture\n\ngo 1.24\n")
	write(t, filepath.Join(root, ".nerd", "config.json"), `{"build":{"go_flags":["-tags","verification_fixture"],"env_vars":{"GOPROXY":"off","GOTOOLCHAIN":"local","GOFLAGS":""}}}`)
	write(t, filepath.Join(root, "fixture_test.go"), `//go:build verification_fixture

package fixture

import (
	"flag"
	"testing"
)

var forwarded = flag.String("tags", "", "test-only parameter")

func TestExpectedEvidence(t *testing.T) {
	if *forwarded != "binary-parameter" {
		t.Fatalf("forwarded parameter = %q", *forwarded)
	}
	t.Log("configured tagged verification ran")
}
`)
	env, argv := GoInvocation(root, root, []string{"test", "-v", "./...", "-args", "-tags", "binary-parameter"})
	cmd := exec.CommandContext(t.Context(), "go", argv...)
	cmd.Dir, cmd.Env = root, env
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "configured tagged verification ran") {
		t.Fatalf("expected test never ran, argv %v: %v\n%s", argv, err, output)
	}
}

func TestGoInvocationFindsHeadersWhenWorkspaceContainsSpaces(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler is installed")
	}
	root := filepath.Join(t.TempDir(), "workspace with spaces")
	write(t, filepath.Join(root, "go.mod"), "module example.org/fixture\n\ngo 1.24\n")
	const settings = `{"build":{"env_vars":{"GOPROXY":"off","GOTOOLCHAIN":"local","GOFLAGS":"","CGO_ENABLED":"1","CC":"cc"}}}`
	write(t, filepath.Join(root, ".nerd", "config.json"), settings)
	write(t, filepath.Join(root, "include", "fixture.h"), "#define FIXTURE_VALUE 7\n")
	write(t, filepath.Join(root, "fixture.go"), `package fixture
// #include "fixture.h"
import "C"

func answer() int { return int(C.FIXTURE_VALUE) }
`)
	write(t, filepath.Join(root, "fixture_test.go"), `package fixture
import "testing"
func TestHeader(t *testing.T) {
	if answer() != 7 { t.Fatalf("answer = %d", answer()) }
}
`)
	env, argv := GoInvocation(root, root, []string{"test", "./..."})
	cmd := exec.CommandContext(t.Context(), "go", argv...)
	cmd.Dir, cmd.Env = root, env
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("valid CGO verification failed: %v\n%s", err, output)
	}
}

func TestCodeNERDTagDoesNotDiscardUnrelatedGoFlags(t *testing.T) {
	t.Setenv("GOFLAGS", "-mod=readonly")
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "module codenerd\n")
	write(t, filepath.Join(root, "sqlite_headers", "sqlite3.h"), "/* fixture */")
	env, _ := GoInvocation(root, root, []string{"test", "./..."})
	if got := envValue(env, "GOFLAGS"); got != "-mod=readonly -tags=sqlite_vec -count=1" {
		t.Fatalf("verification flags = %q", got)
	}
}
