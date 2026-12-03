package campaign

import (
	"fmt"
	"strings"
	"testing"

	"codenerd/internal/world"
)

func TestTaskPreloadBindsSourceToMeasuredDeclaration(t *testing.T) {
	const original = "package sample\n\nfunc PreviewTarget() string { return \"requested\" }; func PreviewPeer() string { return \"neighbor\" }\n"
	for _, tc := range []struct {
		name   string
		source string
		line   int
	}{
		{"same line declarations", original, 3},
		{"unchanged declaration moved", strings.Replace(original, "\n\n", "\n\nvar marker = 1\n", 1), 4},
		{"declaration changed", strings.Replace(original, "\"requested\"", "\"new value\"", 1), 0},
		{"declaration removed", "package sample\n\nfunc Different() string { return \"other declaration\" }\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeEvidenceDoc(t, root, "go.mod", "module example.test/sample\n\ngo 1.22\n")
			writeEvidenceDoc(t, root, "preload.go", original)
			idx := world.SharedStructureIndex(root)
			task := evidenceTask{id: "/task_probe", description: "Inspect `PreviewTarget`"}
			pm, err := measurePreload(t.Context(), idx, task, nil, root)
			if err != nil || len(pm.elements) != 1 {
				t.Fatalf("measure PreviewTarget: %v, elements %v", err, pm.elements)
			}
			symbol := pm.elements["./PreviewTarget"]
			if symbol.Revision == "" || symbol.StartLine != 3 {
				t.Fatalf("unexpected initial observation: %+v", symbol)
			}
			writeEvidenceDoc(t, root, "preload.go", tc.source)
			section, counts := renderPreload(t.Context(), map[string]string{symbol.Ref: preloadElement}, pm, root)
			if tc.line == 0 {
				if counts[preloadElement] != 0 || !strings.Contains(section, "source unavailable") || strings.Contains(section, "new value") ||
					strings.Contains(section, "other declaration") || strings.Contains(section, "neighbor") {
					t.Fatalf("changed source was presented as the measured declaration:\n%s", section)
				}
				return
			}
			if counts[preloadElement] != 1 || !strings.Contains(section, fmt.Sprintf("preload.go:%d-%d  rev %s", tc.line, tc.line, symbol.Revision)) ||
				!strings.Contains(section, fmt.Sprintf("%d  func PreviewTarget() string { return \"requested\" }", tc.line)) ||
				strings.Contains(section, "PreviewPeer") || strings.Contains(section, "neighbor") {
				t.Fatalf("expected only the measured declaration at its observed coordinates:\n%s", section)
			}
		})
	}
}

func TestTaskPreloadBriefRendersOnlyTheSelectedDeclaration(t *testing.T) {
	root := t.TempDir()
	writeEvidenceDoc(t, root, "go.mod", "module example.test/sample\n\ngo 1.22\n")
	writeEvidenceDoc(t, root, "sample.go", "package sample\nfunc PreviewTarget() string { return \"selected body\" }; func NextPeer() string { return \"neighbor body\" }\n")
	c := preloadCampaign(Task{
		ID: "/task_source", Type: TaskTypeFileModify, Status: TaskPending,
		Description: "Update `PreviewTarget` in sample.go", WriteSet: []string{"sample.go"},
	})
	o := evidenceOrchestrator(t, root, c, nil)
	full, err := o.taskContextSection(t.Context(), &c.Phases[0].Tasks[0])
	if err != nil {
		t.Fatal(err)
	}
	forms, err := o.askTaskPreload("/task_source")
	if err != nil || forms["./PreviewTarget"] != preloadElement {
		t.Fatalf("kernel preload selection: %v, %v", forms, err)
	}
	if !strings.Contains(full, "return \"selected body\"") || strings.Contains(full, "return \"neighbor body\"") {
		t.Fatalf("expected only the selected body in the ordinary brief:\n%s", full)
	}
}

func TestTaskPreloadSharesOneFileObservationWithinEachBrief(t *testing.T) {
	root := t.TempDir()
	writeEvidenceDoc(t, root, "go.mod", "module example.test/sample\n\ngo 1.22\n")
	const original = "package sample\nfunc FirstValue() int { return 1 }\nfunc SecondValue() int { return 2 }\n"
	writeEvidenceDoc(t, root, "sample.go", original)
	pm, err := measurePreload(t.Context(), world.SharedStructureIndex(root), evidenceTask{
		id: "/task_source", description: "Inspect `FirstValue` and `SecondValue`",
	}, nil, root)
	if err != nil || len(pm.elements) != 2 {
		t.Fatalf("measure two declarations: %v, %v", pm.elements, err)
	}
	files := make(preloadSources)
	first, _, err := files.element(t.Context(), root, pm.elements["./FirstValue"])
	if err != nil {
		t.Fatal(err)
	}
	writeEvidenceDoc(t, root, "sample.go", strings.Replace(original, "return 2", "return 3", 1))
	second, elem, err := files.element(t.Context(), root, pm.elements["./SecondValue"])
	if err != nil || first != second || !strings.Contains(second.Text(elem), "return 2") {
		t.Fatalf("declarations came from different observations: same model %t, error %v", first == second, err)
	}
	next, _, err := make(preloadSources).element(t.Context(), root, pm.elements["./SecondValue"])
	if err == nil || next != nil {
		t.Fatalf("a new brief reused the former revision: %v", err)
	}
}
