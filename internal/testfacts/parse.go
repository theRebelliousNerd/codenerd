package testfacts

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

// Parse reads a `go test -json` stream that the go command produced with
// dir as its working directory. dir is the workspace root the command ran
// in: failure files are canonicalised against it, so a basename, a
// `./` diagnostic, and an absolute frame for one file become one
// workspace-relative path. A file outside dir keeps its absolute slash
// form. An empty dir leaves relative paths cleaned but unanchored.
//
// Output chunks are accumulated per test, package, and build target and
// split into lines only after the whole stream is read, because one
// Output field can end mid-line. The only error Parse returns is a read
// failure, with whatever was parsed so far alongside it; unparseable
// content degrades to Raw, never to an error that loses it.
func Parse(dir string, r io.Reader) (*Result, error) {
	return ParseStreams(dir, r)
}

// ParseStreams joins independent command reports without joining their byte
// framing. A combined report is incomplete if any command produced no
// terminal package or build event or encountered a read failure. A failed
// reader does not discard observations from the other commands.
func ParseStreams(dir string, readers ...io.Reader) (*Result, error) {
	if len(readers) <= 1 {
		a := newAccumulator(dir)
		if len(readers) == 0 {
			return a.result(true), nil
		}
		err := a.read(readers[0])
		a.incomplete = err != nil || a.incomplete
		return a.result(true), err
	}
	results := make([]*Result, 0, len(readers))
	var readErrors []error
	for _, r := range readers {
		a := newAccumulator(dir)
		err := a.read(r)
		a.incomplete = a.incomplete || err != nil || a.terminals == 0
		results = append(results, a.result(false))
		if err != nil {
			readErrors = append(readErrors, err)
		}
	}
	return combineReports(results), errors.Join(readErrors...)
}

func (a *accumulator) read(r io.Reader) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			a.addLine(strings.TrimSuffix(line, "\n"))
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// pkgAcc gathers one package's events; testAcc gathers one test's.
type testAcc struct {
	status        Status
	elapsed       float64
	out           strings.Builder
	runOffset     int
	pending       bool
	failureRanges [][2]int
}

type pkgAcc struct {
	name      string
	status    Status
	elapsed   float64
	failedBld bool
	started   bool
	tests     map[string]*testAcc
	out       strings.Builder
}

type accumulator struct {
	loc         locator
	pkgs        map[string]*pkgAcc
	buildOut    map[string]*strings.Builder
	buildFailed map[string]bool
	raw         []string
	incomplete  bool
	terminals   int
}

func newAccumulator(dir string) *accumulator {
	return &accumulator{
		loc:         newLocator(dir),
		pkgs:        make(map[string]*pkgAcc),
		buildOut:    make(map[string]*strings.Builder),
		buildFailed: make(map[string]bool),
	}
}

func (a *accumulator) pkg(name string) *pkgAcc {
	p, ok := a.pkgs[name]
	if !ok {
		p = &pkgAcc{name: name, status: StatusUnknown, tests: make(map[string]*testAcc)}
		a.pkgs[name] = p
	}
	return p
}

func (a *accumulator) test(pkgName, testName string) *testAcc {
	p := a.pkg(pkgName)
	t, ok := p.tests[testName]
	if !ok {
		t = &testAcc{status: StatusUnknown}
		p.tests[testName] = t
	}
	return t
}

// addLine routes one stream line to its accumulator.
func (a *accumulator) addLine(line string) {
	ev, ok := decodeLine(line)
	if !ok {
		a.incomplete = a.incomplete || looksLikeTestEvent(line)
		a.raw = append(a.raw, strings.TrimSuffix(line, "\r"))
		return
	}
	if ev.Package == "" && ev.Test != "" || (ev.Action == actionBuildOut || ev.Action == actionBuildFail) && ev.ImportPath == "" {
		a.incomplete = true
		a.raw = append(a.raw, strings.TrimSuffix(line, "\r"))
		return
	}
	switch ev.Action {
	case actionBuildOut:
		if _, found := a.buildOut[ev.ImportPath]; !found {
			a.buildOut[ev.ImportPath] = &strings.Builder{}
		}
		a.buildOut[ev.ImportPath].WriteString(ev.Output)
	case actionBuildFail:
		a.buildFailed[ev.ImportPath] = true
		a.terminals++
	case actionOutput:
		a.addOutput(ev)
	case actionRun, actionPause, actionCont:
		if ev.Test != "" {
			t := a.test(ev.Package, ev.Test)
			if ev.Action == actionRun {
				t.runOffset, t.pending = t.out.Len(), true
			}
		} else if ev.Package != "" {
			a.pkg(ev.Package)
		} else {
			a.incomplete = true
			a.raw = append(a.raw, line)
		}
	case actionPass, actionBench, actionFail, actionSkip:
		if ev.Package != "" {
			a.addVerdict(ev)
		} else {
			a.incomplete = true
			a.raw = append(a.raw, strings.TrimSuffix(line, "\r"))
		}
	case actionStart:
		if ev.Package != "" {
			p := a.pkg(ev.Package)
			// One Go invocation starts each test package once. A repeated
			// start is a concatenated report with a missing run boundary.
			if p.started {
				a.incomplete = true
			}
			p.started = true
			p.status, p.elapsed = StatusUnknown, 0
		} else {
			a.incomplete = true
			a.raw = append(a.raw, strings.TrimSuffix(line, "\r"))
		}
	default:
		// Unknown or empty action: keep any output it carries, using
		// the same routing as output so future actions degrade
		// gracefully instead of dropping bytes.
		if ev.Output != "" {
			a.addOutput(ev)
		}
	}
}

// addOutput routes an output-carrying event to its test, package, or Raw
// when it names neither (JSON output with no home is still output).
func (a *accumulator) addOutput(ev testEvent) {
	switch {
	case ev.Test != "":
		a.test(ev.Package, ev.Test).out.WriteString(ev.Output)
	case ev.Package != "":
		a.pkg(ev.Package).out.WriteString(ev.Output)
	default:
		a.raw = append(a.raw, splitLines(ev.Output)...)
	}
}

// addVerdict records one attempt's verdict. Repeated executions within one
// invocation retain the strongest observed result, including an earlier
// failure followed by a pass. Only failed attempts supply failure output.
func (a *accumulator) addVerdict(ev testEvent) {
	st := Status(ev.Action)
	if ev.Action == actionBench {
		st = StatusPass
	}
	if ev.Test != "" {
		t := a.test(ev.Package, ev.Test)
		t.pending = false
		if t.status == StatusUnknown || severity(st) > severity(t.status) {
			t.status, t.elapsed = st, ev.Elapsed
		}
		if st == StatusFail {
			t.failureRanges = append(t.failureRanges, [2]int{t.runOffset, t.out.Len()})
		}
		return
	}
	p := a.pkg(ev.Package)
	a.terminals++
	p.status, p.elapsed = st, ev.Elapsed
	if ev.Action == actionFail && ev.FailedBuild != "" {
		p.failedBld = true
	}
}

// stripVariant maps a build ImportPath to its package: the test binary
// builds report as "pkg [pkg.test]" (observed 2026-09-28 on Go 1.26.4),
// while plain builds report the bare path.
func stripVariant(importPath string) string {
	if i := strings.Index(importPath, " ["); i >= 0 {
		return importPath[:i]
	}
	return importPath
}
