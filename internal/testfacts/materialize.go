package testfacts

import (
	"maps"
	"slices"
	"strings"
)

// result materializes the accumulated events into a deterministic Result.
func (a *accumulator) result(withRepeats bool) *Result {
	res := &Result{Raw: append([]string(nil), a.raw...), Incomplete: a.incomplete}
	buildLines := make(map[string][]string, len(a.buildOut))
	// Sort the import paths once: an ordinary path and its test variant
	// must merge in a deterministic order.
	for _, ip := range slices.Sorted(maps.Keys(a.buildOut)) {
		pkgName := stripVariant(ip)
		lines := splitLines(a.buildOut[ip].String())
		buildLines[pkgName] = append(buildLines[pkgName], lines...)
		res.BuildFailures = append(res.BuildFailures, parseBuildLines(a.loc, pkgName, lines)...)
	}
	failedPkgs := make(map[string]bool, len(a.buildFailed))
	for ip, failed := range a.buildFailed {
		if failed {
			failedPkgs[stripVariant(ip)] = true
		}
	}
	for name, pa := range a.pkgs {
		p := &Package{Name: name, Status: pa.status, Elapsed: pa.elapsed}
		p.Output = append(p.Output, buildLines[name]...)
		p.Output = append(p.Output, splitLines(pa.out.String())...)
		for tname, ta := range pa.tests {
			t := &Test{Name: tname, Status: ta.status, Elapsed: ta.elapsed, Output: splitLines(ta.out.String())}
			if ta.pending && t.Status != StatusFail {
				t.Status, t.Elapsed = StatusUnknown, 0
			}
			if len(ta.failureRanges) == 1 && ta.failureRanges[0] == [2]int{0, ta.out.Len()} {
				t.failureOutput = t.Output
			} else if len(ta.failureRanges) > 0 {
				t.failureOutput = []string{}
				for _, span := range ta.failureRanges {
					t.failureOutput = append(t.failureOutput, splitLines(ta.out.String()[span[0]:span[1]])...)
				}
			}
			p.Tests = append(p.Tests, t)
		}
		p.Status = finalPkgStatus(pa, p, failedPkgs[name])
		slices.SortFunc(p.Tests, func(x, y *Test) int { return strings.Compare(x.Name, y.Name) })
		res.Packages = append(res.Packages, p)
	}
	// A failed dependency can have build events without a test-package
	// event. It still belongs in the result and contributes a red verdict.
	for name := range failedPkgs {
		if _, ok := a.pkgs[name]; !ok {
			res.Packages = append(res.Packages, &Package{
				Name: name, Status: StatusBuildFailed, Output: buildLines[name],
			})
		}
	}
	slices.SortFunc(res.Packages, func(x, y *Package) int { return strings.Compare(x.Name, y.Name) })
	res.Failures = extractFailures(a.loc, res.Packages)
	if withRepeats {
		res.Repeats = countRepeats(res.Packages, res.Raw)
	}
	res.Status = overallStatus(res.Packages)
	if res.Incomplete && severity(res.Status) < severity(StatusUnknown) {
		res.Status = StatusUnknown
	}
	return res
}

// combineReports joins observations only after each invocation has resolved
// its own verdicts. A later run of a package cannot finish an earlier run.
func combineReports(reports []*Result) *Result {
	res := &Result{Status: StatusNoTestFiles}
	packages := make(map[string]*Package)
	testsByPackage := make(map[string]map[string]*Test)
	for _, report := range reports {
		res.Incomplete = res.Incomplete || report.Incomplete || report.Status == StatusUnknown
		if severity(report.Status) > severity(res.Status) {
			res.Status = report.Status
		}
		res.Raw = append(res.Raw, report.Raw...)
		res.Failures = append(res.Failures, report.Failures...)
		res.BuildFailures = append(res.BuildFailures, report.BuildFailures...)
		for _, p := range report.Packages {
			if prev := packages[p.Name]; prev != nil {
				tests := testsByPackage[p.Name]
				if tests == nil {
					tests = make(map[string]*Test, len(prev.Tests)+len(p.Tests))
					for _, t := range prev.Tests {
						tests[t.Name] = t
					}
					testsByPackage[p.Name] = tests
				}
				mergePackage(prev, p, tests)
				continue
			}
			packages[p.Name] = p
			res.Packages = append(res.Packages, p)
		}
	}
	slices.SortFunc(res.Packages, func(x, y *Package) int { return strings.Compare(x.Name, y.Name) })
	for name := range testsByPackage {
		p := packages[name]
		slices.SortFunc(p.Tests, func(x, y *Test) int { return strings.Compare(x.Name, y.Name) })
	}
	slices.SortStableFunc(res.Failures, func(x, y Failure) int {
		if c := strings.Compare(x.Package, y.Package); c != 0 {
			return c
		}
		return strings.Compare(x.Test, y.Test)
	})
	res.Failures = dedupeFailures(res.Failures)
	slices.SortStableFunc(res.BuildFailures, func(x, y BuildFailure) int { return strings.Compare(x.Package, y.Package) })
	res.Repeats = countRepeats(res.Packages, res.Raw)
	return res
}

func mergePackage(dst, other *Package, tests map[string]*Test) {
	if severity(other.Status) > severity(dst.Status) {
		dst.Status, dst.Elapsed = other.Status, other.Elapsed
	}
	dst.Output = append(dst.Output, other.Output...)
	for _, t := range other.Tests {
		prev := tests[t.Name]
		if prev == nil {
			tests[t.Name] = t
			dst.Tests = append(dst.Tests, t)
			continue
		}
		if severity(t.Status) > severity(prev.Status) {
			prev.Status, prev.Elapsed = t.Status, t.Elapsed
		}
		prev.Output = append(prev.Output, t.Output...)
	}
}

func finalPkgStatus(pa *pkgAcc, p *Package, failedBuild bool) Status {
	if pa.failedBld || failedBuild {
		return StatusBuildFailed
	}
	if pa.status == StatusSkip {
		for _, line := range p.Output {
			if strings.Contains(line, noTestFilesMarker) {
				return StatusNoTestFiles
			}
		}
	}
	if pa.status != StatusPass {
		return pa.status
	}
	var passed, skipped, unfinished bool
	for _, t := range p.Tests {
		switch t.Status {
		case StatusFail:
			return StatusFail
		case StatusPass:
			passed = true
		case StatusSkip:
			skipped = true
		case StatusUnknown:
			unfinished = true
		}
	}
	if unfinished {
		return StatusUnknown
	}
	if !passed {
		if skipped {
			return StatusSkip
		}
		for _, line := range splitLines(pa.out.String()) {
			field, tail, _ := strings.Cut(line, "\t")
			name, report, _ := strings.Cut(tail, "\t")
			// cmd/go can generate a profile from compiler coverage
			// metadata even when it never started a test binary.
			if field == "" && name == pa.name && strings.TrimSpace(report) == "coverage: 0.0% of statements" {
				return StatusNoTestFiles
			}
			if strings.TrimSpace(field) == "ok" && name == pa.name && strings.HasSuffix(strings.TrimSpace(report), "[no tests to run]") {
				return StatusSkip
			}
		}
	}
	return StatusPass
}

// severity orders verdicts for the overall status; higher wins.
func severity(s Status) int {
	switch s {
	case StatusBuildFailed:
		return 5
	case StatusFail:
		return 4
	case StatusUnknown:
		return 3
	case StatusPass:
		return 2
	case StatusSkip:
		return 1
	case StatusNoTestFiles:
		return 0
	}
	return 3
}

// overallStatus folds package verdicts; a stream with no packages at all
// (all non-JSON input) degrades to unknown rather than failing.
func overallStatus(pkgs []*Package) Status {
	if len(pkgs) == 0 {
		return StatusUnknown
	}
	best := StatusNoTestFiles
	bestSev := -1
	for _, p := range pkgs {
		if s := severity(p.Status); s > bestSev {
			best, bestSev = p.Status, s
		}
	}
	return best
}
