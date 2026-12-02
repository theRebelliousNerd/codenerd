package turnjudge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/types"
	"codenerd/internal/typesafe"
)

func TestCheckFindings_JudgesCitedCodeAndSkipsUncited(t *testing.T) {
	dir := t.TempDir()
	src := "package x\n\nfunc Get(m map[string]int, k string) int {\n\treturn m[k]\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	c, seen := fakeJev(t, map[string]float64{"finding_0": 0.12})
	verdicts, err := CheckFindings(context.Background(), c, dir, []Finding{
		{File: "x.go", Line: 4, Message: "nil pointer dereference on m"},
		{File: "x.go", Message: "no line: not judged"},
		{File: "missing.go", Line: 3, Message: "unreadable: not judged"},
	}, FindingOptions{BatchSize: 20, ContextLines: 12})
	if err != nil {
		t.Fatal(err)
	}
	if len(verdicts) != 1 || verdicts[0].Probability != 0.12 {
		t.Fatalf("verdicts = %+v, want the one cited finding at 0.12", verdicts)
	}
	q := (*seen)["questions"].(map[string]any)["finding_0"].(map[string]any)
	code := q["instructions"].(map[string]any)["code"].(string)
	if !strings.Contains(code, "4: \treturn m[k]") {
		t.Fatalf("the cited line is not numbered in the code sent:\n%s", code)
	}
	facts := FindingFacts("rev-1", verdicts)
	if len(facts) != 1 || types.ExtractString(facts[0].Args[0]) != "rev-1" {
		t.Fatalf("facts = %v", facts)
	}
}

type changingSourceAsker struct {
	Asker
	change func() error
}

func (a changingSourceAsker) Ask(ctx context.Context, state any, q map[string]typesafe.Question) (*typesafe.Response, error) {
	if err := a.change(); err != nil {
		return nil, err
	}
	return a.Asker.Ask(ctx, state, q)
}

func TestReviewChecksWithholdVerdictsForSupersededSources(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "source.go")
	if err := os.WriteFile(name, []byte("package example\n\nconst value = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, _ := fakeJev(t, map[string]float64{"finding_0": 0.04})
	answer := changingSourceAsker{Asker: c, change: func() error {
		return os.WriteFile(name, []byte("package example\n\nconst value = 2\n"), 0600)
	}}
	got, err := CheckFindings(t.Context(), answer, dir, []Finding{{File: "source.go", Line: 3, Message: "value should be 2"}}, FindingOptions{})
	if err == nil || !strings.Contains(err.Error(), "changed") || len(got) != 0 {
		t.Fatalf("findings=%+v, %v, want superseded judgment withheld", got, err)
	}
}

func TestReviewChecksIgnoreCitationsAfterTheLastRealLine(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "source.go"), []byte("package example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	c, _ := fakeJev(t, map[string]float64{"finding_0": 0.4, "finding_1": 0.4})
	got, err := CheckFindings(ctx, c, dir, []Finding{
		{File: "source.go", Line: 1, Message: "real line"},
		{File: "source.go", Line: 2, Message: "line after EOF"},
	}, FindingOptions{BatchSize: 2, ContextLines: 0})
	if err != nil || len(got) != 1 || got[0].Message != "real line" {
		t.Fatalf("findings=%+v, %v, want only real line judged", got, err)
	}
}
