// Package testoutput reads a test runner's plain output into pass and fail
// counts.
//
// It is its own package because two subsystems need the same answer and had
// diverged on it. The campaign checkpoint runner counts passes and failures to
// decide whether a phase advanced; the chat model summarizes a tester shard's
// result for the next turn's context. The second had its own parser that stored
// every value as a string while its consumer asserted .(int), so a tester's
// result reached the model as "0 pass, 0 fail" -- and, because the metrics map
// was never nil, that summary REPLACED the real output rather than falling
// back to it.
//
// One parser, so a fix to how a runner is read reaches both.
package testoutput

import (
	"strconv"
	"strings"
	"time"
)

// Counts is what a runner's output says happened.
type Counts struct {
	Passed int
	Failed int
	// Parsed reports whether anything in the output was recognizable as a test
	// result. A caller that needs to fall back to showing the raw output has
	// to be able to tell "nothing ran" from "this is not a test runner's
	// output at all", and a zero/zero pair cannot say which.
	Parsed bool

	// FailedNames are the failures the runner named, in the order it reported
	// them. Go names every one; a runner that only reports "1 failed" names
	// none, so this can be shorter than Failed and callers must not use its
	// length as the failure count.
	//
	// It exists because naming the failing tests is what makes the count
	// actionable: a prompt that says three tests are failing and cannot say
	// which has told the model to go looking.
	FailedNames []string
}

// Parse counts passed and failed tests in a runner's plain output.
//
// Prefer runner-issued counts to diagnostic text. Go's per-test markers and
// its package summaries describe different units and must not be added.
func Parse(output string) Counts {
	var goTests, totals, fallback Counts
	var groupFailed bool
	for line := range strings.SplitSeq(output, "\n") {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		switch {
		case goMarker(lower, "--- pass"):
			goTests.Passed++
			goTests.Parsed = true
		case goMarker(lower, "--- fail"):
			goTests.Failed++
			goTests.Parsed = true
			if name := failedTestName(trimmed, 0); name != "" {
				goTests.FailedNames = append(goTests.FailedNames, name)
			}
		case goMarker(lower, "--- skip"):
			goTests.Parsed = true
		case (strings.HasPrefix(lower, "ok ") || strings.HasPrefix(lower, "ok\t")) && strings.HasSuffix(lower, "[no tests to run]"),
			(strings.HasPrefix(lower, "? ") || strings.HasPrefix(lower, "?\t")) && strings.HasSuffix(lower, "[no test files]"):
			fallback.Parsed = true
		case goPackagePass(lower):
			// The package succeeded. A non-verbose "ok" reports no count
			// of individual tests, so callers can show the original output.
			continue
		case strings.HasPrefix(trimmed, "FAIL\t"):
			groupFailed = true
		case strings.HasPrefix(lower, "test suites:"):
			// A suite setup failure can leave no individual test failure.
			n, _ := numericSummary(strings.TrimPrefix(lower, "test suites:"))
			groupFailed = groupFailed || n.Failed > 0
			fallback.Parsed = true
		default:
			if n, ok := numericSummary(lower); ok {
				totals.Passed += n.Passed
				totals.Failed += n.Failed
				totals.Parsed = true
			} else if genericFailureLine(lower) {
				fallback.Failed++
				fallback.Parsed = true
			} else if genericPassLine(lower) {
				fallback.Passed++
				fallback.Parsed = true
			}
		}
	}
	result := fallback
	if totals.Parsed {
		result = totals
	}
	if goTests.Parsed {
		// The generic fallback may repeat Go markers or quote diagnostics.
		// Explicit numeric runner totals can also come from a second suite.
		result = goTests
		result.Failed = max(result.Failed, totals.Failed)
		result.Passed = max(result.Passed, totals.Passed)
	}
	if groupFailed && result.Failed == 0 {
		result.Failed, result.Parsed = 1, true
	}
	return result
}

func goPackagePass(line string) bool {
	if !strings.HasPrefix(line, "ok ") && !strings.HasPrefix(line, "ok\t") {
		return false
	}
	fields := strings.Fields(line)
	if len(fields) != 3 {
		return false
	}
	if fields[2] == "(cached)" {
		return true
	}
	_, err := time.ParseDuration(fields[2])
	return err == nil
}

func goMarker(line, mark string) bool {
	rest, ok := strings.CutPrefix(line, mark)
	return ok && (rest == "" || rest[0] == ':' || rest[0] == ' ' || rest[0] == '\t')
}

// numericSummary accepts complete count lists from pytest, Jest and Mocha.
// A leading number in a test name or diagnostic sentence is not a summary.
func numericSummary(line string) (Counts, bool) {
	line = strings.TrimSpace(strings.Trim(line, "="))
	line = strings.TrimSpace(strings.TrimPrefix(line, "tests:"))
	if line == "" || line[0] < '0' || line[0] > '9' {
		return Counts{}, false
	}
	if counts, duration, ok := strings.Cut(line, " in "); ok {
		if _, err := time.ParseDuration(duration); err != nil {
			return Counts{}, false
		}
		line = counts
	} else if counts, duration, ok := strings.Cut(line, " ("); ok && strings.HasSuffix(duration, ")") {
		if _, err := time.ParseDuration(strings.TrimSuffix(duration, ")")); err != nil {
			return Counts{}, false
		}
		line = counts
	}
	var c Counts
	for field := range strings.SplitSeq(line, ",") {
		parts := strings.Fields(field)
		if len(parts) == 3 && (parts[1] == "test" || parts[1] == "tests") {
			parts = []string{parts[0], parts[2]}
		}
		if len(parts) != 2 {
			return Counts{}, false
		}
		n, err := strconv.Atoi(parts[0])
		if err != nil || n < 0 {
			return Counts{}, false
		}
		switch parts[1] {
		case "passed", "passing":
			c.Passed += n
			c.Parsed = true
		case "failed", "failing", "error", "errors":
			c.Failed += n
			c.Parsed = true
		case "skipped", "pending", "todo", "deselected", "xfailed", "xpassed", "rerun", "reruns":
			c.Parsed = true
		case "total", "warning", "warnings":
			// Descriptive fields that accompany the test counts.
		default:
			return Counts{}, false
		}
	}
	return c, c.Parsed
}

// failedTestName pulls the test name out of a Go failure marker.
//
// It works on the original line rather than the lowercased copy the matching
// uses, because the name is the payload and "testfailedlogin" is not a name
// anyone can run. The offset of the marker is passed in so the two views of
// the line cannot drift apart.
//
// Returns "" for anything it cannot read confidently. A wrong name is worse
// than no name: it sends the model to a test that is not failing.
func failedTestName(line string, markerAt int) string {
	if markerAt < 0 || markerAt+len("--- fail") > len(line) {
		return ""
	}
	// The marker must end at a boundary (":", whitespace, or end of line).
	// Without this, "--- FAILED" would yield "ED: ..." as a test name.
	if after := markerAt + len("--- fail"); after < len(line) {
		c := line[after]
		if c != ':' && c != ' ' && c != '\t' {
			return ""
		}
	}
	rest := strings.TrimSpace(line[markerAt+len("--- fail"):])
	rest = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
	// Go appends a duration, "TestName (0.00s)". Subtest names keep their
	// slashes: TestParse/empty_input is the name you rerun with -run.
	if idx := strings.Index(rest, " ("); idx >= 0 {
		rest = rest[:idx]
	}
	return strings.TrimSpace(rest)
}

// ParseOptimistic is Parse with the legacy convention that
// unreadable output counts as a single pass.
//
// Preserved deliberately and kept separate: a runner this package cannot read
// should not manufacture a failure that fails a campaign phase. But a caller
// rendering a summary wants to know it read nothing, so it can show the real
// output instead of an invented "1 pass" -- which is why Parse reports Parsed
// and this wrapper is opt-in rather than the default.
func ParseOptimistic(output string) (passed, failed int) {
	c := Parse(output)
	if !c.Parsed || (c.Passed == 0 && c.Failed == 0) {
		return 1, 0
	}
	return c.Passed, c.Failed
}

// A fallback result word must introduce a status line. Words in prose such
// as "no tests passed" do not witness a passing test.
func startsStatus(line, status string) bool {
	return status != "" && strings.HasPrefix(line, status) && (len(line) == len(status) || !isWordChar(line[len(status)]))
}

func genericPassLine(lower string) bool {
	if startsStatus(lower, "ok") || strings.HasSuffix(lower, " ... ok") {
		return true
	}
	if lower == "" || lower[0] < '0' || lower[0] > '9' {
		return false
	}
	counts, _ := numericSummary(lower)
	return counts.Passed > 0
}

func genericFailureLine(lower string) bool {
	if startsStatus(strings.TrimPrefix(lower, "--- "), "failed") || startsStatus(lower, "failing") || startsStatus(lower, "error") || startsStatus(lower, "errors") || lower == "an error occurred" {
		return true
	}
	if lower == "" || lower[0] < '0' || lower[0] > '9' {
		return false
	}
	counts, _ := numericSummary(lower)
	return counts.Failed > 0
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isWordChar(b byte) bool {
	return isASCIILetter(b) || (b >= '0' && b <= '9') || b == '_'
}
