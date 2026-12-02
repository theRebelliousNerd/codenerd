package gates

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"codenerd/internal/testfacts"
	"codenerd/internal/workspace"
)

// The numbers recurse's improvement step must move. A change is an
// improvement only if one of these moved the right way, measured before and
// after -- never because a model says so. Every one is read from the
// workspace itself, whatever its language.
const (
	// MetricTests counts the workspace's test functions. It only rises when
	// tests are added, and a change that lowers it deleted tests.
	MetricTests = "tests"
	// MetricLines counts a node's non-blank source lines, tests excluded.
	MetricLines = "lines"
	// MetricCoverage is a node's statement coverage in basis points
	// (7325 = 73.25%), where its test run reports one.
	MetricCoverage = "coverage"
)

var sourceExts = map[string]bool{
	".go": true, ".py": true, ".rs": true,
	".js": true, ".jsx": true, ".ts": true, ".tsx": true, ".mjs": true, ".cjs": true, ".mts": true, ".cts": true,
}

// isTestFile reports whether a source file holds tests, by each toolchain's
// own naming convention.
func isTestFile(rel string) bool {
	name := filepath.Base(rel)
	switch filepath.Ext(name) {
	case ".go":
		return strings.HasSuffix(name, "_test.go")
	case ".py":
		return strings.HasPrefix(name, "test_") || strings.HasSuffix(name, "_test.py")
	case ".rs":
		return false // Rust tests live beside the code; counted by attribute.
	}
	return strings.Contains(name, ".test.") || strings.Contains(name, ".spec.") ||
		strings.Contains("/"+filepath.ToSlash(rel), "/__tests__/")
}

// testsIn counts the test functions in one file's content.
func testsIn(rel string, data []byte) (int, error) {
	ext := filepath.Ext(rel)
	if ext != ".rs" && !isTestFile(rel) {
		return 0, nil
	}
	switch filepath.Ext(rel) {
	case ".go":
		file, err := parser.ParseFile(token.NewFileSet(), rel, data, parser.SkipObjectResolution)
		if err != nil {
			return 0, err
		}
		n := 0
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && goTestDeclaration(fn) {
				n++
			}
		}
		return n, nil
	default:
		return parseTestDeclarations(rel, ext, data)
	}
}

// goTestDeclaration follows cmd/go's discovery of Test and Fuzz functions.
func goTestDeclaration(fn *ast.FuncDecl) bool {
	if fn.Recv != nil || fn.Type.Results.NumFields() != 0 || fn.Type.Params.NumFields() != 1 || fn.Type.TypeParams.NumFields() != 0 {
		return false
	}
	name := fn.Name.Name
	var arg string
	switch {
	case testfacts.GoTestNameHasPrefix(name, "Test"):
		arg = "T"
	case testfacts.GoTestNameHasPrefix(name, "Fuzz"):
		arg = "F"
	default:
		return false
	}
	ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch typ := ptr.X.(type) {
	case *ast.SelectorExpr:
		return typ.Sel.Name == arg
	case *ast.Ident:
		return typ.Name == arg
	}
	return false
}

// CountTests counts the test functions in the workspace's own source files.
func CountTests(root string) (int, error) {
	mem, err := metricMembership(root)
	if err != nil {
		return 0, err
	}
	total := 0
	err = mem.Walk(context.Background(), func(rel string, d fs.DirEntry) error {
		if d.IsDir() || !sourceExts[filepath.Ext(rel)] || (!isTestFile(rel) && filepath.Ext(rel) != ".rs") {
			return nil
		}
		data, err := readMetricFile(mem, rel, d)
		if err != nil {
			return err
		}
		n, err := testsIn(rel, data)
		total += n
		return err
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

// SourceLines counts distinct nonblank production source lines across the
// requested directories. Recursive scopes include the directories' descendants.
func SourceLines(root string, dirs []string, recursive bool) (int, error) {
	if len(dirs) == 0 {
		return 0, nil
	}
	mem, err := metricMembership(root)
	if err != nil {
		return 0, err
	}
	// Walk shared ancestors once. Membership batches Git ignore decisions in
	// this walk, and a recursive parent admits its child exactly once.
	scopes := map[string]bool{}
	pending := map[string]bool{}
	ancestors := map[string]bool{}
	for _, dir := range dirs {
		dir = filepath.Clean(filepath.FromSlash(dir))
		if !filepath.IsLocal(dir) {
			return 0, fmt.Errorf("source directory outside workspace: %q", dir)
		}
		if !mem.IncludesDir(filepath.ToSlash(dir)) {
			continue
		}
		start := filepath.Join(mem.Root(), dir)
		resolved, err := filepath.EvalSymlinks(start)
		if err != nil {
			return 0, err
		}
		if err := mem.Gate(resolved, true); err != nil {
			return 0, fmt.Errorf("source scope %s: %w", start, err)
		}
		fi, err := os.Stat(resolved)
		if err != nil {
			return 0, err
		}
		if !fi.IsDir() {
			return 0, fmt.Errorf("source scope %s is not a directory", start)
		}
		dir, err = filepath.Rel(mem.Root(), resolved)
		if err != nil {
			return 0, err
		}
		rel := filepath.ToSlash(dir)
		scopes[rel] = true
		pending[rel] = true
		for rel != "." {
			rel = path.Dir(rel)
			ancestors[rel] = true
		}
	}
	total := 0
	err = mem.Walk(context.Background(), func(rel string, d fs.DirEntry) error {
		if rel == "" {
			rel = "."
		}
		parent := path.Dir(rel)
		if d.IsDir() {
			delete(pending, rel)
			if recursive && scopes[parent] {
				scopes[rel] = true
			}
			if !scopes[rel] && !ancestors[rel] {
				return fs.SkipDir
			}
			return nil
		}
		if !scopes[parent] || !sourceExts[path.Ext(rel)] || isTestFile(rel) {
			return nil
		}
		data, err := readMetricFile(mem, rel, d)
		if err != nil {
			return err
		}
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			if len(bytes.TrimSpace(line)) > 0 {
				total++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for rel := range pending {
		return 0, fmt.Errorf("source census did not reach %s", rel)
	}
	return total, nil
}

func metricMembership(root string) (*workspace.Membership, error) {
	mem, err := workspace.For(root)
	if err != nil {
		return nil, err
	}
	return mem, mem.Refresh()
}

func readMetricFile(mem *workspace.Membership, rel string, d fs.DirEntry) ([]byte, error) {
	p := filepath.Join(mem.Root(), filepath.FromSlash(rel))
	if d.Type()&fs.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(p)
		if err != nil {
			return nil, err
		}
		if err := mem.Gate(target, false); err != nil {
			return nil, fmt.Errorf("source link %s: %w", p, err)
		}
		info, err := os.Stat(target)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("cannot measure nonregular source %s", p)
		}
		return os.ReadFile(target)
	}
	if !d.Type().IsRegular() {
		return nil, fmt.Errorf("cannot measure nonregular source %s", p)
	}
	return os.ReadFile(p)
}

var (
	// go test -cover: "ok  pkg  0.1s  coverage: 73.2% of statements".
	goCoverage = regexp.MustCompile(`^(?:ok\s+\S+\s+(?:\S+\s+)?|\t\S+\s+)?coverage: (\d+(?:\.\d+)?)% of statements(?:\s+in\s+.+)?(?:\s+\[no tests to run\])?$`)
	// pytest-cov's summary: "TOTAL   120   30   75%".
	pyCoverage = regexp.MustCompile(`(?m)^TOTAL\s+\d+\s+\d+(?:\s+\d+\s+\d+)?\s+(\d+(?:\.\d+)?)%\s*$`)
)

// Coverage reads the statement coverage a test run reported, in basis points.
// A run that reported several (a node spanning packages) reads as the lowest:
// the node is as covered as its least covered part.
func Coverage(output string) (int, bool) {
	best, ok := 0, false
	ran := false
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimRight(line, " \t\r")
		m := goCoverage.FindStringSubmatch(line)
		if m == nil {
			m = pyCoverage.FindStringSubmatch(line)
		}
		if m == nil {
			continue
		}
		pct, err := strconv.ParseFloat(m[1], 64)
		if err != nil || pct > 100 {
			return 0, false
		}
		if !strings.HasSuffix(line, "[no tests to run]") && !strings.HasPrefix(line, "\t") {
			ran = true
		}
		bp := int(math.Round(pct * 100))
		if !ok || bp < best {
			best, ok = bp, true
		}
	}
	if !ran {
		return 0, false
	}
	return best, ok
}
