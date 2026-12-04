package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"codenerd/internal/build"
	"codenerd/internal/logging"
	"codenerd/internal/processutil"
	"codenerd/internal/types"
	"codenerd/internal/world/lsp"
)

// Static analysis via gopls, used to ground the adversarial reviewer.
//
// The build gate reports what the compiler rejects. That is a narrow set: Go's
// compiler is deliberately silent about correct-but-wrong code. gopls reports a
// different class — inefficient constructions, shadowed errors, unused results,
// suspicious conversions — none of which fail a build and several of which are
// real defects.
//
// Measured on this repo (2026-08-08, gopls v0.22.0, cold): `gopls check` on one
// file took 5.9s and reported a genuine finding in code codeNERD had just
// written and that had already passed both the build and test gates —
// "Inefficient string concatenation in call to WriteString" at critic.go:85.
//
// These diagnostics are handed to the critic rather than raised as their own
// round. Two reasons. A fourth full round per write turn is a real cost for a
// signal that is often stylistic. And an LLM reviewer given concrete tool
// output reviews better than one given only source: it has something to check
// against, which is precisely the grounding that makes the difference between
// review and opinion.

// diagnosticTimeoutKey carries session.lsp_timeout for one diagnostic request.
type diagnosticTimeoutKey struct{}

// withDiagnosticTimeout attaches the bound for one language-server request.
// A non-positive duration takes the session section's default.
func withDiagnosticTimeout(ctx context.Context, d time.Duration) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if d <= 0 {
		d = defaultSessionPolicy.LSPTimeout
	}
	return context.WithValue(ctx, diagnosticTimeoutKey{}, d)
}

// diagnosticTimeout is the bound on one language-server request. A context
// that does not carry one — a test that calls the diagnostic functions
// directly — uses the session section's default.
func diagnosticTimeout(ctx context.Context) time.Duration {
	if ctx != nil {
		if d, ok := ctx.Value(diagnosticTimeoutKey{}).(time.Duration); ok && d > 0 {
			return d
		}
	}
	return defaultSessionPolicy.LSPTimeout
}

// diagnosticTimeout reads session.lsp_timeout off the executor. Zero takes
// the section's default.
func (e *Executor) diagnosticTimeout() time.Duration {
	if e == nil {
		return defaultSessionPolicy.LSPTimeout
	}
	if d := e.configSnapshot().LSPTimeout; d > 0 {
		return d
	}
	return defaultSessionPolicy.LSPTimeout
}

// lookPath is exec.LookPath; tests substitute a binary that is not installed.
var lookPath = exec.LookPath

// runGoplsCheck is the gopls runner the diagnostics pass calls. Tests that
// fake gopls output substitute it; tests of the process itself call
// goplsCheckProcess, which a parallel test's substitution cannot reach.
var runGoplsCheck = goplsCheckProcess

// goplsCheckProcess runs `gopls check` on files, killing the whole process tree on
// cancel (processutil.CombinedOutput).
func goplsCheckProcess(ctx context.Context, bin, workspace string, files []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, append([]string{"check"}, files...)...)
	cmd.Dir = workspace
	cmd.Env = build.GetBuildEnv(nil, workspace)
	return processutil.CombinedOutputContext(ctx, cmd)
}

// goDiagnosticFiles is every Go file the turn wrote. Diagnostics are what the
// reviewer fixes, so a cap that hides file 9+ hides the defect. The turn's
// own write set is the bound; there is no second one.
func goDiagnosticFiles(paths []string) []string {
	var files []string
	for _, p := range paths {
		t := strings.TrimSpace(p)
		if strings.HasSuffix(strings.ToLower(t), ".go") {
			files = append(files, NormalizeCoverPath(t))
		}
	}
	return files
}

// goplsDiagnostics runs `gopls check` on the turn's written Go files and
// returns its findings as text, or "" when there is nothing to report.
//
// Absent gopls is not an error and not a finding — it is silence. This is an
// optional grounding signal, and a machine without gopls installed must behave
// exactly as it did before this existed. A request that does not finish names
// every file it was given: silence would read as a clean report.
func goplsDiagnostics(ctx context.Context, workspace string, writtenPaths []string) string {
	if strings.TrimSpace(workspace) == "" {
		return ""
	}
	files := goDiagnosticFiles(writtenPaths)
	if len(files) == 0 {
		return ""
	}
	if diagnosticOwnerStopped(ctx) {
		return filesNotDiagnosed(files, "gopls canceled before dispatch")
	}
	bin, err := lookPath("gopls")
	if err != nil {
		logging.SessionDebug("gopls not on PATH; skipping static diagnostics")
		return ""
	}
	return goplsCheck(ctx, bin, workspace, files)
}

func goplsCheck(ctx context.Context, bin, workspace string, files []string) string {
	timeout := diagnosticTimeout(ctx)
	runCtx, cancel := diagnosticRequestContext(ctx)
	defer cancel()
	if runCtx.Err() != nil || diagnosticOwnerStopped(ctx) {
		return filesNotDiagnosed(files, "gopls canceled before dispatch")
	}

	out, err := runGoplsCheck(runCtx, bin, workspace, files)
	text := keepDiagnosticLines(string(out))
	if runCtx.Err() != nil {
		why := diagnosticIncompleteReason(runCtx, "gopls", timeout)
		logging.Get(logging.CategorySession).Warn("%s for %s", why, strings.Join(files, ", "))
		return joinDiagnosticNotice(text, filesNotDiagnosed(files, why))
	}
	// `gopls check` exits non-zero when it has findings, so a non-nil err with
	// output is the normal reporting path, not a failure.
	if text == "" {
		if err != nil {
			logging.SessionDebug("gopls check failed with no usable output (%v); continuing", err)
		}
		return ""
	}
	return text
}

// filesNotDiagnosed names files a diagnostic request did not finish. The
// reviewer would otherwise treat the omission as a clean report.
func filesNotDiagnosed(files []string, why string) string {
	if len(files) == 0 {
		return ""
	}
	return types.DroppedNotice(len(files), len(files),
		fmt.Sprintf("files not diagnosed (%s): %s", why, strings.Join(files, ", ")), "")
}

func joinDiagnosticNotice(text, notice string) string {
	if notice == "" {
		return text
	}
	if text == "" {
		return notice
	}
	return text + "\n" + notice
}

// diagnosticLineRe matches a real gopls diagnostic: a path, a line, a column,
// and a message. Everything gopls says about itself looks different.
var diagnosticLineRe = regexp.MustCompile(`^.+:\d+:\d+(-\d+)?: .+$`)

// keepDiagnosticLines strips gopls's operational chatter, keeping only lines
// that are actually diagnostics.
//
// This runs on CombinedOutput, so gopls's stderr is in the mix. Observed live
// (2026-08-08): the only "diagnostic" fed to the critic on a clean turn was
//
//	telemetry prompt failed: unable to determine user config dir: %AppData% is not defined
//
// which is gopls complaining that build.GetBuildEnv hands it a restricted
// environment without APPDATA. It says nothing about the code.
//
// Passing that to the reviewer under the heading "Static analysis reported"
// is worse than passing nothing. The whole reason to include tool output is
// that it is ground truth; presenting noise as ground truth invites exactly
// the invented findings the critic is built to avoid. The reviewer cannot tell
// the difference, so the filtering has to happen here.
func keepDiagnosticLines(raw string) string {
	var kept []string
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if diagnosticLineRe.MatchString(trimmed) {
			kept = append(kept, trimmed)
		}
	}
	return strings.Join(kept, "\n")
}

// Language servers for the files gopls does not check.
//
// gopls grounds the critic for Go. A Python or TypeScript turn had nothing:
// the workspace's own gates run its tests, but a type error on a path no test
// reaches, or a call with the wrong arity, fails no gate and is exactly what a
// language server reports. internal/world/lsp's Client speaks LSP to any
// server over stdio; this runs one per language the turn wrote, opens the
// written files, and hands the errors and warnings to the critic beside
// gopls's.
//
// The same rules as gopls: an absent server is silence, not a finding, and one
// server session is one request bounded by session.lsp_timeout. Every file the
// turn wrote in that language is opened. A server that never publishes for a
// file costs the rest of that request, not the turn, and the files it did not
// diagnose are named.
type languageServer struct {
	lang   string   // Mangle atom the client is tagged with
	binary string   // looked up on PATH
	args   []string // stdio mode
	ids    map[string]string
}

var languageServers = []languageServer{
	{lang: "/python", binary: "pyright-langserver", args: []string{"--stdio"},
		ids: map[string]string{".py": "python"}},
	{lang: "/typescript", binary: "typescript-language-server", args: []string{"--stdio"},
		ids: map[string]string{
			".ts": "typescript", ".mts": "typescript", ".cts": "typescript", ".tsx": "typescriptreact",
			".js": "javascript", ".mjs": "javascript", ".cjs": "javascript", ".jsx": "javascriptreact",
		}},
}

// startLanguageServer is lsp.StartServer; tests substitute an in-memory server.
var startLanguageServer = lsp.StartServer

// lspDiagnostics runs each language server whose files the turn wrote and
// returns their errors and warnings as "path:line: severity: message" lines,
// or "" when there is nothing to report.
func lspDiagnostics(ctx context.Context, workspace string, writtenPaths []string) string {
	if strings.TrimSpace(workspace) == "" {
		return ""
	}
	var out []string
	for _, ls := range languageServers {
		var files []string
		for _, p := range writtenPaths {
			if _, ok := ls.ids[strings.ToLower(filepath.Ext(p))]; ok {
				files = append(files, p)
			}
		}
		if len(files) > 0 {
			if diagnosticOwnerStopped(ctx) {
				out = append(out, filesNotDiagnosed(files, ls.binary+" canceled before dispatch"))
				continue
			}
			out = append(out, serverDiagnostics(ctx, workspace, ls, files)...)
		}
	}
	return strings.Join(out, "\n")
}

func serverDiagnostics(ctx context.Context, workspace string, ls languageServer, files []string) []string {
	timeout := diagnosticTimeout(ctx)
	runCtx, cancel := diagnosticRequestContext(ctx)
	defer cancel()
	if runCtx.Err() != nil || diagnosticOwnerStopped(ctx) {
		return []string{filesNotDiagnosed(files, ls.binary+" canceled before dispatch")}
	}
	client, err := startLanguageServer(runCtx, ls.lang, ls.binary, ls.args...)
	if err != nil {
		if runCtx.Err() != nil {
			return []string{filesNotDiagnosed(files, diagnosticIncompleteReason(runCtx, ls.binary, timeout))}
		}
		logging.SessionDebug("%s unavailable; skipping its diagnostics (%v)", ls.binary, err)
		return nil
	}
	defer closeDiagnosticClient(runCtx, client)()
	if runCtx.Err() != nil || diagnosticOwnerStopped(ctx) {
		return []string{filesNotDiagnosed(files, ls.binary+" canceled before initialization")}
	}
	if err := client.Initialize(runCtx, workspace); err != nil {
		if runCtx.Err() != nil {
			return []string{filesNotDiagnosed(files, diagnosticIncompleteReason(runCtx, ls.binary, timeout))}
		}
		logging.SessionDebug("%s did not initialize; skipping its diagnostics (%v)", ls.binary, err)
		return nil
	}
	type report struct {
		absolute, relative string
		notice             string
	}
	reports := make([]report, 0, len(files))
	omit := func(paths []string, why string) {
		reports = append(reports, report{notice: filesNotDiagnosed(paths, why)})
	}
	for i, p := range files {
		if runCtx.Err() != nil || diagnosticOwnerStopped(ctx) {
			omit(files[i:], diagnosticIncompleteReason(runCtx, ls.binary, timeout))
			break
		}
		abs := p
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(workspace, p)
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			omit([]string{p}, err.Error())
			continue
		}
		if diagnosticOwnerStopped(ctx) || runCtx.Err() != nil {
			omit(files[i:], ls.binary+" stopped before opening "+p)
			break
		}
		if err := client.DidOpen(abs, ls.ids[strings.ToLower(filepath.Ext(p))], string(data)); err != nil {
			omit(files[i:], err.Error())
			break
		}
		if _, err := client.WaitForDiagnostics(runCtx, abs); err != nil {
			why := ls.binary + " diagnostics unavailable (" + err.Error() + ")"
			if runCtx.Err() != nil {
				why = diagnosticIncompleteReason(runCtx, ls.binary, timeout)
			}
			logging.Get(logging.CategorySession).Warn("%s for %s; naming the files not yet diagnosed", why, p)
			omit(files[i:], why)
			break
		}
		rel := filepath.ToSlash(p)
		if r, err := filepath.Rel(workspace, abs); err == nil {
			rel = filepath.ToSlash(r)
		}
		reports = append(reports, report{absolute: abs, relative: rel})
	}

	// A server can revise earlier documents while we wait on later ones.
	// Sample what has arrived without adding a wait or claiming completion.
	paths := make([]string, len(reports))
	for i, r := range reports {
		paths[i] = r.absolute
	}
	snapshots := client.DiagnosticSnapshots(paths)
	var lines []string
	for i, r := range reports {
		if r.notice != "" {
			lines = append(lines, r.notice)
			continue
		}
		reportStart := len(lines)
		for _, d := range snapshots[i] {
			if word, ok := lsp.SeverityWord(d.Severity); ok {
				lines = append(lines, fmt.Sprintf("%s:%d: %s: %s", r.relative, d.Line, word, d.Message))
			}
		}
		if len(lines) == reportStart {
			lines = append(lines, types.DroppedNotice(1, 1,
				fmt.Sprintf("diagnostic completeness unconfirmed for %s (%s published no reportable diagnostics)", r.relative, ls.binary), ""))
		}
	}
	return lines
}

func diagnosticIncompleteReason(ctx context.Context, binary string, timeout time.Duration) string {
	if errors.Is(ctx.Err(), context.Canceled) {
		return binary + " canceled"
	}
	return fmt.Sprintf("%s did not finish within %s", binary, timeout)
}
