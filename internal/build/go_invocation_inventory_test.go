package build

import (
	"go/ast"
	"go/doc/comment"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/mod/module"
)

// This file is the adoption mandate for internal/build, expressed as a test
// instead of a paragraph in a doc.
//
// Every production `exec.Command("go", …)` in the repo must be classified:
// either the site assigns cmd.Env from this package, or its file appears in
// goSpawnExemptions with a reason. A new unmarked `go` invocation fails this
// test; a stale exemption (the file stopped spawning `go`, or adopted
// internal/build) also fails it, so the inventory cannot quietly rot the way
// the old package-comment consumer list did.
//
// Scope: non-test .go files. Test files compile throwaway modules in temp dirs
// where the monorepo's CGO headers are irrelevant, and holding every future
// fixture to this rule would only teach people to work around the check.

// goSpawnExemptions maps a repo-relative file path to the reason its `go`
// invocations do not route through internal/build.
var goSpawnExemptions = map[string]string{
	// Operator-facing CLI verification. These run in the operator's own shell
	// with cmd.Env unset, so the toolchain inherits the full ambient
	// environment — including any CGO_CFLAGS/GOFLAGS the operator exported.
	// Narrowing them to the filtered build env would drop vars the operator
	// deliberately set for their own session.
	"cmd/nerd/dom_cmd.go":         "exempt: operator-invoked CLI verification inherits the operator's ambient shell environment",
	"cmd/nerd/dom_apply_cmd.go":   "exempt: operator-invoked CLI verification inherits the operator's ambient shell environment",
	"cmd/nerd/dom_replace_cmd.go": "exempt: operator-invoked CLI verification inherits the operator's ambient shell environment",

	// `go mod tidy` is module resolution, not compilation. It needs the
	// credentials the build env filter deliberately drops (GOPROXY auth,
	// .netrc, GOPRIVATE), and it links nothing, so CGO flags are irrelevant.
	// The compile and test steps in the same file do use GetBuildEnvForCompile.
	"internal/autopoiesis/tool_compiler.go": "exempt: `go mod tidy` needs the ambient module-resolution credentials the build env filter drops; the build/test steps in this file do use internal/build",
}

type goSpawnSite struct {
	file    string // repo-relative, slash-separated
	line    int
	fn      string
	usesEnv bool // cmd.Env assigned from a build.* expression
}

func TestGoInvocations_WhenSpawningGo_ShouldUseBuildEnvOrBeExempt(t *testing.T) {
	root := repoRoot(t)
	sites := scanGoSpawnSites(t, root)

	if len(sites) == 0 {
		t.Fatal("scanner found no `go` invocations at all — the scanner is broken, not the repo")
	}

	// Emit the inventory so `go test -v ./internal/build/...` prints the
	// current, authoritative answer to "who spawns go?".
	byFile := map[string][]goSpawnSite{}
	for _, s := range sites {
		byFile[s.file] = append(byFile[s.file], s)
	}
	for _, file := range slices.Sorted(mapKeys(byFile)) {
		// The status has to be read off the sites, not assumed. It used to
		// default to "uses internal/build" and be overridden only by an
		// exemption, so a file that spawned `go` WITHOUT the build env printed
		// "uses internal/build" — in the very inventory this test exists to
		// publish. The assertion below still caught it, but anyone reading the
		// -v output was told the opposite of the truth about the one file that
		// mattered.
		allUseEnv := true
		for _, s := range byFile[file] {
			if !s.usesEnv {
				allUseEnv = false
				break
			}
		}
		var status string
		switch {
		case allUseEnv:
			status = "uses internal/build"
		case goSpawnExemptions[file] != "":
			// Some reasons already open with "exempt:"; do not stutter.
			status = strings.TrimPrefix(goSpawnExemptions[file], "exempt: ")
			status = "exempt: " + status
		default:
			status = "VIOLATION: spawns go without the build env and is not exempt"
		}
		lines := make([]string, 0, len(byFile[file]))
		for _, s := range byFile[file] {
			lines = append(lines, s.fn+":"+strconv.Itoa(s.line))
		}
		t.Logf("%-46s %s  [%s]", file, strings.Join(lines, " "), status)
	}

	var unmarked []string
	filesWithUnmarked := map[string]bool{}
	for _, s := range sites {
		if s.usesEnv {
			continue
		}
		filesWithUnmarked[s.file] = true
		if _, ok := goSpawnExemptions[s.file]; !ok {
			unmarked = append(unmarked, s.file+":"+strconv.Itoa(s.line)+" ("+s.fn+")")
		}
	}
	sort.Strings(unmarked)

	if len(unmarked) > 0 {
		t.Errorf("unmarked `go` invocations (neither cmd.Env from internal/build nor listed in goSpawnExemptions):\n  %s\n\n"+
			"Fix one of two ways:\n"+
			"  1. set cmd.Env = build.GetBuildEnv/GetBuildEnvForTest/GetBuildEnvForCompile(...), or\n"+
			"  2. add the file to goSpawnExemptions in this file with a real reason.",
			strings.Join(unmarked, "\n  "))
	}

	for file := range goSpawnExemptions {
		if !filesWithUnmarked[file] {
			t.Errorf("stale exemption for %q: it no longer has any unmarked `go` invocation. Remove the entry from goSpawnExemptions.", file)
		}
	}
}

// Compare the actual package documentation with import declarations. A second
// list in this test could agree with the source while the published GoDoc drifts.
func TestBuildImporters_WhenNewConsumerAppears_ShouldBeDocumented(t *testing.T) {
	root := repoRoot(t)
	envFile := filepath.Join(root, "internal", "build", "env.go")
	file, err := parser.ParseFile(token.NewFileSet(), envFile, nil, parser.PackageClauseOnly|parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if file.Doc == nil {
		t.Fatal("internal/build has no package documentation in env.go")
	}
	documented := documentedBuildImporters(file.Doc.Text())

	seen := map[string][]string{}
	for _, file := range scanBuildImporters(t, root) {
		pkg := filepath.ToSlash(filepath.Dir(file))
		seen[pkg] = append(seen[pkg], filepath.Base(file))
	}

	for _, pkg := range slices.Sorted(mapKeys(seen)) {
		files := seen[pkg]
		t.Logf("importer %-24s %s", pkg, strings.Join(files, " "))
		if !documented[pkg] {
			t.Errorf("new internal/build consumer %q (%s): update the package comment in env.go and Docs/architecture/build/WIRING-AND-NOT-BUILT.md",
				pkg, strings.Join(files, " "))
		}
	}
	for pkg := range documented {
		if len(seen[pkg]) == 0 {
			t.Errorf("documented consumer %q no longer imports internal/build: update the package comment and wiring document", pkg)
		}
	}
}

// An inventory row starts at the first column of a GoDoc block with the
// package directory followed by a dash. Indented continuations stay out of
// the inventory. A qualified path also works in an unindented comment.
func documentedBuildImporters(doc string) map[string]bool {
	documented := map[string]bool{}
	addEntries := func(text string, allowSingleComponent bool) {
		for line := range strings.SplitSeq(text, "\n") {
			if line == "" || line[0] == ' ' || line[0] == '\t' {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 || !slices.Contains([]string{"-", "–", "—"}, fields[1]) {
				continue
			}
			pkg := fields[0]
			if !allowSingleComponent && !strings.Contains(pkg, "/") {
				continue
			}
			if pkg == "." || module.CheckImportPath(pkg) == nil {
				documented[pkg] = true
			}
		}
	}
	addEntries(doc, false)
	for _, block := range new(comment.Parser).Parse(doc).Content {
		if code, ok := block.(*comment.Code); ok {
			addEntries(code.Text, true)
		}
	}
	return documented
}

func TestDocumentedBuildImportersRecognizesFirstColumnPaths(t *testing.T) {
	const doc = `Package build works with internal/prose — that is ordinary prose.
pkg/direct - a valid unindented row
Examples — this single word is a paragraph heading.
tools/mention appears in prose without an entry separator.

    internal/legacy — an em dash
    pkg/future - an ASCII dash
    libs/worker.v2 – an en dash
    runtime-tools - a top-level package directory
    . - the root package
        other/continuation - this text continues the root row
    ./invalid - includes a non-canonical dot segment
    /absolute/path - not a repository-relative directory
`
	got := slices.Sorted(mapKeys(documentedBuildImporters(doc)))
	want := []string{".", "internal/legacy", "libs/worker.v2", "pkg/direct", "pkg/future", "runtime-tools"}
	if !slices.Equal(got, want) {
		t.Fatalf("documented directories = %q, want %q", got, want)
	}
}

// scanBuildImporters returns repo-relative non-test .go files importing this package.
func scanBuildImporters(t *testing.T, root string) []string {
	t.Helper()

	var files []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, perr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if perr != nil {
			return nil
		}
		for _, imp := range file.Imports {
			p, uerr := strconv.Unquote(imp.Path.Value)
			if uerr == nil && p == "codenerd/internal/build" {
				rel, rerr := filepath.Rel(root, path)
				if rerr == nil {
					files = append(files, filepath.ToSlash(rel))
				}
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	sort.Strings(files)
	return files
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// repoRoot walks up from the test's working directory to the module root.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	for {
		if data, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil {
			if strings.HasPrefix(string(data), "module codenerd") {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate the codenerd module root")
		}
		dir = parent
	}
}

var skipDirs = map[string]bool{
	".git": true, "vendor": true, "node_modules": true, "testdata": true,
	".nerd": true, "sqlite_headers": true,
	".claude": true, // agent worktrees — complete repo copies, so walking it duplicates every file under a non-checkout path
}

func scanGoSpawnSites(t *testing.T, root string) []goSpawnSite {
	t.Helper()

	var sites []goSpawnSite
	fset := token.NewFileSet()

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable trees are not this test's problem
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		file, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return nil // a package mid-edit by another worker should not fail this test
		}

		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)

		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			sites = append(sites, scanFuncForGoSpawns(fset, rel, fn)...)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	return sites
}

// scanFuncForGoSpawns finds `x := exec.Command[Context](…, "go", …)` inside one
// function and decides whether x.Env is later assigned from a build.* call.
func scanFuncForGoSpawns(fset *token.FileSet, rel string, fn *ast.FuncDecl) []goSpawnSite {
	type pending struct {
		varName string
		line    int
	}
	var found []pending

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 || len(assign.Lhs) == 0 {
			return true
		}
		call := unwrapGoExecCall(assign.Rhs[0])
		if call == nil {
			return true
		}
		name := ""
		if id, ok := assign.Lhs[0].(*ast.Ident); ok {
			name = id.Name
		}
		found = append(found, pending{varName: name, line: fset.Position(call.Pos()).Line})
		return true
	})

	if len(found) == 0 {
		return nil
	}

	// Identifiers bound from a build.* call anywhere in this function:
	// `env, argv := build.GoInvocation(...)` followed by `cmd.Env = env` is the
	// build env reaching the command through one variable, and must count.
	buildDerived := map[string]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 || !mentionsBuildPackage(assign.Rhs[0]) {
			return true
		}
		for _, lhs := range assign.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
				buildDerived[id.Name] = true
			}
		}
		return true
	})

	// Collect variables whose .Env is assigned from an expression mentioning the
	// build package, or from a variable bound from one, anywhere in this function.
	envFromBuild := map[string]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		sel, ok := assign.Lhs[0].(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Env" {
			return true
		}
		base, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		if mentionsBuildPackage(assign.Rhs[0]) {
			envFromBuild[base.Name] = true
		}
		if id, ok := assign.Rhs[0].(*ast.Ident); ok && buildDerived[id.Name] {
			envFromBuild[base.Name] = true
		}
		return true
	})

	sites := make([]goSpawnSite, 0, len(found))
	for _, p := range found {
		sites = append(sites, goSpawnSite{
			file:    rel,
			line:    p.line,
			fn:      fn.Name.Name,
			usesEnv: p.varName != "" && envFromBuild[p.varName],
		})
	}
	return sites
}

// unwrapGoExecCall returns the exec.Command/CommandContext call whose binary is
// the literal "go", looking through wrapper calls such as
// processutil.NonInteractive(exec.CommandContext(...)).
func unwrapGoExecCall(expr ast.Expr) *ast.CallExpr {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil
	}
	if isGoExecCall(call) {
		return call
	}
	for _, arg := range call.Args {
		if inner := unwrapGoExecCall(arg); inner != nil {
			return inner
		}
	}
	return nil
}

func isGoExecCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "exec" {
		return false
	}
	binArg := -1
	switch sel.Sel.Name {
	case "Command":
		binArg = 0
	case "CommandContext":
		binArg = 1
	default:
		return false
	}
	if len(call.Args) <= binArg {
		return false
	}
	lit, ok := call.Args[binArg].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	val, err := strconv.Unquote(lit.Value)
	return err == nil && val == "go"
}

// mentionsBuildPackage reports whether an expression references the `build`
// package identifier (build.GetBuildEnv, build.MergeEnv(build.GetBuildEnv…), …).
func mentionsBuildPackage(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		// Inside internal/build itself the env helpers are called unqualified
		// (WorkspaceCommand calls GoInvocation).
		if id, ok := n.(*ast.Ident); ok && (id.Name == "GoInvocation" || id.Name == "GoToolEnv") {
			found = true
			return false
		}
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == "build" {
			found = true
			return false
		}
		return true
	})
	return found
}
