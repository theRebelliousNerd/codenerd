package codemodel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	sitter "github.com/smacker/go-tree-sitter"
	yamlgrammar "github.com/smacker/go-tree-sitter/yaml"
	"gopkg.in/yaml.v3"
)

const LangOpenAPI = "openapi"

const (
	MaxOpenAPIBytes     = 1 << 20
	maxOpenAPIElements  = 512
	maxOpenAPINameBytes = 512
)

var (
	openAPIVersion    = regexp.MustCompile(`^3\.[01]\.(0|[1-9][0-9]*)$`)
	openAPISchemaName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

type openAPIField struct {
	pair, key, value *sitter.Node
	name             string
}

type openAPIScan struct {
	file *File
	json bool
}

func parseOpenAPI(path, raw string, structure bool) *File {
	if len(raw) > MaxOpenAPIBytes {
		f := newFile(path, LangOpenAPI, "")
		f.openAPIError(nil, fmt.Sprintf("OpenAPI source exceeds the %d-byte evidence limit", MaxOpenAPIBytes))
		return f
	}
	f := newFile(path, LangOpenAPI, Normalize(raw))
	if structure && f.Source != raw {
		f.compiledSource = newCompiledFingerprintSource(raw)
	}
	if !utf8.ValidString(raw) || strings.IndexByte(raw, 0) >= 0 {
		f.openAPIError(nil, "OpenAPI source must be UTF-8 without NUL bytes")
		return f
	}
	scan := openAPIScan{file: f, json: filepath.Ext(path) == ".json"}
	if scan.json && !json.Valid([]byte(raw)) {
		f.openAPIError(nil, "invalid JSON in OpenAPI source")
		return f
	}

	parser := sitter.NewParser()
	defer parser.Close()
	parser.SetLanguage(yamlgrammar.GetLanguage())
	tree, err := parser.ParseCtx(context.Background(), nil, []byte(f.Source))
	if err != nil || tree == nil {
		f.openAPIError(nil, "OpenAPI grammar could not parse source")
		return f
	}
	defer tree.Close()
	root := tree.RootNode()
	if root.HasError() {
		f.openAPIError(openAPIErrorNode(root), "invalid YAML or unsupported OpenAPI source syntax")
		return f
	}
	doc := openAPIOnlyChild(root)
	if doc == nil || doc.Type() != "document" {
		f.openAPIError(root, "OpenAPI source must contain one document")
		return f
	}
	fields := scan.fields(doc)
	version, _ := scan.str(openAPIValue(fields, "openapi"))
	if f.Err == nil && !openAPIVersion.MatchString(version) {
		f.openAPIError(doc, "expected an authored OpenAPI 3.0 or 3.1 version")
	}
	if f.Err != nil {
		return f
	}
	scan.paths(openAPIValue(fields, "paths"))
	if components := openAPIValue(fields, "components"); components != nil && f.Err == nil {
		schemas := openAPIValue(scan.fields(components), "schemas")
		scan.schemas(schemas, strings.HasPrefix(version, "3.1."))
	}
	if f.Err != nil {
		f.Elements = nil
		return f
	}
	sort.Slice(f.Elements, func(i, j int) bool { return f.Elements[i].Start < f.Elements[j].Start })
	f.Parsed = true
	return f
}

func (s openAPIScan) paths(node *sitter.Node) {
	if node == nil {
		return
	}
	for _, path := range s.fields(node) {
		if !strings.HasPrefix(path.name, "/") {
			continue
		}
		item := openAPIPayload(path.value)
		if item == nil || !openAPIIsMap(item) {
			continue // No authored inline Path Item Object.
		}
		for _, op := range s.fields(item) {
			switch op.name {
			case "get", "put", "post", "delete", "options", "head", "patch", "trace":
				if openAPIIsMap(openAPIPayload(op.value)) {
					key := "paths/" + url.QueryEscape(path.name) + "/" + op.name
					s.add(op, key, strings.ToUpper(op.name)+" "+path.name, path.name, KindOpenAPIOperation)
				}
			}
			if s.file.Err != nil {
				return
			}
		}
	}
}

func (s openAPIScan) schemas(node *sitter.Node, booleans bool) {
	if node == nil || s.file.Err != nil {
		return
	}
	for _, schema := range s.fields(node) {
		if !openAPISchemaName.MatchString(schema.name) {
			continue
		}
		body := openAPIPayload(schema.value)
		if openAPIIsMap(body) || booleans && body != nil && body.Type() == "boolean_scalar" {
			s.add(schema, "schemas/"+url.QueryEscape(schema.name), schema.name, "", KindOpenAPISchema)
		}
		if s.file.Err != nil {
			return
		}
	}
}

func (s openAPIScan) add(field openAPIField, key, name, owner string, kind Kind) {
	if len(name) > maxOpenAPINameBytes || strings.ContainsFunc(name, unicode.IsControl) {
		s.file.openAPIError(field.key, "OpenAPI declaration name is outside the supported evidence bounds")
		return
	}
	if len(s.file.Elements) == maxOpenAPIElements {
		s.file.openAPIError(field.key, fmt.Sprintf("OpenAPI source exceeds the %d-entry evidence limit", maxOpenAPIElements))
		return
	}
	f := s.file
	start, end := int(field.pair.StartByte()), int(field.pair.EndByte())
	nameStart, nameEnd := int(field.key.StartByte()), int(field.key.EndByte())
	f.Elements = append(f.Elements, Element{
		Key: key, Name: name, Receiver: owner, Kind: kind, Signature: name,
		Start: start, End: end, UnitStart: start, UnitEnd: end, NameStart: nameStart, NameEnd: nameEnd,
		StartLine: f.LineOf(start), EndLine: f.LineOf(end - 1), DeclLine: f.LineOf(nameStart), Revision: Revision(f.Source[start:end]),
	})
}

func (s openAPIScan) fields(node *sitter.Node) []openAPIField {
	if !openAPIIsMap(node) {
		node = openAPIPayload(node)
	}
	if !openAPIIsMap(node) {
		s.file.openAPIError(node, "expected an authored OpenAPI mapping")
		return nil
	}
	seen := make(map[string]bool)
	var fields []openAPIField
	for i, count := 0, int(node.NamedChildCount()); i < count; i++ {
		pair := node.NamedChild(i)
		if pair.Type() == "comment" {
			continue
		}
		key := pair.ChildByFieldName("key")
		name, ok := s.str(key)
		if !ok || name == "<<" {
			s.file.openAPIError(pair, "OpenAPI mapping keys must be explicit strings without YAML merges")
			return nil
		}
		if seen[name] {
			s.file.openAPIError(key, "duplicate key in authored OpenAPI mapping")
			return nil
		}
		seen[name] = true
		fields = append(fields, openAPIField{pair: pair, key: key, value: pair.ChildByFieldName("value"), name: name})
	}
	return fields
}

func openAPIValue(fields []openAPIField, name string) *sitter.Node {
	for _, field := range fields {
		if field.name == name {
			return field.value
		}
	}
	return nil
}

func (s openAPIScan) str(node *sitter.Node) (string, bool) {
	scalar := openAPIPayload(node)
	if scalar == nil {
		return "", false
	}
	text := s.file.Source[scalar.StartByte():scalar.EndByte()]
	switch scalar.Type() {
	case "string_scalar":
		if !s.json && !strings.ContainsRune(text, '\n') {
			return text, true
		}
	case "double_quote_scalar", "single_quote_scalar":
		if scalar.Type() == "double_quote_scalar" {
			var value string
			if json.Unmarshal([]byte(text), &value) == nil {
				// encoding/json substitutes U+FFFD for unpaired UTF-16
				// surrogates. Accept it only if the YAML scalar decoder
				// also recognizes that exact Unicode spelling.
				if !strings.ContainsRune(value, utf8.RuneError) {
					return value, true
				}
			}
		}
		if s.json && scalar.Type() != "double_quote_scalar" {
			return "", false
		}
		var doc yaml.Node
		if yaml.Unmarshal([]byte(text), &doc) == nil && len(doc.Content) == 1 && doc.Content[0].Tag == "!!str" {
			return doc.Content[0].Value, true
		}
	}
	return "", false
}

func openAPIPayload(node *sitter.Node) *sitter.Node {
	for node != nil {
		switch node.Type() {
		case "document", "flow_node", "block_node", "plain_scalar":
			node = openAPIOnlyChild(node)
		default:
			return node
		}
	}
	return nil
}

func openAPIOnlyChild(node *sitter.Node) *sitter.Node {
	var only *sitter.Node
	for i, count := 0, int(node.NamedChildCount()); i < count; i++ {
		child := node.NamedChild(i)
		switch child.Type() {
		case "comment", "anchor":
			continue // Anchors label inline nodes. Alias references remain opaque.
		}
		if only != nil {
			return nil
		}
		only = child
	}
	return only
}

func openAPIIsMap(node *sitter.Node) bool {
	return node != nil && (node.Type() == "block_mapping" || node.Type() == "flow_mapping")
}

func openAPIErrorNode(node *sitter.Node) *sitter.Node {
	for !node.IsError() && !node.IsMissing() {
		var first *sitter.Node
		for i, count := 0, int(node.ChildCount()); i < count; i++ {
			child := node.Child(i)
			if child.HasError() || child.IsMissing() {
				first = child
				break
			}
		}
		if first == nil {
			break
		}
		node = first
	}
	return node
}

func (f *File) openAPIError(node *sitter.Node, message string) {
	if f.Err != nil {
		return
	}
	offset := 0
	if node != nil {
		offset = int(node.StartByte())
	}
	line := f.LineOf(offset)
	column := offset - f.LineStart(line) + 1
	f.Errors = []SyntaxError{{Line: line, Column: column, Msg: message}}
	f.Err = fmt.Errorf("OpenAPI source at %d:%d: %s", line, column, message)
}
