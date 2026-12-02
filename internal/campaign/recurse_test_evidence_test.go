package campaign

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"codenerd/internal/gates"
)

func TestRecurseDetectedGoWitnessUsesTheTargetInvocation(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain unavailable")
	}
	root := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.org/witness\n\ngo 1.21\n")
	write("target/target_test.go", `package target
import "testing"
func TestOriginal(t *testing.T) { t.Fatal("before") }
`)
	write("sibling/sibling_test.go", `package sibling
import "testing"
func TestOriginal(t *testing.T) {}
`)
	set, err := gates.Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	var goTest gates.Gate
	for _, g := range set.Gates {
		if g.ID == "go:test" {
			goTest = g
		}
	}
	if goTest.ID == "" {
		t.Fatal("go test gate unavailable")
	}
	nodes := []SubsystemNode{{ID: "collapsed", Paths: []string{"target", "sibling"}}}
	measure := func() gateRun {
		return (&recurseRun{root: root}).measure(context.Background(), goTest, "collapsed", nodes)
	}
	before := measure()
	if len(before.findings) != 1 || before.findings[0].Target != "target::TestOriginal" {
		t.Fatalf("wrong initial findings: %+v", before.findings)
	}
	id := before.findings[0].ID
	for _, data := range []string{
		"package target\n",
		"package target\nimport \"testing\"\nfunc TestOriginal(t *testing.T) { t.Skip() }\n",
		"package target\nimport \"testing\"\nfunc TestReplacement(t *testing.T) {}\n",
	} {
		write("target/target_test.go", data)
		after := measure()
		if !after.result.Passed || !after.hasTestEvidence() || !after.lacksTestEvidenceForTarget(before, id) {
			t.Fatalf("a sibling or replacement test cannot resolve the named target: %+v", after)
		}
	}
	write("target/target_test.go", "package target\nimport \"testing\"\nfunc TestOriginal(t *testing.T) {}\n")
	after := measure()
	if !after.result.Passed || !after.hasTestEvidence() || after.lacksTestEvidenceForTarget(before, id) || after.hasFinding(id) {
		t.Fatalf("the original named test passed but did not produce evidence: %+v", after)
	}
}
