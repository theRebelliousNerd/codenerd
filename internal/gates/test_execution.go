package gates

import (
	"regexp"
	"strings"

	"codenerd/internal/testfacts"
)

func (r Result) detectedGoTest() bool {
	g := r.Gate
	return g.Kind == Test && g.ID == "go:test" && g.Language == "go" && g.Source == "detected: go.mod"
}

func (r Result) goTestReport() *testfacts.Result {
	if r.Truncated || r.Unverified() || strings.Contains(r.Output, " bytes dropped] ...") {
		return nil
	}
	report, err := testfacts.Parse("", strings.NewReader(r.Output))
	if err != nil || report.Incomplete || len(report.Packages) == 0 {
		return nil
	}
	return report
}

// NoTests reports a process pass with affirmative evidence that no test
// completed normally. The process verdict itself remains a pass.
func (r Result) NoTests() bool {
	if r.Unverified() {
		return false
	}
	if r.Gate.NoTests(r.ExitCode) {
		return true
	}
	if !r.detectedGoTest() || !r.Passed || r.Truncated || strings.Contains(r.Output, " bytes dropped] ...") {
		return false
	}
	report := r.goTestReport()
	if report == nil {
		return legacyGoTestEmpty(r.Output)
	}
	for _, pkg := range report.Packages {
		if pkg.Status != testfacts.StatusNoTestFiles && pkg.Status != testfacts.StatusSkip {
			return false
		}
	}
	return true
}

var legacyGoSummary = regexp.MustCompile(`^(?:[?]|ok)[ \t]+\S+[ \t]+.*$|^\t\S+\t\tcoverage: 0\.0% of statements$`)

// Legacy receipts used Go's text summaries. An ordinary success line does not
// distinguish a skipped-only run from one that completed tests.
func legacyGoTestEmpty(output string) bool {
	found := false
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimRight(line, " \t\r")
		if strings.HasPrefix(strings.TrimSpace(line), "{") {
			return false
		}
		if !legacyGoSummary.MatchString(line) {
			continue
		}
		if !strings.HasPrefix(line, "\t") && !strings.HasSuffix(line, "[no test files]") && !strings.HasSuffix(line, "[no tests to run]") {
			return false
		}
		found = true
	}
	return found
}

// HasTestEvidence uses completed named tests for detected Go. With a named
// target it requires that exact test to pass. Declared commands keep their
// exit semantics.
func (r Result) HasTestEvidence(testName string) bool {
	if r.Unverified() {
		return false
	}
	if !r.detectedGoTest() {
		return !r.Gate.NoTests(r.ExitCode)
	}
	return r.hasGoTestEvidence(func(_ string, test *testfacts.Test) bool {
		if testName == "" {
			return test.Status == testfacts.StatusPass || test.Status == testfacts.StatusFail
		}
		return test.Name == testName && test.Status == testfacts.StatusPass
	})
}

// HasTestEvidenceForTarget binds a Go finding to both the package and its
// named test. The failing-side target and passing-side event use the same
// workspace-relative spelling so another package cannot discharge it.
func (r Result) HasTestEvidenceForTarget(root, target string) bool {
	if !r.detectedGoTest() || target == "" {
		return r.HasTestEvidence("")
	}
	locations := goStream{root: root, module: modulePath(root), node: r.Node}
	return r.hasGoTestEvidence(func(pkg string, test *testfacts.Test) bool {
		return test.Status == testfacts.StatusPass && locations.testTarget(pkg, test.Name) == target
	})
}

func (r Result) hasGoTestEvidence(match func(string, *testfacts.Test) bool) bool {
	report := r.goTestReport()
	if report == nil {
		return false
	}
	for _, pkg := range report.Packages {
		if pkg.Status != testfacts.StatusPass && pkg.Status != testfacts.StatusFail {
			continue
		}
		for _, test := range pkg.Tests {
			if match(pkg.Name, test) {
				return true
			}
		}
	}
	return false
}

// TestCoverage reads complete coverage evidence from this result. The
// detected Go command emits JSON, so accept only the package summary for
// each package known to have completed passing tests.
func (r Result) TestCoverage() (int, bool) {
	if r.Truncated || !r.Passed || r.Unverified() || r.Gate.NoTests(r.ExitCode) ||
		strings.Contains(r.Output, " bytes dropped] ...") {
		return 0, false
	}
	if !r.detectedGoTest() {
		return Coverage(r.Output)
	}
	report := r.goTestReport()
	if !report.HasPassingTest() {
		return 0, false
	}
	lowest := 10000
	for _, pkg := range report.Packages {
		passed := false
		for _, test := range pkg.Tests {
			passed = passed || test.Status == testfacts.StatusPass
		}
		if pkg.Status != testfacts.StatusPass || !passed {
			return 0, false
		}
		if len(pkg.Output) == 0 {
			return 0, false
		}
		summary := pkg.Output[len(pkg.Output)-1]
		if !strings.HasPrefix(summary, "ok  \t"+pkg.Name+"\t") {
			return 0, false
		}
		cov, ok := Coverage(summary)
		if !ok {
			return 0, false
		}
		lowest = min(lowest, cov)
	}
	return lowest, true
}
