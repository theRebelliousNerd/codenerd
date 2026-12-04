package world

import (
	"codenerd/internal/core"
	"codenerd/internal/logging"
	"codenerd/internal/testfacts"
	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ElementType defines the semantic type of a code element.
type ElementType string

const (
	ElementFunction  ElementType = "function"
	ElementMethod    ElementType = "method"
	ElementStruct    ElementType = "struct"
	ElementInterface ElementType = "interface"
	ElementType_     ElementType = "type" // Type alias
	ElementConst     ElementType = "const"
	ElementVar       ElementType = "var"
	ElementPackage   ElementType = "package"

	// Mangle (.mg/.dl) elements
	ElementMangleDecl  ElementType = "decl"
	ElementMangleRule  ElementType = "rule"
	ElementMangleFact  ElementType = "fact"
	ElementMangleQuery ElementType = "query"
)

// Visibility defines the visibility of a code element.
type Visibility string

const (
	VisibilityPublic  Visibility = "public"
	VisibilityPrivate Visibility = "private"
	VisibilityUnknown Visibility = "unknown"
)

// ActionType defines the interactive actions available on an element.
type ActionType string

const (
	ActionView         ActionType = "view"
	ActionReplace      ActionType = "replace"
	ActionInsertBefore ActionType = "insert_before"
	ActionInsertAfter  ActionType = "insert_after"
	ActionDelete       ActionType = "delete"
)

// CodeElement represents a semantic unit of code with stable reference.
// Analogous to a DOM element in a browser.
type CodeElement struct {
	// Ref is the stable reference ID (e.g., "fn:context.Compressor.Compress")
	Ref string `json:"ref"`

	// Type is the semantic type (function, method, struct, interface, etc.)
	Type ElementType `json:"type"`

	// File is the source file path
	File string `json:"file"`

	// StartLine and EndLine are 1-indexed inclusive line numbers
	StartLine int `json:"start_line"`
	EndLine   int `json:"end_line"`

	// Signature is the declaration line (e.g., "func (c *Compressor) Compress(...)")
	Signature string `json:"signature"`

	// Body is the full text of the element (for display/editing)
	Body string `json:"body,omitempty"`

	// Parent is the ref of the containing element (e.g., struct for methods)
	Parent string `json:"parent,omitempty"`

	// Visibility is public or private (Go: capitalization)
	Visibility Visibility `json:"visibility"`

	// Actions are the available interactive operations
	Actions []ActionType `json:"actions"`

	// Package is the package name
	Package string `json:"package"`

	// Name is the element's name (without package prefix)
	Name string `json:"name"`
}

// ToFacts converts a CodeElement to Mangle facts.
func (e *CodeElement) ToFacts() []core.Fact {
	facts := make([]core.Fact, 0, 6)

	// code_element(ref, elem_type, file, start_line, end_line)
	facts = append(facts, core.Fact{
		Predicate: "code_element",
		Args:      []any{e.Ref, "/" + string(e.Type), e.File, int64(e.StartLine), int64(e.EndLine)},
	})

	// is_test_function(ref): the test-entrypoint marker test_impact.mg joins
	// against code_element's first argument. It is emitted here -- where the
	// ref is known exactly -- rather than reconstructed downstream, and rides
	// the same ScopeFacts/FileFacts batch as the element facts, so scope
	// replacement retracts it with them (core codeDOMScopePredicates).
	if e.IsTestFunction() {
		facts = append(facts, core.Fact{
			Predicate: "is_test_function",
			Args:      []any{e.Ref},
		})
	}

	// element_signature(ref, signature)
	facts = append(facts, core.Fact{
		Predicate: "element_signature",
		Args:      []any{e.Ref, e.Signature},
	})

	// element_visibility(ref, visibility)
	facts = append(facts, core.Fact{
		Predicate: "element_visibility",
		Args:      []any{e.Ref, "/" + string(e.Visibility)},
	})

	// element_parent(ref, parent_ref) - only if has parent
	if e.Parent != "" {
		facts = append(facts, core.Fact{
			Predicate: "element_parent",
			Args:      []any{e.Ref, e.Parent},
		})
	}

	// code_interactable(ref, action_type) - for each action
	for _, action := range e.Actions {
		facts = append(facts, core.Fact{
			Predicate: "code_interactable",
			Args:      []any{e.Ref, "/" + string(action)},
		})
	}

	return facts
}

func (e CodeElement) factsForCanonicalPath(canonical string) []core.Fact {
	original := e.File
	if codemodel.IsScriptPath(original) {
		e.File = canonical
	}
	return types.RelabelPathArgs(e.ToFacts(), original, canonical)
}

// IsTestFunction reports whether the element is a test entrypoint: a function
// whose name matches the language's test convention in a test file. The file
// rule is the scanner's (fs.go isTestFile); the name rules are the same
// patterns TestDependencyBuilder identifies tests by (test_dependency.go), so
// the Mangle test-impact path and the Go dependency graph agree on what a
// test is. Methods are excluded with the builder: Go test entrypoints are
// always functions, and the builder only keys testFuncs by /function.
func (e *CodeElement) IsTestFunction() bool {
	if e == nil || e.Type != ElementFunction {
		return false
	}
	if !isTestFile(e.File) {
		return false
	}
	return isTestFuncName(e.Name, e.File)
}

// isTestFuncName matches a bare symbol name against the test-entrypoint
// convention for the file's language. Callers pass CodeElement.Name, which the
// parsers set to the unqualified symbol.
func isTestFuncName(name, file string) bool {
	if name == "" {
		return false
	}
	if codemodel.IsScriptPath(file) {
		return tsTestFuncPattern.MatchString(name)
	}
	switch filepath.Ext(file) {
	case ".go":
		for _, prefix := range [...]string{"Test", "Benchmark", "Fuzz", "Example"} {
			if testfacts.GoTestNameHasPrefix(name, prefix) {
				return true
			}
		}
		return false
	case ".py":
		return pyTestFuncPattern.MatchString(name)
	case ".rs":
		return rsTestFuncPattern.MatchString(name)
	}
	return false
}

// CodeElementParser extracts semantic code elements with precise line ranges.
// It delegates to language-specific CodeParsers via ParserFactory.
type CodeElementParser struct {
	// factory delegates parsing to language-specific parsers
	factory *ParserFactory

	// projectRoot for repo-anchored refs
	projectRoot string
}

// NewCodeElementParserWithFactory creates a CodeElementParser with a ParserFactory.
// This is the preferred constructor for polyglot CodeDOM support.
func NewCodeElementParserWithFactory(factory *ParserFactory) *CodeElementParser {
	logging.WorldDebug("Creating CodeElementParser with factory (polyglot mode)")
	return &CodeElementParser{
		factory:     factory,
		projectRoot: factory.ProjectRoot(),
	}
}

// NewCodeElementParserWithRoot creates a CodeElementParser with a project root.
// This creates a default factory with all built-in parsers.
func NewCodeElementParserWithRoot(projectRoot string) *CodeElementParser {
	factory := DefaultParserFactory(projectRoot)
	return NewCodeElementParserWithFactory(factory)
}

// Factory returns the underlying ParserFactory.
func (p *CodeElementParser) Factory() *ParserFactory {
	return p.factory
}

// ParseFile parses a source file and returns all code elements.
// It delegates to the appropriate CodeParser via ParserFactory.
func (p *CodeElementParser) ParseFile(path string) ([]CodeElement, error) {
	start := time.Now()
	logging.WorldDebug("CodeElementParser: parsing file: %s", filepath.Base(path))

	if p.factory == nil {
		return nil, fmt.Errorf("ParserFactory is required but not configured for CodeElementParser")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		logging.Get(logging.CategoryWorld).Error("CodeElementParser: read failed: %s - %v", path, err)
		return nil, err
	}

	if p.factory.HasParser(path) {
		elems, err := p.factory.Parse(path, content)
		if err != nil {
			logging.Get(logging.CategoryWorld).Error("CodeElementParser: factory parse failed: %s - %v", path, err)
			return nil, err
		}
		logging.WorldDebug("CodeElementParser: parsed %s via factory - %d elements in %v",
			filepath.Base(path), len(elems), time.Since(start))
		return elems, nil
	}

	// Mangle special case parsing
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".mg", ".dl", ".mangle":
		elems, err := p.parseMangleFile(path)
		if err != nil {
			logging.Get(logging.CategoryWorld).Error("CodeElementParser: mangle parse failed: %s - %v", path, err)
			return nil, err
		}
		logging.WorldDebug("CodeElementParser: parsed %s - %d mangle elements in %v",
			filepath.Base(path), len(elems), time.Since(start))
		return elems, nil
	}

	return nil, fmt.Errorf("no parser factory registered for file: %s", filepath.Base(path))
}

// extractBody extracts the body text from line range (1-indexed, inclusive).
func extractBody(lines []string, startLine, endLine int) string {
	if startLine < 1 || endLine < startLine || startLine > len(lines) {
		return ""
	}
	if endLine > len(lines) {
		endLine = len(lines)
	}
	return strings.Join(lines[startLine-1:endLine], "\n")
}

// GetElement returns a single element by ref from parsed elements.
func GetElement(elements []CodeElement, ref string) *CodeElement {
	for i := range elements {
		if elements[i].Ref == ref {
			return &elements[i]
		}
	}
	return nil
}

// CodePatterns contains detected patterns in a file.
type CodePatterns struct {
	IsGenerated     bool
	Generator       string // protobuf, openapi, swagger, grpc, wire, ent, sqlc, gqlgen
	GeneratorMarker string
	HasCGo          bool
	BuildTags       []string
	EmbedDirectives []string
	APIClientFuncs  []APIPattern
	APIHandlerFuncs []APIPattern
}

// APIPattern describes an API-related function.
type APIPattern struct {
	Ref      string
	Endpoint string // URL pattern or route
	Method   string // GET, POST, PUT, DELETE, PATCH
}

// DetectCodePatterns analyzes file content for special patterns.
func DetectCodePatterns(content string, elements []CodeElement) CodePatterns {
	patterns := CodePatterns{}

	// Check for generated code markers in a deterministic order (longest/most specific first)
	type markerInfo struct {
		marker string
		gen    string
	}
	generatedMarkers := []markerInfo{
		{"Code generated by protoc-gen-go", "protobuf"},
		{"Code generated by protoc", "protobuf"},
		{"generated by protoc-gen-grpc", "grpc"},
		{"Code generated by entc", "ent"},
		{"Code generated by sqlc", "sqlc"},
		{"generated by Wire", "wire"},
		{"Code generated by gqlgen", "gqlgen"},
		{"Code generated by oapi-codegen", "openapi"},
		{"Code generated by swagger", "swagger"},
		{"DO NOT EDIT", "unknown"},
		{"GENERATED FILE", "unknown"},
		{"This file was autogenerated", "unknown"},
		{"Auto-generated", "unknown"},
	}

	for _, info := range generatedMarkers {
		if strings.Contains(content, info.marker) {
			patterns.IsGenerated = true
			patterns.Generator = info.gen
			patterns.GeneratorMarker = info.marker
			break
		}
	}

	// Check for CGo
	if strings.Contains(content, "import \"C\"") || strings.Contains(content, "/*\n#include") {
		patterns.HasCGo = true
	}

	// Check for build tags (both old and new style)
	lines := strings.SplitSeq(content, "\n")
	for line := range lines {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "// +build "); ok {
			tag := after
			patterns.BuildTags = append(patterns.BuildTags, tag)
		}
		if after, ok := strings.CutPrefix(line, "//go:build "); ok {
			tag := after
			patterns.BuildTags = append(patterns.BuildTags, tag)
		}
		if after, ok := strings.CutPrefix(line, "//go:embed "); ok {
			embed := after
			patterns.EmbedDirectives = append(patterns.EmbedDirectives, embed)
		}
	}

	// Detect API client patterns in function bodies
	httpMethods := []string{"http.Get", "http.Post", "http.Put", "http.Delete", "http.NewRequest"}
	for _, elem := range elements {
		if elem.Type != ElementFunction && elem.Type != ElementMethod {
			continue
		}

		body := elem.Body
		for _, method := range httpMethods {
			if strings.Contains(body, method) {
				apiMethod := "GET"
				if strings.Contains(method, "Post") {
					apiMethod = "POST"
				} else if strings.Contains(method, "Put") {
					apiMethod = "PUT"
				} else if strings.Contains(method, "Delete") {
					apiMethod = "DELETE"
				}
				patterns.APIClientFuncs = append(patterns.APIClientFuncs, APIPattern{
					Ref:    elem.Ref,
					Method: apiMethod,
				})
				break
			}
		}

		// Detect HTTP handlers (common patterns)
		handlerPatterns := []string{
			"http.HandleFunc",
			"mux.HandleFunc",
			"router.GET",
			"router.POST",
			"router.PUT",
			"router.DELETE",
			"e.GET",
			"e.POST", // Echo
			"r.Get",
			"r.Post", // Chi
			"gin.Context",
		}
		for _, hp := range handlerPatterns {
			if strings.Contains(body, hp) {
				patterns.APIHandlerFuncs = append(patterns.APIHandlerFuncs, APIPattern{
					Ref:    elem.Ref,
					Method: "ANY",
				})
				break
			}
		}
	}

	return patterns
}

// ToPatternFacts converts CodePatterns to Mangle facts.
func (p *CodePatterns) ToPatternFacts(file string, elements []CodeElement) []core.Fact {
	var facts []core.Fact

	normalizeHTTPMethodAtom := func(method string) string {
		m := strings.TrimSpace(method)
		m = strings.TrimPrefix(m, "/")
		if m == "" {
			m = "any"
		}
		return "/" + strings.ToLower(m)
	}

	if p.IsGenerated {
		facts = append(facts, core.Fact{
			Predicate: "generated_code",
			Args:      []any{file, "/" + p.Generator, p.GeneratorMarker},
		})
	}

	if p.HasCGo {
		facts = append(facts, core.Fact{
			Predicate: "cgo_code",
			Args:      []any{file},
		})
	}

	for _, tag := range p.BuildTags {
		facts = append(facts, core.Fact{
			Predicate: "build_tag",
			Args:      []any{file, tag},
		})
	}

	for _, embed := range p.EmbedDirectives {
		facts = append(facts, core.Fact{
			Predicate: "embed_directive",
			Args:      []any{file, embed},
		})
	}

	for _, api := range p.APIClientFuncs {
		facts = append(facts, core.Fact{
			Predicate: "api_client_function",
			Args:      []any{api.Ref, api.Endpoint, normalizeHTTPMethodAtom(api.Method)},
		})
	}

	for _, api := range p.APIHandlerFuncs {
		facts = append(facts, core.Fact{
			Predicate: "api_handler_function",
			Args:      []any{api.Ref, api.Endpoint, normalizeHTTPMethodAtom(api.Method)},
		})
	}

	return facts
}
