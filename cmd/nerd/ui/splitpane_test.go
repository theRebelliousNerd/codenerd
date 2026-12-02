package ui

import (
	"strings"
	"testing"
	"time"

	"codenerd/internal/mangle"

	"github.com/charmbracelet/x/ansi"
)

func TestLogicPaneToggleMode(t *testing.T) {
	pane := NewLogicPane(DefaultStyles(), 80, 20)
	if pane.Mode != ModeSinglePane {
		t.Fatalf("expected initial mode single pane")
	}

	pane.ToggleMode()
	if pane.Mode != ModeSplitPane {
		t.Fatalf("expected mode split pane")
	}

	pane.ToggleMode()
	if pane.Mode != ModeFullLogic {
		t.Fatalf("expected mode full logic")
	}

	pane.ToggleMode()
	if pane.Mode != ModeSinglePane {
		t.Fatalf("expected mode single pane again")
	}
}

func TestLogicPaneSetTraceMangle(t *testing.T) {
	pane := NewLogicPane(DefaultStyles(), 80, 20)

	child := &mangle.DerivationNode{
		Fact: mangle.Fact{
			Predicate: "child_pred",
			Args:      []any{1},
		},
		RuleName: "child_rule",
		Source:   mangle.SourceIDB,
		Depth:    1,
	}
	root := &mangle.DerivationNode{
		Fact: mangle.Fact{
			Predicate: "root_pred",
			Args:      []any{"arg"},
		},
		RuleName: "root_rule",
		Source:   mangle.SourceEDB,
		Depth:    0,
		Children: []*mangle.DerivationNode{child},
	}
	trace := &mangle.DerivationTrace{
		Query:     "root_pred(\"arg\")",
		RootNodes: []*mangle.DerivationNode{root},
		AllNodes:  []*mangle.DerivationNode{root, child},
		Duration:  120 * time.Millisecond,
	}

	pane.SetTraceMangle(trace)
	if pane.CurrentTrace == nil || pane.CurrentTrace.Query != trace.Query {
		t.Fatalf("expected trace to be set")
	}
	if len(pane.Nodes) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(pane.Nodes))
	}
	if pane.Nodes[0].Predicate != "root_pred" || pane.Nodes[1].Predicate != "child_pred" {
		t.Fatalf("unexpected node predicates")
	}

	content := pane.renderContent()
	if !strings.Contains(content, "Query: root_pred") {
		t.Fatalf("expected content to include query")
	}
}

func TestLogicPanePreservesRecordedTraceEvidence(t *testing.T) {
	pane := NewLogicPane(DefaultStyles(), 100, 30)
	root := &mangle.DerivationNode{
		Fact:     mangle.Fact{Predicate: "result", Args: []any{"/x", "/x"}},
		FactText: `result(/x,"/x").`,
		Source:   mangle.SourceIDB,
		Partial:  true,
		Children: []*mangle.DerivationNode{
			{Fact: mangle.Fact{Predicate: "input"}, FactText: `input("/x").`, Source: mangle.SourceEDB},
			{Fact: mangle.Fact{Predicate: "hidden"}, FactText: `hidden("/x").`, Source: mangle.SourceAbsence},
			{Fact: mangle.Fact{Predicate: "external"}, FactText: `external("/x").`, Source: mangle.SourceUnknown, Partial: true, Note: "external evidence unavailable"},
		},
	}
	pane.SetTraceMangle(&mangle.DerivationTrace{RootNodes: []*mangle.DerivationNode{root}})

	tree, copied := ansi.Strip(pane.renderTree()), pane.traceText()
	for _, want := range []string{`⚡ result(/x,"/x"). [partial]`, `📊 input("/x").`, `¬ hidden("/x").`, `? external("/x"). [partial]`, `external evidence unavailable`} {
		if !strings.Contains(tree, want) {
			t.Errorf("tree missing %q:\n%s", want, tree)
		}
	}
	for _, want := range []string{`[IDB] result(/x,"/x"). [partial]`, `[EDB] input("/x").`, `[ABSENCE] hidden("/x").`, `[UNKNOWN] external("/x"). [partial]`, `external evidence unavailable`} {
		if !strings.Contains(copied, want) {
			t.Errorf("clipboard text missing %q:\n%s", want, copied)
		}
	}
	for source, pred := range map[string]string{"IDB": "result", "edb": "input", "Absence": "hidden", "Unknown": "external"} {
		pane.SetFilterSource(source)
		if len(pane.Nodes) != 1 || pane.Nodes[0].Predicate != pred {
			t.Errorf("source %q should select only %q, got %v", source, pred, pane.Nodes)
		}
	}
	pane.SetFilterSource("idb")
	pane.SetSearchQuery(`"/x"`)
	if len(pane.Nodes) != 1 || pane.Nodes[0].Predicate != "result" {
		t.Fatalf("typed search should compose with the IDB filter, got %v", pane.Nodes)
	}
}

func TestLogicPaneEmptyState(t *testing.T) {
	pane := NewLogicPane(DefaultStyles(), 80, 20)
	pane.SetTrace(nil)
	content := pane.renderContent()
	if !strings.Contains(content, "No derivation trace yet.") {
		t.Fatalf("expected empty state content")
	}
}

func TestSplitPaneViewRenderModes(t *testing.T) {
	view := NewSplitPaneViewWithRatio(DefaultStyles(), 80, 20, DefaultSplitRatio)
	left := "left content"

	view.SetMode(ModeSinglePane)
	if got := view.Render(left); got != left {
		t.Fatalf("expected single pane to return left content")
	}

	view.SetMode(ModeFullLogic)
	got := view.Render(left)
	if !strings.Contains(got, "No derivation trace yet.") {
		t.Fatalf("expected full logic to render empty state")
	}

	view.RightPane = nil
	view.Mode = ModeSplitPane
	if got = view.Render(left); got != left {
		t.Fatalf("expected split pane with nil right pane to return left content")
	}
}

func TestLogicPaneCustomRenderLink(t *testing.T) {
	pane := NewLogicPane(DefaultStyles(), 80, 20)
	node := &DerivationNode{
		Predicate: "link",
		Args:      []string{`"https://example.com"`, `"Example Web"`},
		Depth:     0,
	}
	var sb strings.Builder
	pane.writeNode(&sb, node, false)
	output := sb.String()
	expectedLink := "\x1b]8;;https://example.com\x1b\\Example Web\x1b]8;;\x1b\\"
	if !strings.Contains(output, expectedLink) {
		t.Errorf("Expected output to contain custom link formatting.\nExpected: %q\nGot: %q", expectedLink, output)
	}
}
