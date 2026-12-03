package codedom

import (
	"strings"
	"testing"
)

func TestSQLStructuralEditIsRefusedWithoutChangingSource(t *testing.T) {
	const source = "CREATE TABLE tbl (id INTEGER);\r\n"
	ctx, path := writeElementFixture(t, "schema.sql", source)
	_, err := executeReplaceElement(ctx, map[string]any{
		"path": path, "ref": path + ":tbl", "source": "CREATE TABLE altered (id INTEGER);",
	})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for sql") {
		t.Fatalf("expected a read-only SQL capability error, got %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("SQL changed after rejected edit: %v, %v", file, err)
	}
}
