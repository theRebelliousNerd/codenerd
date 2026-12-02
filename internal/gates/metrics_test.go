package gates

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSourceLines_OneNodesOwnFiles(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"store/store.go":      "package store\n\n\nfunc Get() int {\n\treturn 1\n}\n",
		"store/store_test.go": "package store\n\nfunc TestGet(t *testing.T) {}\n",
		"store/sub/deep.go":   "package sub\n",
		"store/README.md":     "not source\n",
		"crate/src/lib.rs":    "fn a() {}\n",
		"crate/src/m/mod.rs":  "fn b() {}\n",
	})
	if got, err := SourceLines(root, []string{"store"}, false); err != nil || got != 4 {
		t.Fatalf("store lines = %d, %v; want 4 (non-blank, tests and subnodes excluded)", got, err)
	}
	if got, err := SourceLines(root, []string{"crate"}, true); err != nil || got != 2 {
		t.Fatalf("a Rust crate counts its modules: %d, %v", got, err)
	}
}

func TestCoverage_GoAndPytestCov(t *testing.T) {
	for _, tc := range []struct {
		out  string
		want int
		ok   bool
	}{
		{"ok  \texample.com/m/store\t0.01s\tcoverage: 73.2% of statements\n", 7320, true},
		{"ok  a\tcoverage: 80.0% of statements\nok  b\tcoverage: 55.5% of statements\n", 5550, true},
		{"Name   Stmts   Miss  Cover\nTOTAL    120     30    75%\n", 7500, true},
		{"ok  \texample.com/m/store\t0.01s\n", 0, false},
	} {
		got, ok := Coverage(tc.out)
		if got != tc.want || ok != tc.ok {
			t.Errorf("Coverage(%q) = %d, %v; want %d, %v", tc.out, got, ok, tc.want, tc.ok)
		}
	}
}

func TestCoverage_MinimumInvalidAndMixed(t *testing.T) {
	if got, ok := Coverage(""); ok || got != 0 {
		t.Fatalf("empty output = %d, %v; want 0, false", got, ok)
	}
	if got, ok := Coverage("coverage: bogus% of statements\n"); ok || got != 0 {
		t.Fatalf("unparsable percent = %d, %v; want 0, false", got, ok)
	}
	out := "ok a\tcoverage: 80.0% of statements\nok b\tcoverage: 55.5% of statements\nName   Stmts   Miss  Cover\nTOTAL    120     30    75%\n"
	if got, ok := Coverage(out); !ok || got != 5550 {
		t.Fatalf("mixed minima = %d, %v; want 5550, true", got, ok)
	}
	if got, ok := Coverage("coverage: 73.25% of statements\n"); !ok || got != 7325 {
		t.Fatalf("rounded basis points = %d, %v; want 7325, true", got, ok)
	}
}

func TestTestsIn_ExcludesTestMainAndNonTestFiles(t *testing.T) {
	if n, err := testsIn("store/store.go", []byte("package store\n\nfunc TestGet(t *testing.T) {}\n")); err != nil || n != 0 {
		t.Fatalf("non-test go file counted %d", n)
	}
	if n, err := testsIn("store/store_test.go", []byte("package store\n\nfunc TestMain(m *testing.M) {}\n")); err != nil || n != 0 {
		t.Fatalf("TestMain counted %d", n)
	}
	if n, err := testsIn("store/store_test.go", []byte("package store\n\nfunc TestA(t *testing.T) {}\nfunc FuzzB(f *testing.F) {}\n")); err != nil || n != 2 {
		t.Fatalf("Test+Fuzz = %d, want 2", n)
	}
	if n, err := testsIn("cart.py", []byte("def test_like_name():\n    pass\n")); err != nil || n != 0 {
		t.Fatalf("non-test python file counted %d", n)
	}
	if !isTestFile("web/app.test.ts") || !isTestFile("web/app.spec.js") || isTestFile("web/app.ts") {
		t.Fatalf("js test-file convention wrong")
	}
	if isTestFile("crate/src/lib.rs") {
		t.Fatalf("rust file is never a test file by name")
	}
}

func TestSourceCensusReadErrorsAndScope(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"pkg/src.go":       "package p\n\nfunc F(){}\n",
		"pkg/sub/other.go": "package sub\n",
		"root_test.go":     "package root\nfunc TestRoot(t *T) {}\n",
		"pkg/src_test.go":  "package p\nfunc TestMain(t *T){}\n/*\nfunc TestComment(t *T){}\n*/\nfunc Testélan(t *T){}\nfunc TestÉlan(t *T){}\nfunc TestWrong(){}\n",
	})
	if n, err := CountTests(root); n != 3 || err != nil {
		t.Fatalf("test declarations = %d, %v", n, err)
	}
	dirs := []string{"pkg", "./pkg", "pkg/sub"}
	for _, recursive := range []bool{false, true} {
		if n, err := SourceLines(root, dirs, recursive); n != 3 || err != nil {
			t.Fatalf("overlap, recursive %v: %d, %v", recursive, n, err)
		}
	}
	if err := os.Symlink("absent", filepath.Join(root, "pkg", "missing_test.go")); err != nil {
		t.Skip(err)
	}
	if n, err := CountTests(root); err == nil || n != 0 {
		t.Fatalf("broken test link returned %d, %v", n, err)
	}
	if n, err := SourceLines(root, dirs, true); err != nil || n != 3 {
		t.Fatalf("irrelevant test link broke line census: %d, %v", n, err)
	}
	if err := os.Symlink("absent", filepath.Join(root, "pkg", "missing.go")); err != nil {
		t.Fatal(err)
	}
	if n, err := SourceLines(root, dirs, true); err == nil || n != 0 {
		t.Fatalf("broken source link returned %d, %v", n, err)
	}
}

func TestCoverageUsesRunnerSummariesAndPossiblePercentages(t *testing.T) {
	for _, line := range []string{"diagnostic: expected coverage: 99% of statements", "coverage: 100.01% of statements", "TOTAL 10 0 150%", "ok pkg 0.03s coverage: 0.0% of statements [no tests to run]"} {
		if n, ok := Coverage(line); ok {
			t.Errorf("accepted %q as %d", line, n)
		}
	}
	out := "\texample.org/m/lib\t\tcoverage: 0.0% of statements\nok \texample.org/m/pkg\t0.02s\tcoverage: 100.0% of statements\n"
	if n, ok := Coverage(out); !ok || n != 0 {
		t.Fatalf("Go module coverage = %d, %v", n, ok)
	}
}
