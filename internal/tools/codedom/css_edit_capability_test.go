package codedom

import (
	"context"
	"strings"
	"testing"
)

func TestCSSRulesRefuseWholeElementEdits(t *testing.T) {
	const source = ".card { color: red; }\n"
	ctx, path := writeElementFixture(t, "card.module.css", source)
	ref := path + ":rule/.card"
	for _, tc := range []struct {
		name    string
		execute func(context.Context, map[string]any) (string, error)
		args    map[string]any
	}{
		{"replace", executeReplaceElement, map[string]any{"ref": ref, "source": ".card { color: blue; }"}},
		{"edit", executeEditElement, map[string]any{"ref": ref, "old": "red", "new": "blue"}},
		{"delete", executeDeleteElement, map[string]any{"ref": ref}},
		{"insert", executeInsertElement, map[string]any{"anchor": ref, "source": ".another { color: blue; }"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.args["path"] = path
			if _, err := tc.execute(ctx, tc.args); err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for css") {
				t.Fatalf("incorrect structural editing capability error: %v", err)
			}
		})
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("rejected whole-element edit changed the stylesheet: %v, %v", file, err)
	}
}
