package codedom

import (
	"context"
	"strings"
	"testing"
)

func TestCompiledDeclarationModelRefusesStructuralEdits(t *testing.T) {
	const source = "class Demo { int value() { return 1; } }\n"
	ctx, path := writeElementFixture(t, "Demo.java", source)
	ref := path + ":Demo.value"
	const unavailable = "structural edits are unavailable for java"
	cases := []struct {
		name    string
		execute func(context.Context, map[string]any) (string, error)
		args    map[string]any
	}{
		{"edit", executeEditElement, map[string]any{"path": path, "ref": ref, "old": "return 1;", "new": "return 2;"}},
		{"noop edit", executeEditElement, map[string]any{"path": path, "ref": ref, "old": "return 1;", "new": "return 1;"}},
		{"replace", executeReplaceElement, map[string]any{"path": path, "ref": ref, "source": "int value() { return 2; }"}},
		{"insert", executeInsertElement, map[string]any{"path": path, "anchor": "end", "source": "class Other {}"}},
		{"delete", executeDeleteElement, map[string]any{"path": path, "ref": ref}},
		{"create", executeCreateFile, map[string]any{"path": "New.java", "source": "class New {}"}},
		{"repoint", executeRepoint, map[string]any{"from": ref, "to": path + ":Demo.other"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := tc.execute(ctx, tc.args); err == nil || !strings.Contains(err.Error(), unavailable) {
				t.Fatalf("operation missed capability gate: result %q, error %v", got, err)
			}
		})
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("read-only declaration changed: %v, %v", file, err)
	}
	if _, err := loadFile(ctx, "New.java"); err == nil {
		t.Fatal("create_file wrote an unsupported file")
	}
}

func TestCompiledLookupPreservesAnOwnerMatchingTheDirectory(t *testing.T) {
	ctx, path := writeElementFixture(t, "service/demo.rs", "mod service { fn handle() -> usize { 21 } fn sibling() {} }\n")
	answer, err := executeGetElement(ctx, map[string]any{"path": path, "ref": "service.handle"})
	if err != nil || !strings.Contains(answer, "fn handle() -> usize { 21 }") || strings.Contains(answer, "sibling") {
		t.Fatalf("qualified declaration lookup = %q, %v", answer, err)
	}
}

func TestRubyDeclarationModelRefusesStructuralEdits(t *testing.T) {
	const source = "class Demo\n  def value = 1\nend\n"
	ctx, path := writeElementFixture(t, "Demo.rb", source)
	ref := path + ":Demo.value"
	_, err := executeReplaceElement(ctx, map[string]any{"path": path, "ref": ref, "source": "def value = 2"})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for ruby") {
		t.Fatalf("expected read-only Ruby declaration error, got %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("rejected structural edit changed the source: %v, %v", file, err)
	}
}

func TestPHPDeclarationModelRefusesStructuralEdits(t *testing.T) {
	const source = "<?php namespace App; class Demo { function value() { return 1; } }\n"
	ctx, path := writeElementFixture(t, "Demo.php", source)
	ref := path + ":App.Demo.value"
	_, err := executeReplaceElement(ctx, map[string]any{"path": path, "ref": ref, "source": "function value() { return 2; }"})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for php") {
		t.Fatalf("expected read-only PHP declaration error, got %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("rejected structural edit changed the source: %v, %v", file, err)
	}
}

func TestBashDeclarationModelRefusesStructuralEdits(t *testing.T) {
	const source = "prepare() { :; }\n"
	ctx, path := writeElementFixture(t, "tasks.bash", source)
	_, err := executeReplaceElement(ctx, map[string]any{"path": path, "ref": path + ":prepare", "source": "prepare() { true; }"})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for bash") {
		t.Fatalf("expected read-only Bash declaration error, got %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("rejected structural edit changed the source: %v, %v", file, err)
	}
}

func TestLuaDeclarationModelRefusesStructuralEdits(t *testing.T) {
	const source = "function Service:read() return 1 end\n"
	ctx, path := writeElementFixture(t, "service.lua", source)
	ref := path + ":Service:read"
	_, err := executeReplaceElement(ctx, map[string]any{"path": path, "ref": ref, "source": "function Service:read() return 2 end"})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for lua") {
		t.Fatalf("expected read-only Lua declaration error, got %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("rejected structural edit changed source: %v, %v", file, err)
	}
}

func TestScalaDeclarationModelRefusesStructuralEdits(t *testing.T) {
	const source = "package demo\nobject Service { def read(): Int = 1 }\n"
	ctx, path := writeElementFixture(t, "service.scala", source)
	ref := path + ":demo.Service#object.read"
	_, err := executeReplaceElement(ctx, map[string]any{"path": path, "ref": ref, "source": "def read(): Int = 2"})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for scala") {
		t.Fatalf("expected read-only Scala declaration error, got %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("rejected structural edit changed source: %v, %v", file, err)
	}
}

func TestRDeclarationModelRefusesStructuralEdits(t *testing.T) {
	const source = "(function(x) x + 1) -> calculate\n"
	ctx, path := writeElementFixture(t, "tasks.R", source)
	_, err := executeReplaceElement(ctx, map[string]any{"path": path, "ref": path + ":calculate", "source": "(function(x) x + 2) -> calculate"})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for r") {
		t.Fatalf("expected read-only R declaration error, got %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("rejected structural edit changed source: %v, %v", file, err)
	}
}

func TestPowerShellDeclarationModelRefusesStructuralEdits(t *testing.T) {
	const source = "function Prepare-Task {}\r\n"
	ctx, path := writeElementFixture(t, "tasks.ps1", source)
	_, err := executeReplaceElement(ctx, map[string]any{"path": path, "ref": path + ":Prepare-Task", "source": "function Preview-Task {}"})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for powershell") {
		t.Fatalf("expected read-only PowerShell declaration error, got %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("rejected structural edit changed source: %v, %v", file, err)
	}
}

func TestNPMManifestRefusesStructuralEdits(t *testing.T) {
	const source = `{"scripts":{"test":"original"}}`
	ctx, path := writeElementFixture(t, "package.json", source)
	_, err := executeReplaceElement(ctx, map[string]any{
		"path": path, "ref": "scripts.test", "source": `"test":"replacement"`,
	})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for npm_manifest") {
		t.Fatalf("expected read-only manifest declaration error, got %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("rejected structural edit changed source: %v, %v", file, err)
	}
}

func TestGraphQLDeclarationModelRefusesStructuralEdits(t *testing.T) {
	const source = "type Query { list: [String!]! }\n"
	ctx, path := writeElementFixture(t, "schema.graphql", source)
	_, err := executeReplaceElement(ctx, map[string]any{"path": path, "ref": "Query", "source": "type Query { price: Int }"})
	if err == nil || !strings.Contains(err.Error(), "structural edits are unavailable for graphql") {
		t.Fatalf("expected read-only GraphQL declaration error, got %v", err)
	}
	file, err := loadFile(ctx, path)
	if err != nil || string(file.data) != source {
		t.Fatalf("rejected structural edit changed source: %v, %v", file, err)
	}
}
