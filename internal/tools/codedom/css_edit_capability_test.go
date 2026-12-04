package codedom

import (
	"strings"
	"testing"
)

func TestCSSRulesRefuseStructuralEdits(t *testing.T) {
	const source = ".card { color: red; }\n"
	ctx, path := writeElementFixture(t, "card.module.css", source)
	_, err := executeReplaceElement(ctx, map[string]any{
		"path": path, "ref": path + ":rule/.card", "source": ".card { color: blue; }",
	})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for css") {
		t.Fatalf("incorrect structural editing capability error: %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("read-only stylesheet was changed: %v, %v", file, err)
	}
}
