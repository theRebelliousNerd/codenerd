package gates

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func failed(g Gate, node, output string) Result {
	return Result{Gate: g, Node: node, ExitCode: 1, Output: output}
}

func targets(fs []Finding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Target
	}
	return out
}

func TestFindings_ReadsEachToolchainsFailures(t *testing.T) {
	cases := []struct {
		name   string
		gate   Gate
		node   string
		output string
		want   []string
	}{
		{
			name: "go test failures, log lines folded into the test",
			gate: Gate{ID: "go:test", Kind: Test}, node: "store",
			output: "--- FAIL: TestGet (0.00s)\n    store_test.go:12: got 3, want 4\n--- FAIL: TestPut (0.01s)\n    --- FAIL: TestPut/empty (0.00s)\nFAIL\nFAIL\texample.com/m/store\t0.02s\n",
			want:   []string{"store::TestGet", "store::TestPut", "store::TestPut/empty"},
		},
		{
			name: "go vet / build diagnostics",
			gate: Gate{ID: "go:vet", Kind: Lint}, node: "store",
			output: "# example.com/m/store\nstore/store.go:10:2: fmt.Printf format %d has arg s of wrong type string\nstore/other.go:3:1: unreachable code\n",
			want:   []string{"store/store.go", "store/other.go"},
		},
		{
			name:   "tsc",
			gate:   Gate{ID: "js:typecheck", Kind: Build},
			output: "src/app/main.ts(12,5): error TS2345: Argument of type 'string' is not assignable to parameter of type 'number'.\n",
			want:   []string{"src/app/main.ts"},
		},
		{
			name: "pytest short summary",
			gate: Gate{ID: "python:pytest", Kind: Test}, node: "shop",
			output: "=== short test summary info ===\nFAILED shop/tests/test_cart.py::test_total - AssertionError: assert 3 == 4\nERROR shop/tests/test_db.py\n",
			want:   []string{"shop/tests/test_cart.py::test_total", "shop/tests/test_db.py"},
		},
		{
			name: "python traceback",
			gate: Gate{ID: "python:compile", Kind: Build}, node: "shop",
			output: "*** Error compiling 'shop/cart.py'...\n  File \"shop/cart.py\", line 4\n    def total(:\n              ^\nSyntaxError: invalid syntax\n",
			want:   []string{"shop/cart.py"},
		},
		{
			name:   "cargo test",
			gate:   Gate{ID: "rust:test", Kind: Test},
			output: "running 2 tests\ntest parse::handles_empty ... ok\ntest parse::rejects_bad ... FAILED\n",
			want:   []string{UnattributedTarget + "::parse::rejects_bad"},
		},
		{
			name:   "rustc error with its location",
			gate:   Gate{ID: "rust:build", Kind: Build},
			output: "error[E0425]: cannot find value `x` in this scope\n  --> src/main.rs:3:13\n   |\n",
			want:   []string{"src/main.rs"},
		},
		{
			// cmd/tools/audit_*: each new finding is one positioned line, so
			// recurse attributes it to the package that holds it. Indented,
			// they read as test logs and the whole run was one unattributed
			// "exit status 1".
			name: "codeNERD audits name the file of each finding",
			gate: Gate{ID: "nerd.md:audits", Kind: Audit},
			output: "7 discarded JSON error(s) not in the baseline:\n\n" +
				"internal/session/tool_meter.go:164: discarded JSON error: internal/session  Executor.noteToolCall  json.Marshal(call.Input)\n" +
				"internal/core/kernel_eval_dred_plan.go:106: winner depends on iteration order: internal/core  planOrder  range i\n" +
				"cmd/nerd/chat/async_test.go:140: parallel test touches process-global state: codenerd/cmd/nerd/chat  TestGoroutineCount_AfterOperations  assertNoGoroutineLeak(): counts goroutines across the whole process\n" +
				"internal/session/importer_packages.go:82: dark field (read, never written): modulePackage.ImportPath\n",
			want: []string{"internal/session/tool_meter.go", "internal/core/kernel_eval_dred_plan.go", "cmd/nerd/chat/async_test.go", "internal/session/importer_packages.go"},
		},
		{
			name:   "unreadable failure still reports one finding",
			gate:   Gate{ID: "nerd.md:deadcode", Kind: Audit},
			output: "counting...\nNew unreachable functions (1): pkg.F\n\n",
			want:   []string{UnattributedTarget},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := Findings("/ws", failed(tc.gate, tc.node, tc.output))
			got := targets(fs)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("targets = %v, want %v\nfindings: %+v", got, tc.want, fs)
			}
			for _, f := range fs {
				if f.ID == "" || f.Gate != tc.gate.ID || f.Kind != tc.gate.Kind || f.Message == "" {
					t.Fatalf("incomplete finding: %+v", f)
				}
			}
		})
	}
}

// The same failure keeps its identity when the code above it moves; a test
// keeps its identity when a partial fix changes its message.
func TestFindings_IdentitySurvivesLineMovesAndMessageChanges(t *testing.T) {
	vet := Gate{ID: "go:vet", Kind: Lint}
	a := Findings("/ws", failed(vet, "x", "x/x.go:10:2: unreachable code\n"))
	b := Findings("/ws", failed(vet, "x", "x/x.go:57:9: unreachable code\n"))
	if a[0].ID != b[0].ID || a[0].Signature != b[0].Signature {
		t.Fatalf("a moved diagnostic changed identity: %+v vs %+v", a[0], b[0])
	}
	c := Findings("/ws", failed(vet, "x", "x/x.go:10:2: self-assignment of y\n"))
	if c[0].ID == a[0].ID {
		t.Fatal("a different diagnostic in the same file must be a different finding")
	}

	test := Gate{ID: "go:test", Kind: Test}
	d := Findings("/ws", failed(test, "x", "--- FAIL: TestX (0.00s)\n    x_test.go:5: got 1\n"))
	e := Findings("/ws", failed(test, "x", "--- FAIL: TestX (0.30s)\n    x_test.go:5: got 2\n"))
	if d[0].ID != e[0].ID {
		t.Fatal("a failing test is one finding however its message changes")
	}
}

func TestFindings_AbsolutePathsBecomeWorkspaceRelative(t *testing.T) {
	// A root that is absolute on this platform: "/ws" is not, on Windows, and
	// there a linter prints "C:\...\pkg\a.py:3:1: ...".
	root := filepath.Join(t.TempDir(), "ws")
	file := filepath.Join(root, "pkg", "a.py")
	fs := Findings(root, failed(Gate{ID: "lint", Kind: Lint}, "", file+":3:1: E999 SyntaxError at "+file+"\n"))
	if len(fs) != 1 || fs[0].Target != "pkg/a.py" || strings.Contains(fs[0].Signature, root) {
		t.Fatalf("finding = %+v", fs)
	}
}

func TestFindings_ADrivePathParses(t *testing.T) {
	fs := Findings("", failed(Gate{ID: "lint", Kind: Lint}, "", `C:\ws\pkg\a.py:3:1: E999 SyntaxError`+"\n"))
	// Only Windows reads the backslashes as separators, so the spelling of
	// Target is the platform's; that it parses at all is the point.
	if len(fs) != 1 || !strings.HasPrefix(fs[0].Target, "C:") || !strings.HasSuffix(fs[0].Target, "a.py") {
		t.Fatalf("finding = %+v", fs)
	}
}

func TestFindings_PassAndUnverifiedReportNothing(t *testing.T) {
	g := Gate{ID: "go:test", Kind: Test}
	if fs := Findings("/ws", Result{Gate: g, Passed: true, Output: "--- FAIL: TestNope\n"}); fs != nil {
		t.Fatalf("a pass has no findings: %+v", fs)
	}
	if fs := Findings("/ws", Result{Gate: g, ExitCode: -1, Err: errors.New("stopped")}); fs != nil {
		t.Fatalf("an unverified run is evidence of nothing: %+v", fs)
	}
}

func TestFindings_BoundedPerRun(t *testing.T) {
	var b strings.Builder
	for i := range MaxFindingsPerRun * 3 {
		b.WriteString("--- FAIL: TestN")
		b.WriteString(strings.Repeat("x", i+1))
		b.WriteString(" (0.00s)\n")
	}
	if fs := Findings("/ws", failed(Gate{ID: "go:test", Kind: Test}, "n", b.String())); len(fs) != MaxFindingsPerRun {
		t.Fatalf("findings = %d, want the bound %d", len(fs), MaxFindingsPerRun)
	}
}

func TestFindings_CanonicalizeRecordedWindowsDiagnostics(t *testing.T) {
	result := Result{ExitCode: 1, Output: "C:\\Workspace\\pkg\\a.go:9:2: undefined: Missing\r\n"}
	got := Findings(`c:\workspace`, result)
	if len(got) != 1 || got[0].Target != "pkg/a.go" {
		t.Fatalf("Windows diagnostic not workspace-relative: %+v", got)
	}
}
