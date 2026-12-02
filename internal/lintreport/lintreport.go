// Package lintreport reads Go static gates' machine-readable reports -- go vet
// -json, staticcheck -f json, golangci-lint's JSON report, and the compiler's
// positioned diagnostics -- into typed findings. The model's run_lint tool
// (internal/tools/shell) and the error-free gate measurement (internal/gates)
// read them with the same code, so a finding the model sees is the finding the
// gate counts.
package lintreport

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Finding is one diagnostic a static gate reported, read from the gate's
// own machine-readable output (go vet -json, staticcheck -f json,
// golangci-lint's JSON report) rather than scraped from its text.
//
// File is workspace-relative with forward slashes when the gate named a file
// inside the working directory, and as reported otherwise. Check is the
// analyzer, check code or linter that reported it: "printf", "SA5009",
// "errcheck". A package that does not compile is reported as findings whose
// Check is "compile", one per position the compiler named.
type Finding struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Check   string `json:"check"`
	Message string `json:"message"`
}

// CompileCheck is the Check of a finding that is a compile error, not an
// analyzer's diagnostic: the gate could not analyse the package at all.
const CompileCheck = "compile"

// positionedLine is a compiler diagnostic: path:line:col: message, with an
// optional tool prefix ("vet: ", go vet on a type error).
var positionedLine = regexp.MustCompile(`^(?:vet(?:\.exe)?:\s+)?(?:\./)?((?:[A-Za-z]:)?[^\s:]+\.go):(\d+):(\d+):\s+(.+)$`)

// CompileFindings reads the positioned lines of text as compile findings.
func CompileFindings(text, dir string) []Finding {
	var out []Finding
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		m := positionedLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		ln, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		out = append(out, Finding{File: Path(m[1], dir), Line: ln, Column: col, Check: CompileCheck, Message: strings.TrimSpace(m[4])})
	}
	Sort(out)
	return out
}

// Path reports path relative to dir with forward slashes when it lies
// inside dir; anything else is returned as the gate wrote it.
func Path(path, dir string) string {
	if path == "" {
		return ""
	}
	if dir == "" {
		return filepath.ToSlash(path)
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(dir, abs)
	}
	rel, err := filepath.Rel(dir, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(rel)
}

// splitPosition parses "file:line:col" from the right, so a Windows drive's
// colon stays in the file.
func splitPosition(posn string) (file string, line, col int) {
	rest := strings.TrimSpace(posn)
	if i := strings.LastIndex(rest, ":"); i > 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(rest[i+1:])); err == nil && n >= 0 {
			col, rest = n, strings.TrimSpace(rest[:i])
		}
	}
	if i := strings.LastIndex(rest, ":"); i > 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(rest[i+1:])); err == nil && n >= 0 {
			line, rest = n, strings.TrimSpace(rest[:i])
		}
	}
	return rest, line, col
}

// VetFindings reads `go vet -json` output: one JSON object per package,
// {"pkg": {"analyzer": [{"posn": "file:line:col", "message": ...}]}}, with
// "# pkg" header lines between them on some Go versions. A package that does
// not type-check is reported as text ("vet: ./a.go:3:23: undefined: x"),
// which becomes compile findings. rest is the output that was neither.
func VetFindings(output, dir string) (findings []Finding, rest string, err error) {
	output = strings.TrimPrefix(output, "\ufeff")
	var textPart strings.Builder
	s := output
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if s == "" {
			break
		}
		if s[0] != '{' {
			line, after, _ := strings.Cut(s, "\n")
			trimmed := strings.TrimSpace(line)
			if trimmed == "null" || strings.HasPrefix(trimmed, "[") && json.Valid([]byte(trimmed)) {
				return nil, output, fmt.Errorf("go vet -json report is not an object")
			}
			if line = strings.TrimRight(line, "\r"); !strings.HasPrefix(line, "# ") {
				textPart.WriteString(line)
				textPart.WriteByte('\n')
			}
			s = after
			continue
		}
		// One package's object; the decoder reports how far it read, so a
		// brace inside a message cannot end the object early.
		dec := json.NewDecoder(strings.NewReader(s))
		var pkgs map[string]map[string][]struct {
			Posn    string `json:"posn"`
			Message string `json:"message"`
		}
		if derr := dec.Decode(&pkgs); derr != nil {
			return nil, output, fmt.Errorf("go vet -json output is not JSON: %w", derr)
		}
		s = s[dec.InputOffset():]
		for _, analyzers := range pkgs {
			if analyzers == nil {
				return nil, output, fmt.Errorf("go vet -json report is missing an analyzer object")
			}
			for analyzer, diags := range analyzers {
				for _, d := range diags {
					if strings.TrimSpace(analyzer) == "" || strings.TrimSpace(d.Message) == "" {
						return nil, output, fmt.Errorf("go vet -json report contains an incomplete diagnostic")
					}
					file, line, col := splitPosition(d.Posn)
					findings = append(findings, Finding{File: Path(file, dir), Line: line, Column: col, Check: analyzer, Message: d.Message})
				}
			}
		}
	}
	text := textPart.String()
	compile := CompileFindings(text, dir)
	findings = append(findings, compile...)
	if len(compile) > 0 {
		var kept []string
		for line := range strings.SplitSeq(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if positionedLine.FindStringSubmatch(trimmed) == nil {
				kept = append(kept, trimmed)
			}
		}
		text = strings.Join(kept, "\n")
	}
	Sort(findings)
	return findings, strings.TrimSpace(text), nil
}

// StaticcheckFindings reads `staticcheck -f json`: one object per line,
// {"code", "location": {"file", "line", "column"}, "message"}. A package
// that does not compile is code "compile" with the compiler's text as its
// message, whose positioned lines become compile findings.
func StaticcheckFindings(stdout, dir string) ([]Finding, error) {
	stdout = strings.TrimPrefix(stdout, "\ufeff")
	var findings []Finding
	for raw := range strings.SplitSeq(stdout, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		var d struct {
			Code     string `json:"code"`
			Location struct {
				File   string `json:"file"`
				Line   int    `json:"line"`
				Column int    `json:"column"`
			} `json:"location"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal([]byte(line), &d); err != nil {
			return nil, fmt.Errorf("staticcheck -f json output is not JSON: %w", err)
		}
		if strings.TrimSpace(d.Code) == "" || strings.TrimSpace(d.Message) == "" {
			return nil, fmt.Errorf("staticcheck -f json report contains an incomplete diagnostic")
		}
		if d.Code == CompileCheck {
			if compile := CompileFindings(d.Message, dir); len(compile) > 0 {
				findings = append(findings, compile...)
				continue
			}
		}
		findings = append(findings, Finding{
			File: Path(d.Location.File, dir), Line: d.Location.Line, Column: d.Location.Column,
			Check: d.Code, Message: d.Message,
		})
	}
	Sort(findings)
	return findings, nil
}

// GolangciFindings reads golangci-lint v2's JSON report (--output.json.path
// stdout): {"Issues": [{"FromLinter", "Text", "Pos": {"Filename", "Line",
// "Column"}}]}. A typecheck issue carries the compiler's text, whose
// positioned lines become compile findings. rest is anything printed after
// the report (a text summary), returned whole.
func GolangciFindings(stdout, dir string) (findings []Finding, rest string, err error) {
	var issues []struct {
		FromLinter string `json:"FromLinter"`
		Text       string `json:"Text"`
		Pos        struct {
			Filename string `json:"Filename"`
			Line     int    `json:"Line"`
			Column   int    `json:"Column"`
		} `json:"Pos"`
	}
	trimmed := strings.TrimSpace(strings.TrimPrefix(stdout, "\ufeff"))
	dec := json.NewDecoder(strings.NewReader(trimmed))
	first, err := dec.Token()
	if err != nil {
		return nil, "", fmt.Errorf("golangci-lint JSON report is not JSON: %w", err)
	}
	if first != json.Delim('{') {
		return nil, "", fmt.Errorf("golangci-lint JSON report is not an object")
	}
	var hasIssues bool
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, "", fmt.Errorf("golangci-lint JSON report key: %w", err)
		}
		if !strings.EqualFold(key.(string), "Issues") {
			var metadata json.RawMessage
			if err := dec.Decode(&metadata); err != nil {
				return nil, "", fmt.Errorf("golangci-lint JSON report metadata: %w", err)
			}
			continue
		}
		if hasIssues {
			return nil, "", fmt.Errorf("golangci-lint JSON report repeats Issues")
		}
		if err := dec.Decode(&issues); err != nil {
			return nil, "", fmt.Errorf("golangci-lint Issues is not a list: %w", err)
		}
		hasIssues = true
	}
	if _, err := dec.Token(); err != nil {
		return nil, "", fmt.Errorf("golangci-lint JSON report end: %w", err)
	}
	if !hasIssues {
		return nil, "", fmt.Errorf("golangci-lint JSON report lacks Issues")
	}
	rest = strings.TrimSpace(trimmed[dec.InputOffset():])
	if strings.HasPrefix(rest, "{") || strings.HasPrefix(rest, "[") {
		return nil, "", fmt.Errorf("golangci-lint JSON report has unexpected content after Issues")
	}
	for _, issue := range issues {
		if strings.TrimSpace(issue.FromLinter) == "" || strings.TrimSpace(issue.Text) == "" {
			return nil, "", fmt.Errorf("golangci-lint JSON report contains an incomplete issue")
		}
		if issue.FromLinter == "typecheck" {
			if compile := CompileFindings(issue.Text, dir); len(compile) > 0 {
				findings = append(findings, compile...)
				continue
			}
		}
		findings = append(findings, Finding{
			File: Path(issue.Pos.Filename, dir), Line: issue.Pos.Line, Column: issue.Pos.Column,
			Check: issue.FromLinter, Message: issue.Text,
		})
	}
	Sort(findings)
	return findings, rest, nil
}

func Sort(f []Finding) {
	if len(f) < 2 {
		return
	}
	sort.SliceStable(f, func(i, j int) bool {
		a, b := f[i], f[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.Check < b.Check
	})
}
