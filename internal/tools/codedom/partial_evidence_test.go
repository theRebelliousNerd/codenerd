package codedom_test

import (
	"strings"
	"testing"
)

func TestRegisteredBrokenListingsDescribeAvailableEvidence(t *testing.T) {
	reg, _ := structWorkspace(t, map[string]string{
		"page.java": "class Page { int count() { return 1; } int broken( { } }",
		"db.sql":    "CREATE TABLE kept (id INTEGER);\nCREATE TABLE [vendor] (id INTEGER);",
		"app.go":    "package app\nfunc Kept() {}\nfunc Unfinished() {\n",
	})
	for _, path := range []string{"page.java", "db.sql", "app.go"} {
		list := run(t, reg, "get_elements", map[string]any{"path": path})
		if !strings.Contains(list, "DOES NOT PARSE") || !strings.Contains(list, "partial") || strings.Contains(list, "rows, complete") {
			t.Errorf("%s reports the wrong extent of evidence:\n%s", path, list)
		}
		if got := strings.Contains(list, "replace_element"); got != (path == "app.go") {
			t.Errorf("%s advertises an invalid set of repairs:\n%s", path, list)
		}
	}
}
