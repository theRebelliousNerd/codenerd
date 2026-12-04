package codemodel

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestOpenAPIAuthoredOperationsAndSchemas(t *testing.T) {
	yamlSource := "# header\r\n---\r\nopenapi: 3.1.0\r\n" +
		"info: {title: Pets, version: '1'}\r\n" +
		"paths:\r\n  \"\\u002Fpets/{id}\":\r\n    get:\r\n" +
		"      operationId: fetchPet\r\n      responses: {'200': {description: OK}}\r\n" +
		"    post: {responses: {'200': {description: OK}}}\r\n" +
		"    parameters: []\r\n  /external: {$ref: 'https://example.invalid/path.yaml'}\r\n" +
		"components:\r\n  schemas:\r\n    \"P\\u0065t\":\r\n      type: object\r\n      properties: {get: {type: string}}\r\n" +
		"    Any: true\r\n    Ref: {$ref: 'https://example.invalid/schema.yaml'}\r\n" +
		"webhooks: {ignored: {get: {}}}\r\n"
	jsonSource := "{\r\n  \"openapi\":\"3.0.3\",\"info\":{\"title\":\"Pets\",\"version\":\"1\"},\r\n" +
		"  \"paths\":{\"\\u002Fpets/{id}\":{\"get\":{\"responses\":{\"200\":{\"description\":\"OK\"}}},\"post\":{},\"parameters\":[]}},\r\n" +
		"  \"components\":{\"schemas\":{\"P\\u0065t\":{\"type\":\"object\"},\"Ref\":{\"$ref\":\"other.yaml#/External\"}}}\r\n}"
	for _, tc := range []struct {
		path, source string
		booleans     bool
	}{
		{"api/openapi.yaml", yamlSource, true}, {"api/openapi.json", jsonSource, false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			var oracle struct {
				OpenAPI    string                    `json:"openapi" yaml:"openapi"`
				Paths      map[string]map[string]any `json:"paths" yaml:"paths"`
				Components struct {
					Schemas map[string]any `json:"schemas" yaml:"schemas"`
				} `json:"components" yaml:"components"`
			}
			decode := yaml.Unmarshal
			if strings.HasSuffix(tc.path, ".json") {
				decode = json.Unmarshal
			}
			if err := decode([]byte(tc.source), &oracle); err != nil {
				t.Fatal(err)
			}
			f, ok := ParseRootForStructure(tc.path, "", "", tc.source)
			if !ok || !f.Parsed || f.Source != Normalize(tc.source) {
				t.Fatalf("document parse: %v, %+v", ok, f)
			}
			want := []struct {
				key, name, nameSource string
				kind                  Kind
			}{
				{"paths/%2Fpets%2F%7Bid%7D/get", "GET /pets/{id}", "get", KindOpenAPIOperation},
				{"paths/%2Fpets%2F%7Bid%7D/post", "POST /pets/{id}", "post", KindOpenAPIOperation},
				{"schemas/Pet", "Pet", `"P\u0065t"`, KindOpenAPISchema},
				{"schemas/Ref", "Ref", "Ref", KindOpenAPISchema},
			}
			if tc.booleans {
				want = append(want, struct {
					key, name, nameSource string
					kind                  Kind
				}{"schemas/Any", "Any", "Any", KindOpenAPISchema})
			}
			if len(f.Elements) != len(want) {
				t.Fatalf("elements: %+v", f.Elements)
			}
			for _, w := range want {
				el := f.Element(w.key)
				if el == nil || el.Name != w.name || el.Kind != w.kind || el.Revision != Revision(f.Text(el)) {
					t.Fatalf("expected %v, got %#v", w, el)
				}
				nameSource := w.nameSource
				if !tc.booleans && !strings.HasPrefix(nameSource, `"`) {
					nameSource = `"` + nameSource + `"`
				}
				if got := f.Source[el.NameStart:el.NameEnd]; got != nameSource || !strings.HasPrefix(f.Text(el), nameSource) {
					t.Fatalf("unexpected authored range for %s: %q / %q", w.key, got, f.Text(el))
				}
				if el.Kind == KindOpenAPIOperation {
					method, route, _ := strings.Cut(el.Name, " ")
					if _, exists := oracle.Paths[route][strings.ToLower(method)]; !exists {
						t.Fatalf("operation absent from reference parser: %s", el.Name)
					}
				} else if _, exists := oracle.Components.Schemas[el.Name]; !exists {
					t.Fatalf("schema absent from reference parser: %s", el.Name)
				}
			}
		})
	}
}

func TestOpenAPIFailsClosedOnUnsafeProjectionShape(t *testing.T) {
	for _, tc := range []struct{ name, path, source, message string }{
		{"not openapi", "openapi.yaml", "swagger: '2.0'\npaths: {/pets: {get: {}}}", "OpenAPI 3.0 or 3.1"},
		{"multiple documents", "openapi.yml", "openapi: 3.1.0\npaths: {/pets: {get: {}}}\n---\nopenapi: 3.1.0", "one document"},
		{"strict json", "openapi.json", `{"openapi":"3.1.0","paths":{"/pets":{"get":{}}},}`, "invalid JSON"},
		{"invalid yaml", "openapi.yml", "openapi: 3.1.0\npaths: {/pets: {get: {}}", "invalid YAML"},
		{"duplicate version", "openapi.yaml", "openapi: 3.1.0\n\"openapi\": 3.0.3\npaths: {/pets: {get: {}}}", "duplicate key"},
		{"duplicate decoded method", "openapi.json", `{"openapi":"3.1.0","paths":{"/pets":{"get":{},"g\u0065t":{}}}}`, "duplicate key"},
		{"duplicate decoded YAML route", "openapi.yaml", "openapi: 3.1.0\npaths:\n  /pets: {get: {}}\n  \"\\u002Fpets\": {post: {}}\n", "duplicate key"},
		{"merge", "openapi.yaml", "openapi: 3.1.0\nx-routes: &routes {/hidden: {get: {}}}\npaths: {<<: *routes, /authored: {post: {}}}", "without YAML merges"},
		{"large source", "openapi.json", strings.Repeat(" ", MaxOpenAPIBytes+1), "byte evidence limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ok := Parse(tc.path, tc.source)
			if !ok || f.Parsed || f.Err == nil || !strings.Contains(f.Err.Error(), tc.message) || len(f.Elements) > 0 {
				t.Fatalf("unexpected model: %+v", f)
			}
		})
	}
	for _, path := range []string{"unrelated.yaml", "unrelated.yml", "other.json", "swagger.yaml", "openapi.yaml.bak"} {
		if _, ok := Parse(path, "openapi: 3.1.0"); ok {
			t.Fatalf("admitted unrelated file %q", path)
		}
	}
}

func TestOpenAPIAuthoredAnchorsDoNotExpandAliases(t *testing.T) {
	const source = "openapi: 3.1.0\n" +
		"paths:\n  /one: &item {get: &op {}}\n  /two: *item\n  /three: {post: *op}\n" +
		"components: {schemas: {One: &schema {type: object}, Two: *schema}}\n"
	f, ok := Parse("openapi.yaml", source)
	if !ok || !f.Parsed || len(f.Elements) != 2 {
		t.Fatalf("anchored model: %+v", f)
	}
	for _, key := range []string{"paths/%2Fone/get", "schemas/One"} {
		if el := f.Element(key); el == nil || !strings.Contains(f.Text(el), "&") {
			t.Fatalf("missing explicitly authored declaration %s: %+v", key, el)
		}
	}
}

func TestOpenAPIDeclarationCountBound(t *testing.T) {
	var source strings.Builder
	source.WriteString("openapi: 3.1.0\npaths:\n")
	for i := range maxOpenAPIElements + 1 {
		fmt.Fprintf(&source, "  /route%d: {get: {}}\n", i)
	}
	f, ok := Parse("openapi.yaml", source.String())
	if !ok || f.Parsed || f.Err == nil || !strings.Contains(f.Err.Error(), "entry evidence limit") || len(f.Elements) != 0 {
		t.Fatalf("unbounded projection: parsed=%v, err=%v, count=%d", f.Parsed, f.Err, len(f.Elements))
	}
}
