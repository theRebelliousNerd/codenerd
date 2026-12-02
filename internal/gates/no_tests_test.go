package gates

import (
	"context"
	"strings"
	"testing"
)

// pytest exits 5 when it collects nothing. The detected gate passes that exit
// (a node without tests has not failed) but says it executed no test; a gate
// the project declared with the same ok exits keeps its declared meaning.
func TestDetectedPytestSaysExitFiveExecutedNoTest(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"pyproject.toml": "[project]\nname = \"x\"\n"})
	var pytest Gate
	for _, g := range detect(root) {
		if g.ID == "python:pytest" {
			pytest = g
		}
	}
	if pytest.ID == "" {
		t.Fatal("no python:pytest gate detected")
	}
	if !pytest.Passed(5) || !pytest.NoTests(5) {
		t.Errorf("exit 5: passed=%v no_tests=%v, want both", pytest.Passed(5), pytest.NoTests(5))
	}
	if pytest.NoTests(0) || pytest.NoTests(1) {
		t.Error("exit 0 ran tests and exit 1 failed; neither is an empty collection")
	}
	declared := Gate{OKExitCodes: []int{0, 5}}
	if !declared.Passed(5) || declared.NoTests(5) {
		t.Error("a project-declared ok exit is a pass, not an empty collection")
	}
}

func TestDetectedGoMeasuresActualExecution(t *testing.T) {
	installed(t, "go")
	root := goModule(t, map[string]string{
		"empty/empty.go":         "package empty",
		"coveronly/coveronly.go": "package coveronly; func F() int { return 1 }",
		"norun/norun_test.go":    "package norun",
		"skip/skip_test.go":      "package skip; import \"testing\"; func TestSkip(t *testing.T) { t.Skip() }",
		"pass/pass.go":           "package pass; func F() int { return 1 }",
		"pass/pass_test.go":      "package pass; import \"testing\"; func TestParent(t *testing.T) { t.Run(\"child\", func(t *testing.T) { if F() != 1 { t.Fatal(\"wrong\") } }) }",
		"fail/fail_test.go":      "package fail; import \"testing\"; func TestParent(t *testing.T) { t.Run(\"child\", func(t *testing.T) { t.Fatal(\"bad\") }) }",
		"broken/broken_test.go":  "package broken; var value = undefinedSymbol",
	})
	g := find(t, mustDetect(t, root), "go:test")
	for _, node := range []string{"empty", "coveronly", "norun", "skip"} {
		t.Run(node, func(t *testing.T) {
			res := Run(context.Background(), root, g, node)
			if !res.Passed || !res.NoTests() || res.HasTestEvidence("") {
				t.Fatalf("empty command should pass without test evidence: %+v", res)
			}
			if _, ok := res.TestCoverage(); ok {
				t.Fatal("empty command supplied coverage")
			}
		})
	}

	pass := Run(context.Background(), root, g, "pass")
	if !pass.Passed || pass.NoTests() || !pass.HasTestEvidence("") || !pass.HasTestEvidence("TestParent/child") || pass.HasTestEvidence("TestOther") {
		t.Fatalf("real passing test did not supply properly scoped evidence: %+v", pass)
	}
	if cov, ok := pass.TestCoverage(); !ok || cov != 10000 {
		t.Fatalf("coverage = %d, %v; want 10000, true", cov, ok)
	}
	truncated := pass
	truncated.Truncated = true
	if !truncated.Passed || truncated.NoTests() || truncated.HasTestEvidence("") {
		t.Fatal("truncated capture changed process verdict or asserted a test verdict")
	}
	legacy := pass
	legacy.Output = "ok  \texample.com/m/pass\t0.003s\tcoverage: 100.0% of statements\n"
	if legacy.NoTests() || legacy.HasTestEvidence("") {
		t.Fatal("ordinary legacy pass cannot show whether tests ran")
	}
	custom := legacy
	custom.Gate.Source = "nerd.md"
	if custom.NoTests() || !custom.HasTestEvidence("") {
		t.Fatal("project-declared gate did not retain its exit semantics")
	}

	fail := Run(context.Background(), root, g, "fail")
	if fail.Passed || !fail.HasTestEvidence("") || fail.HasTestEvidence("TestParent/child") {
		t.Fatalf("a failed test did not supply execution evidence alone: %+v", fail)
	}
	found := false
	for _, finding := range FindingsAll(root, fail) {
		found = found || finding.Target == "fail::TestParent/child"
	}
	if !found {
		t.Fatalf("no subtest finding in %v", FindingsAll(root, fail))
	}
	broken := Run(context.Background(), root, g, "broken")
	findings := FindingsAll(root, broken)
	if broken.Passed || broken.HasTestEvidence("") || len(findings) != 1 ||
		findings[0].Target != "broken/broken_test.go" || !strings.Contains(findings[0].Message, "undefinedSymbol") {
		t.Fatalf("compile diagnostic = %+v; result = %+v", findings, broken)
	}
}
