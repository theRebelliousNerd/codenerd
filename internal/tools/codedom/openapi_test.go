package codedom_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/tools"
	"codenerd/internal/world/codemodel"
)

func TestOpenAPIThroughRegisteredTools(t *testing.T) {
	const path = "api/openapi.yaml"
	const operation = path + ":paths/%2Fpets/get"
	const schema = path + ":schemas/Pet"
	const source = "openapi: 3.1.0\r\npaths:\r\n  /pets:\r\n    get:\r\n      summary: List pets\r\n      responses: {'200': {description: OK}}\r\n" +
		"    x-shadow: {delete: {}}\r\ncomponents: {schemas: {Pet: {type: object}}}\r\n"
	const jsonPath = "other/openapi.json"
	const jsonSource = `{"openapi":"3.0.3","paths":{"/dogs":{"post":{}}},"components":{"schemas":{"Dog":{"type":"object"}}}}`
	reg, root := structWorkspace(t, map[string]string{
		path: source, jsonPath: jsonSource, "api/other.yaml": source,
		"oversized/openapi.yml": strings.Repeat(" ", codemodel.MaxOpenAPIBytes+1),
	})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, want := range []string{operation, schema, "openapi_operation", "openapi_schema", "GET /pets"} {
		if !strings.Contains(outline, want) {
			t.Fatalf("missing %q in %s", want, outline)
		}
	}
	if strings.Contains(outline, "delete") {
		t.Fatalf("projected a vendor extension: %s", outline)
	}
	method := run(t, reg, "get_element", map[string]any{"ref": operation})
	if !strings.Contains(method, "4  get:\n5        summary: List pets\n6        responses:") || strings.Contains(method, "x-shadow") {
		t.Fatalf("operation span crossed sibling: %s", method)
	}
	found := run(t, reg, "find_symbol", map[string]any{"name": "GET /pets"})
	if !strings.Contains(found, operation) || strings.Contains(found, "api/other.yaml") {
		t.Fatalf("incorrect registered search: %s", found)
	}
	parsed := run(t, reg, "get_elements", map[string]any{"path": jsonPath})
	for _, want := range []string{jsonPath + ":paths/%2Fdogs/post", jsonPath + ":schemas/Dog"} {
		if !strings.Contains(parsed, want) {
			t.Fatalf("missing JSON reference %q in %s", want, parsed)
		}
	}
	oversized := run(t, reg, "get_elements", map[string]any{"path": "oversized/openapi.yml"})
	if !strings.Contains(oversized, "byte evidence limit") {
		t.Fatalf("missing bounded read diagnostic: %s", oversized)
	}
	reg.SetWriteGuard(tools.WriteGuard(func(context.Context, string, map[string]any) error { return nil }))
	_, err := reg.Execute(t.Context(), "replace_element", map[string]any{"path": path, "ref": operation, "source": "post: {}"})
	data, readErr := os.ReadFile(filepath.Join(root, path))
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for openapi") || readErr != nil || string(data) != source {
		t.Fatalf("read-only document edit: %v, %v, %q", err, readErr, data)
	}
}
