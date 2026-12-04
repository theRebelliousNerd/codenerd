package codedom

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"codenerd/internal/logging"
	"codenerd/internal/projectdoc"
	"codenerd/internal/tools"
	"codenerd/internal/world/codemodel"
)

// CodeElement is one declaration as the read and search codecs and the
// holographic outline see it: a name, a kind and a line span.
type CodeElement struct {
	Name      string `json:"name"`
	Type      string `json:"type"` // function, method, struct, interface, type, const, var, class, ...
	File      string `json:"file"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	// DeclLine is the line of the declaration keyword, after any doc comment
	// StartLine includes.
	DeclLine  int    `json:"decl_line"`
	Signature string `json:"signature,omitempty"`
}

// Regex extractors for the languages CodeDOM has no element model for. Go and
// Mangle never come through here: they are parsed (codemodel), and the four Go
// regexes that used to serve get_elements -- no body, no doc, no const or var
// -- are gone.
var (
	pyPatterns = map[string]*regexp.Regexp{
		"function": regexp.MustCompile(`^def\s+(\w+)\s*\(`),
		"class":    regexp.MustCompile(`^class\s+(\w+)`),
		"method":   regexp.MustCompile(`^\s+def\s+(\w+)\s*\(`),
	}

	jsPatterns = map[string]*regexp.Regexp{
		"function": regexp.MustCompile(`^(?:export\s+)?(?:async\s+)?function\s+(\w+)\s*\(`),
		"class":    regexp.MustCompile(`^(?:export\s+)?class\s+(\w+)`),
		"method":   regexp.MustCompile(`^\s+(?:async\s+)?(\w+)\s*\([^)]*\)\s*\{`),
		"arrow":    regexp.MustCompile(`^(?:export\s+)?(?:const|let|var)\s+(\w+)\s*=\s*(?:async\s+)?\(`),
	}

	javaPatterns = map[string]*regexp.Regexp{
		"class":     regexp.MustCompile(`^(?:public\s+)?(?:abstract\s+)?class\s+(\w+)`),
		"interface": regexp.MustCompile(`^(?:public\s+)?interface\s+(\w+)`),
		"method":    regexp.MustCompile(`^\s+(?:public|private|protected)?\s*(?:static\s+)?(?:\w+\s+)+(\w+)\s*\(`),
	}

	rsPatterns = map[string]*regexp.Regexp{
		"function": regexp.MustCompile(`^(?:pub\s+)?fn\s+(\w+)`),
		"struct":   regexp.MustCompile(`^(?:pub\s+)?struct\s+(\w+)`),
		"impl":     regexp.MustCompile(`^impl\s+(?:<[^>]+>\s+)?(\w+)`),
		"trait":    regexp.MustCompile(`^(?:pub\s+)?trait\s+(\w+)`),
	}

	cppPatterns = map[string]*regexp.Regexp{
		"function": regexp.MustCompile(`^(?:\w+\s+)+(\w+)\s*\([^)]*\)\s*\{?$`),
		"class":    regexp.MustCompile(`^class\s+(\w+)`),
		"struct":   regexp.MustCompile(`^struct\s+(\w+)`),
	}

	genericPatterns = map[string]*regexp.Regexp{
		"function": regexp.MustCompile(`(?:function|func|def|fn)\s+(\w+)`),
		"class":    regexp.MustCompile(`class\s+(\w+)`),
	}
)

// ElementsFromSource returns the declarations of source text the caller
// already holds, from the element model when CodeDOM parses the language
// (including the compiled-language declaration models) and from the per-language
// regexes otherwise (Markdown included, see below).
//
// It takes the text rather than a path so the observation codec can project
// exactly the bytes it observed: a helper that went back to disk would let the
// projection describe a file that had changed since the search ran.
func ElementsFromSource(path, content string) []CodeElement {
	// Markdown has an element model (sections) for the element verbs, but the
	// read, search and outline codecs list declarations; a document's headings
	// are not that, and they keep the line-pattern listing they always had.
	if codemodel.IsMarkdownPath(path) {
		return regexElements(path, content)
	}
	if f, ok := codemodel.Parse(path, content); ok {
		out := make([]CodeElement, 0, len(f.Elements))
		for _, e := range f.Elements {
			if e.Kind == codemodel.KindHeader || e.Kind == codemodel.KindSyntaxError || e.Kind == codemodel.KindFunctionSignature {
				continue
			}
			out = append(out, CodeElement{
				Name: e.Key, Type: string(e.Kind), File: path,
				StartLine: e.StartLine, EndLine: e.EndLine, DeclLine: e.DeclLine,
				Signature: e.Signature,
			})
		}
		return out
	}
	return regexElements(path, content)
}

// regexElements is the line-pattern extractor for languages with no model.
func regexElements(path, content string) []CodeElement {
	var lines []string
	if content != "" {
		lines = strings.Split(content, "\n")
		// A trailing newline yields an empty last element that is not a line.
		if strings.HasSuffix(content, "\n") && len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		for i, l := range lines {
			lines[i] = strings.TrimSuffix(l, "\r")
		}
	}

	ext := ""
	if dot := strings.LastIndex(path, "."); dot != -1 {
		ext = strings.ToLower(path[dot+1:])
	}

	var patterns map[string]*regexp.Regexp
	switch ext {
	case "py":
		patterns = pyPatterns
	case "js", "ts", "jsx", "tsx":
		patterns = jsPatterns
	case "java", "kt", "scala":
		patterns = javaPatterns
	case "rs":
		patterns = rsPatterns
	case "c", "cpp", "cc", "cxx", "h", "hpp":
		patterns = cppPatterns
	default:
		patterns = genericPatterns
	}

	// Pattern names iterate sorted: two patterns can match one line (the
	// C++ function pattern is broad enough to fire alongside class/struct),
	// and map order would shuffle those elements run to run.
	typeNames := make([]string, 0, len(patterns))
	for elemType := range patterns {
		typeNames = append(typeNames, elemType)
	}
	sort.Strings(typeNames)

	isPy := ext == "py"
	_, hasMethod := patterns["method"]
	isBrace := hasMethod && !isPy

	type pyScope struct {
		name    string
		indent  int
		isClass bool
	}
	var pyStack []pyScope
	braceDepth := 0
	type braceScope struct {
		name  string
		depth int
	}
	var braceStack []braceScope
	pyClassRe := regexp.MustCompile(`^\s*class\s+(\w+)`)
	pyDefRe := regexp.MustCompile(`^\s*def\s+(\w+)\s*\(`)
	braceClassRe := regexp.MustCompile(`^\s*(?:export\s+)?(?:public\s+)?(?:abstract\s+)?class\s+(\w+)`)

	var elements []CodeElement
	for idx, line := range lines {
		var pyEnclosing string
		if isPy {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				curIndent := indentLevel(line)
				for len(pyStack) > 0 && curIndent <= pyStack[len(pyStack)-1].indent {
					pyStack = pyStack[:len(pyStack)-1]
				}
				if len(pyStack) > 0 && pyStack[len(pyStack)-1].isClass {
					pyEnclosing = pyStack[len(pyStack)-1].name
				}
			}
		}
		if isBrace {
			for len(braceStack) > 0 && braceStack[len(braceStack)-1].depth >= braceDepth {
				braceStack = braceStack[:len(braceStack)-1]
			}
		}
		for _, elemType := range typeNames {
			matches := patterns[elemType].FindStringSubmatch(line)
			if matches == nil {
				continue
			}
			startLine := idx + 1
			endLine := findBraceEndLine(lines, idx)
			if isPy {
				endLine = findPythonEndLine(lines, idx)
			}
			name := matches[1]
			if isPy && elemType == "method" && pyEnclosing != "" {
				name = pyEnclosing + "." + name
			}
			if isBrace && elemType == "method" && len(braceStack) > 0 {
				name = braceStack[len(braceStack)-1].name + "." + name
			}
			elements = append(elements, CodeElement{
				Name: name, Type: elemType, File: path,
				StartLine: startLine, EndLine: endLine, DeclLine: startLine,
				Signature: strings.TrimSpace(line),
			})
		}
		if isPy {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				curIndent := indentLevel(line)
				if m := pyClassRe.FindStringSubmatch(line); m != nil {
					pyStack = append(pyStack, pyScope{name: m[1], indent: curIndent, isClass: true})
				} else if m := pyDefRe.FindStringSubmatch(line); m != nil {
					pyStack = append(pyStack, pyScope{name: m[1], indent: curIndent, isClass: false})
				}
			}
		}
		if isBrace {
			if m := braceClassRe.FindStringSubmatch(line); m != nil {
				braceStack = append(braceStack, braceScope{name: m[1], depth: braceDepth})
			}
			braceDepth += braceNetChange(line)
		}
	}
	return elements
}

func braceNetChange(line string) int {
	inSingle, inDouble, inBacktick, escaped := false, false, false, false
	delta := 0
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inSingle || inDouble || inBacktick {
			switch {
			case c == '\\':
				escaped = true
			case inSingle && c == '\'':
				inSingle = false
			case inDouble && c == '"':
				inDouble = false
			case inBacktick && c == '`':
				inBacktick = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '`':
			inBacktick = true
		case '/':
			if i+1 < len(line) && line[i+1] == '/' {
				i = len(line)
			}
		case '{':
			delta++
		case '}':
			delta--
		}
	}
	return delta
}

// findBraceEndLine computes the end line for brace-based languages by counting
// braces from the declaration line until they balance. Braces inside string
// literals (", ', `), rune literals and comments (//, /* */) are ignored.
func findBraceEndLine(lines []string, startIdx int) int {
	depth := 0
	opened := false
	inBlockComment := false
	inBacktick := false

	for i := startIdx; i < len(lines); i++ {
		line := lines[i]
		inDouble := false
		inSingle := false
		j := 0
		for j < len(line) {
			c := line[j]
			switch {
			case inBlockComment:
				if c == '*' && j+1 < len(line) && line[j+1] == '/' {
					inBlockComment = false
					j += 2
					continue
				}
			case inSingle || inDouble:
				if c == '\\' {
					j += 2
					continue
				}
				if (inSingle && c == '\'') || (inDouble && c == '"') {
					inSingle, inDouble = false, false
				}
			case inBacktick:
				if c == '`' {
					inBacktick = false
				}
			case c == '/' && j+1 < len(line) && line[j+1] == '/':
				j = len(line)
				continue
			case c == '/' && j+1 < len(line) && line[j+1] == '*':
				inBlockComment = true
				j += 2
				continue
			case c == '"':
				inDouble = true
			case c == '\'':
				inSingle = true
			case c == '`':
				inBacktick = true
			case c == '{':
				depth++
				opened = true
			case c == '}':
				depth--
				if opened && depth == 0 {
					return i + 1
				}
				if depth < 0 {
					depth = 0
				}
			}
			j++
		}
	}
	if !opened {
		return startIdx + 1
	}
	return len(lines)
}

// indentLevel returns the number of leading spaces/tabs of a line.
func indentLevel(line string) int {
	count := 0
	for _, ch := range line {
		if ch != ' ' && ch != '\t' {
			break
		}
		count++
	}
	return count
}

// findPythonEndLine computes the end line for Python by indentation: the
// element ends at the last line more indented than the declaration.
func findPythonEndLine(lines []string, startIdx int) int {
	if startIdx < 0 || startIdx >= len(lines) {
		return startIdx + 1
	}
	baseIndent := indentLevel(lines[startIdx])
	endIdx := startIdx
	for i := startIdx + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if indentLevel(lines[i]) <= baseIndent {
			break
		}
		endIdx = i
	}
	return endIdx + 1
}

// =============================================================================
// get_elements / get_element
// =============================================================================

// GetElementsTool lists every element of a file.
func GetElementsTool() *tools.Tool {
	return &tools.Tool{
		Name:          "get_elements",
		AltCategories: []tools.ToolCategory{tools.CategoryReview, tools.CategoryGeneral},
		Description: "List source elements with their line spans, kinds, refs, revisions and signatures. Go, Mangle, Python, TypeScript/TSX and JavaScript/JSX support structural reads and edits. Markdown exposes sections, fences and tables. Java supports revision-bound method body replacement with replace_element body_only=true. The same mode replaces declaration-only blocks of qualified CSS rules. " +
			"Read-only projections include declarations in C, C++, C#, Rust, Ruby, PHP, Swift, Kotlin, Bash, Lua, Scala, R and PowerShell, named SQL and GraphQL schema declarations, OpenAPI 3.0/3.1 operations and schemas in openapi.yaml, openapi.yml and openapi.json, authored HTML tags, CSS at-rules, Vue component blocks, Svelte script, style and markup regions, Astro frontmatter and authored tags, and npm scripts and dependency entries in package.json. Pass a listed ref to get_element to inspect its source. A partial parse includes diagnostics.",
		Category: tools.CategoryCode,
		Priority: 80,
		Effect:   tools.EffectRead,
		Execute:  executeGetElements,
		Schema: tools.ToolSchema{
			Required: []string{"path"},
			Properties: map[string]tools.Property{
				"path": {Type: "string", Description: "Workspace-relative file path"},
				"kind": {Type: "string", Description: "Optional element kind as printed in the listing, e.g. function, component, section, table, html_element, css_rule, vue_script, svelte_element, astro_frontmatter, openapi_operation, npm_dependency or syntax_error"},
			},
		},
	}
}

// loadedFile is one file read for an element tool.
type loadedFile struct {
	abs, rel string
	data     []byte
}

func loadFile(ctx context.Context, rawPath string) (*loadedFile, error) {
	if strings.TrimSpace(rawPath) == "" {
		return nil, fmt.Errorf("path is required")
	}
	// Contained like every other file tool: an uncontained read here is an
	// arbitrary file disclosure, since get_element returns file contents.
	abs, err := tools.ResolveWorkspacePath(ctx, "", rawPath)
	if err != nil {
		return nil, err
	}
	rel := tools.WorkspaceDisplayPath(ctx, abs)
	if tools.IsSecretPath(rel) {
		return nil, fmt.Errorf("%s is a secret file (execution.secret_paths); its contents are never read", rel)
	}
	var data []byte
	lang := codemodel.LanguageOf(rel)
	if limit := codemodel.NamedDeclarationByteLimit(lang); limit > 0 {
		if lang == codemodel.LangOpenAPI {
			info, statErr := os.Stat(abs)
			if statErr != nil {
				return nil, statErr
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("OpenAPI evidence requires a regular file")
			}
		}
		file, openErr := os.Open(abs)
		if openErr != nil {
			return nil, openErr
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, limit+1))
	} else {
		data, err = projectdoc.ReadFileForTool(abs)
	}
	if err != nil {
		return nil, err
	}
	return &loadedFile{abs: abs, rel: rel, data: data}, nil
}

func executeGetElements(ctx context.Context, args map[string]any) (string, error) {
	rawPath, _ := args["path"].(string)
	lf, err := loadFile(ctx, rawPath)
	if err != nil {
		return "", err
	}
	kind, _ := args["kind"].(string)
	kind = strings.TrimSpace(kind)

	model, ok := codemodel.Parse(lf.rel, string(lf.data))
	if !ok {
		return regexElementList(lf, kind), nil
	}
	refs := canonicalRefs(ctx, lf.rel, model)

	var sb strings.Builder
	fmt.Fprintf(&sb, "elements of %s (%s", lf.rel, model.Language)
	if model.Package != "" {
		fmt.Fprintf(&sb, ", package %s", model.Package)
	}
	if model.BuildConstraint != "" {
		fmt.Fprintf(&sb, ", //go:build %s", model.BuildConstraint)
	}
	if codemodel.NamedDeclarationByteLimit(model.Language) == 0 || model.Source != "" {
		fmt.Fprintf(&sb, ", %d lines", model.LineCount())
	}
	if model.Language == codemodel.LangAstro && !model.Parsed {
		sb.WriteString(", source structure withheld):\n")
		for _, se := range model.Errors {
			fmt.Fprintf(&sb, "-- source parser diagnostic at line %d:%d: %s\n", se.Line, se.Column, se.Msg)
		}
		return sb.String(), nil
	}
	if model.Language == codemodel.LangAstro {
		sb.WriteString(", source inventory):\n")
	} else if model.Parsed {
		if model.Language == codemodel.LangVue {
			sb.WriteString(", block boundaries scanned):\n")
		} else {
			sb.WriteString(", parses):\n")
		}
	} else {
		sb.WriteString(", DOES NOT PARSE):\n")
		for _, se := range model.Errors {
			fmt.Fprintf(&sb, "-- syntax error at line %d:%d: %s\n", se.Line, se.Column, se.Msg)
		}
	}
	var rows []string
	for i := range model.Elements {
		e := &model.Elements[i]
		if kind != "" && !strings.EqualFold(kind, displayedKind(e)) {
			continue
		}
		rows = append(rows, symbolRow(symbolOf(lf.rel, e, refs)))
	}
	if len(rows) == 0 {
		sb.WriteString("none")
		if kind != "" {
			sb.WriteString(" of kind " + kind)
		}
		sb.WriteString("\n" + tools.StructuralNoRows + "\n")
	}
	for _, r := range rows {
		sb.WriteString(r + "\n")
	}
	if !model.Parsed {
		label := model.Language + " declaration"
		switch model.Language {
		case codemodel.LangSvelte:
			label = "Svelte source"
		case codemodel.LangVue:
			label = "Vue block"
		case codemodel.LangOpenAPI:
			label = "OpenAPI declaration"
		case codemodel.LangSQL:
			label = "SQL declaration"
		case codemodel.LangHTML:
			label = "HTML source"
		case codemodel.LangPython:
			label = "Python declaration"
		}
		switch model.Language {
		case codemodel.LangGraphQL:
			sb.WriteString("-- GraphQL schema declarations unavailable. SDL and executable documents are parsed separately.\n")
		case codemodel.LangNPMManifest:
			sb.WriteString("-- package manifest declarations unavailable\n")
		default:
			fmt.Fprintf(&sb, "-- %d rows, partial %s evidence\n", len(rows), label)
		}
		sb.WriteString(lastGoodNote(ctx, lf.rel, model))
		if !codemodel.IsDeclarationOnlyLang(model.Language) {
			for i := range model.Elements {
				e := &model.Elements[i]
				if e.Kind == codemodel.KindSyntaxError {
					fmt.Fprintf(&sb, "-- repair: inspect %s with get_element and replace that region with replace_element.\n", RefOf(lf.rel, e, refs))
					break
				}
			}
		}
	} else if model.Language == codemodel.LangNPMManifest && len(rows) > 0 {
		fmt.Fprintf(&sb, "-- %d written npm entries\n", len(rows))
	} else if len(rows) > 0 {
		fmt.Fprintf(&sb, "-- %d rows, complete\n", len(rows))
	}
	logging.Tools("get_elements completed: %s (%d elements, parsed=%v)", lf.rel, len(rows), model.Parsed)
	return sb.String(), nil
}

// lastGoodNote lists the declarations the last clean parse had that the
// broken file no longer shows, from the index when one is registered.
func lastGoodNote(ctx context.Context, rel string, model *codemodel.File) string {
	provider := optionalStructureProvider()
	if provider == nil {
		return ""
	}
	st, err := provider.FileStatus(ctx, rel)
	if err != nil || len(st.LastGood) == 0 {
		return ""
	}
	var missing []string
	for _, s := range st.LastGood {
		if model.Element(s.Key) == nil {
			missing = append(missing, fmt.Sprintf("%s (was lines %d-%d)", s.Key, s.StartLine, s.EndLine))
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return "-- the last clean parse also had: " + strings.Join(missing, ", ") + "\n"
}

func regexElementList(lf *loadedFile, kind string) string {
	elements := ElementsFromSource(lf.abs, string(lf.data))
	var sb strings.Builder
	fmt.Fprintf(&sb, "elements of %s (no parser for this language; spans are from line patterns and not editable by ref):\n", lf.rel)
	n := 0
	for _, e := range elements {
		if kind != "" && !strings.EqualFold(kind, e.Type) {
			continue
		}
		n++
		fmt.Fprintf(&sb, "%s:%d-%d  %s  %s  %s\n", lf.rel, e.StartLine, e.EndLine, e.Type, e.Name, e.Signature)
	}
	if n == 0 {
		sb.WriteString("none\n" + tools.StructuralNoRows + "\n")
	} else {
		fmt.Fprintf(&sb, "-- %d rows, complete\n", n)
	}
	return sb.String()
}

// canonicalRefs asks the index for the workspace refs of a file's elements,
// so the refs printed here are the ones every other tool resolves. Without
// an index (a bare registry, a file outside the walk), refs are derived from
// the path alone.
func canonicalRefs(ctx context.Context, rel string, model *codemodel.File) map[string]string {
	if codemodel.IsDeclarationOnlyLang(model.Language) {
		// The compiler-independent declaration model uses file-scoped keys.
		// A world refresh cannot change their spelling.
		return nil
	}
	if provider := optionalStructureProvider(); provider != nil {
		if refs, err := provider.CanonicalRefs(ctx, rel); err == nil && len(refs) > 0 {
			return refs
		}
	}
	return nil
}

// RefOf is an element's workspace ref: directory, receiver and name for a Go,
// Python, TypeScript or JavaScript declaration, file and key for everything
// else (a header, a broken region, a Mangle statement).
func RefOf(rel string, e *codemodel.Element, refs map[string]string) string {
	if r, ok := refs[e.Key]; ok {
		return r
	}
	if !dirRefFile(rel) || e.Kind == codemodel.KindHeader || e.Kind == codemodel.KindSyntaxError {
		return rel + ":" + e.Key
	}
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." || dir == "" {
		return "./" + e.Key
	}
	return dir + "." + e.Key
}

// dirRefFile reports a language whose refs are directory-and-key.
func dirRefFile(rel string) bool {
	lang := codemodel.LanguageOf(rel)
	return lang == codemodel.LangGo || codemodel.IsScriptLang(lang)
}

// displayedKind is the kind the tools print. A component or a hook stays a
// function in the element model; the role is what a reader asked for.
func displayedKind(e *codemodel.Element) string {
	if e.Role == "component" || e.Role == "hook" {
		return e.Role
	}
	return string(e.Kind)
}

func symbolOf(rel string, e *codemodel.Element, refs map[string]string) StructureSymbol {
	doc := e.Doc
	if e.Kind == codemodel.KindSyntaxError {
		doc = e.Err
	}
	return StructureSymbol{
		Ref: RefOf(rel, e, refs), Key: e.Key, Kind: displayedKind(e), File: rel,
		Signature: e.Signature, Doc: doc, Revision: e.Revision,
		StartLine: e.StartLine, EndLine: e.EndLine, Exported: e.Exported,
	}
}

// GetElementTool returns one element's source.
func GetElementTool() *tools.Tool {
	return &tools.Tool{
		Name:          "get_element",
		AltCategories: []tools.ToolCategory{tools.CategoryReview, tools.CategoryGeneral},
		Description: "Return an element's source -- doc comment included, line-numbered -- with its ref and rev (pass the rev to an edit verb as its precondition). " +
			"Address it by ref as any structural tool prints it; path is optional and narrows the lookup to one file. A Markdown section is its heading path (path=docs/guide.md ref=\"Install > Linux\"): its heading, body and nested sections. " +
			"An element over " + fmt.Sprint(elementPageLines) + " lines answers with an outline of its nested parts (statements, case clauses, closures); ask for one with part, or for all of it with full.",
		Category: tools.CategoryCode,
		Priority: 80,
		Effect:   tools.EffectRead,
		Execute:  executeGetElement,
		Schema: tools.ToolSchema{
			Required: []string{},
			Properties: map[string]tools.Property{
				"ref":  {Type: "string", Description: "Element ref (internal/world.StructureIndex.Refresh, internal/core/defaults/policy/impact.mg:decl:impact_caller/2), or with path, the element's name in that file (StructureIndex.Refresh, header)"},
				"refs": {Type: "array", Description: "Several refs to return in one call", Items: &tools.PropertyItems{Type: "string"}},
				"path": {Type: "string", Description: "Optional workspace-relative file the element is in"},
				"part": {Type: "string", Description: "A nested part by its path in the element's outline: 3 (third statement), 3.2 (its second case clause or branch)"},
				"full": {Type: "boolean", Description: "Return a large element whole instead of its outline"},
			},
		},
	}
}

// elementPageLines is the size above which get_element answers with the
// outline of an element's parts rather than its text: the median Go read in
// the audited runs spanned 35 lines, and a 1,058-line function in one answer
// is 40 KB the model rarely needs all of. It is a page, not a cut: the answer
// names every part and how to get it, and full=true returns the whole.
const elementPageLines = 400

// partExpandLines is the size above which the outline lists a part's own
// children, so a giant switch shows its cases without every statement.
const partExpandLines = 60

// resolvedElement is an element found for a ref, with its file.
type resolvedElement struct {
	file  *loadedFile
	model *codemodel.File
	elem  *codemodel.Element
	refs  map[string]string
}

// resolveElement finds the one element a ref names. With a path the lookup
// is within that file; without one it goes through the index. A ref naming
// several elements is refused with every candidate's ref, never guessed.
func resolveElement(ctx context.Context, ref, path string) (*resolvedElement, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("ref is required")
	}
	if path == "" {
		if p, key, ok := splitFileRef(ref); ok {
			path, ref = p, key
		}
	}
	if path == "" {
		provider := optionalStructureProvider()
		if provider == nil {
			return nil, fmt.Errorf("ref %q needs the structure index to resolve; pass path as well", ref)
		}
		candidates, _, err := provider.Resolve(ctx, ref)
		if err != nil {
			return nil, err
		}
		switch len(candidates) {
		case 0:
			return nil, fmt.Errorf("no element is named %q; find_symbol searches by name and pattern", ref)
		case 1:
			path, ref = candidates[0].File, candidates[0].Key
		default:
			return nil, refAmbiguity(ref, candidates)
		}
	}
	lf, err := loadFile(ctx, path)
	if err != nil {
		return nil, err
	}
	model, ok := codemodel.Parse(lf.rel, string(lf.data))
	if !ok {
		return nil, fmt.Errorf("%s is not a file CodeDOM parses; it has no elements to address by ref", lf.rel)
	}
	if model.Language == codemodel.LangAstro && !model.Parsed {
		return nil, fmt.Errorf("%s: %w", lf.rel, model.Err)
	}
	refs := canonicalRefs(ctx, lf.rel, model)
	matches := lookupInFile(model, lf.rel, ref, refs)
	switch len(matches) {
	case 0:
		if model.Language == codemodel.LangMarkdown {
			return nil, markdownMiss(lf.rel, ref, model)
		}
		return nil, fmt.Errorf("%s has no element %q; get_elements path=%s lists what it has", lf.rel, ref, lf.rel)
	case 1:
		return &resolvedElement{file: lf, model: model, elem: matches[0], refs: refs}, nil
	}
	var syms []StructureSymbol
	for _, m := range matches {
		syms = append(syms, symbolOf(lf.rel, m, refs))
	}
	return nil, refAmbiguity(ref, syms)
}

// lookupInFile matches a ref against one file: its canonical ref, its key,
// the ref with the directory prefix or @file discriminator removed, or any
// name the model's Lookup accepts.
func lookupInFile(model *codemodel.File, rel, ref string, refs map[string]string) []*codemodel.Element {
	if model.Language == codemodel.LangMarkdown || codemodel.IsDeclarationOnlyLang(model.Language) {
		// These keys are file-scoped. Dots and @ may belong to the key and
		// cannot identify a Go or script directory discriminator.
		key := ref
		if p, k, ok := splitFileRef(ref); ok && filepath.ToSlash(filepath.Clean(p)) == filepath.ToSlash(rel) {
			key = k
		}
		return model.Lookup(key)
	}
	for i := range model.Elements {
		e := &model.Elements[i]
		if r := RefOf(rel, e, refs); r == ref {
			return []*codemodel.Element{e}
		}
	}
	key := ref
	if base, file, ok := strings.Cut(key, "@"); ok && !strings.Contains(file, "/") && sameScriptExt(file, rel) {
		if file != filepath.Base(rel) {
			return nil
		}
		key = base
	}
	// A file-scoped ref ("path/to/file.go:Key") names this file's element
	// when its path is this file, however the caller also passed path.
	if p, k, ok := splitFileRef(key); ok && filepath.ToSlash(filepath.Clean(p)) == filepath.ToSlash(rel) {
		return model.Lookup(k)
	}
	prefix := "./"
	if dir := filepath.ToSlash(filepath.Dir(rel)); dir != "." && dir != "" {
		prefix = dir + "."
	}
	key = strings.TrimPrefix(key, prefix)
	// The file-scoped ref written with the package's dotted prefix, as a
	// function's ref is ("internal/store.file.go:header" for
	// "internal/store/file.go:header"): models copy the one shape onto the
	// other, and each miss cost a round (three in one session, 2026-10-29).
	if base, k, ok := strings.Cut(key, ":"); ok && base == filepath.Base(rel) {
		return model.Lookup(k)
	}
	return model.Lookup(key)
}

// sameScriptExt reports that file is a bare filename whose extension is the
// file's own, so "@hooks.tsx" is a discriminator and "@3fa2c1" is not.
func sameScriptExt(file, rel string) bool {
	ext := filepath.Ext(file)
	return ext != "" && strings.EqualFold(ext, filepath.Ext(rel))
}

// splitFileRef reads a file-scoped ref, "path/to/file.go:Key". Longer
// extensions come first: ".mts:" contains ".ts:" as a suffix.
//
// The earliest extension wins: a Markdown key is a heading path, and a heading
// may itself read "Edit main.go: the entry point".
func splitFileRef(ref string) (path, key string, ok bool) {
	for i := 0; i < len(ref); i++ {
		if ref[i] != ':' || i == 0 {
			continue
		}
		path := ref[:i]
		if codemodel.LanguageOf(path) != "" || codemodel.IsMarkdownPath(path) {
			return path, ref[i+1:], true
		}
	}
	return "", "", false
}

// markdownMiss is the answer to a section ref that names nothing: the sections
// the file does have, with their spans. A heading that was renamed or removed
// since the ref was printed is the usual cause, and the list is the repair.
func markdownMiss(rel, ref string, model *codemodel.File) error {
	sections := model.MarkdownSections()
	if len(sections) == 0 {
		return fmt.Errorf("%s has no element %q, and no headings at all; its elements are listed by get_elements path=%s", rel, ref, rel)
	}
	return fmt.Errorf("%s has no section %q; its sections are: %s. Code blocks and tables are listed by get_elements path=%s", rel, ref, strings.Join(sections, "; "), rel)
}

func refAmbiguity(ref string, candidates []StructureSymbol) error {
	rows := make([]string, 0, len(candidates))
	for _, c := range candidates {
		rows = append(rows, fmt.Sprintf("%s (%s:%d-%d)", c.Ref, c.File, c.StartLine, c.EndLine))
	}
	return fmt.Errorf("%q names %d elements, so it is a search, not an address; use one of these refs: %s", ref, len(candidates), strings.Join(rows, "; "))
}

func executeGetElement(ctx context.Context, args map[string]any) (string, error) {
	path, _ := args["path"].(string)
	part, _ := args["part"].(string)
	full, _ := args["full"].(bool)
	refs := parseStringArray(args["refs"])
	if ref, _ := args["ref"].(string); strings.TrimSpace(ref) != "" {
		refs = append([]string{ref}, refs...)
	}
	if len(refs) == 0 {
		return "", fmt.Errorf("ref is required")
	}
	if len(refs) > 1 && part != "" {
		return "", fmt.Errorf("part addresses one element; ask for one ref at a time with part")
	}
	var sb strings.Builder
	for i, ref := range refs {
		if i > 0 {
			sb.WriteString("\n")
		}
		re, err := resolveElement(ctx, ref, path)
		if err != nil {
			if len(refs) == 1 {
				return "", err
			}
			fmt.Fprintf(&sb, "%s: %v\n", ref, err)
			continue
		}
		text, err := renderElement(re, part, full)
		if err != nil {
			return "", err
		}
		sb.WriteString(text)
	}
	return sb.String(), nil
}

// renderElement is the view of one element: its header line, then its
// numbered source, or for a large element the outline of its parts.
func renderElement(re *resolvedElement, part string, full bool) (string, error) {
	e := re.elem
	ref := RefOf(re.file.rel, e, re.refs)
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s  %s  %s:%d-%d  rev %s\n", ref, e.Kind, re.file.rel, e.StartLine, e.EndLine, e.Revision)
	if e.Kind == codemodel.KindSyntaxError {
		fmt.Fprintf(&sb, "-- does not parse: %s\n", e.Err)
	}
	if part != "" {
		p, err := re.model.FindPart(e, part)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sb, "-- part %s: %s (lines %d-%d)\n", p.Path, p.Label, p.StartLine, p.EndLine)
		sb.WriteString(re.model.NumberedLines(p.StartLine, p.EndLine))
		return sb.String(), nil
	}
	lines := e.EndLine - e.StartLine + 1
	if lines > elementPageLines && !full {
		if parts := re.model.Parts(e); len(parts) > 0 {
			sb.WriteString(re.model.NumberedLines(e.StartLine, min(e.DeclLine, e.EndLine)))
			fmt.Fprintf(&sb, "-- %d lines; its parts (ask get_element ref=%s part=<path>, or full=true for all of it):\n", lines, ref)
			for _, row := range codemodel.RenderParts(parts, partExpandLines) {
				sb.WriteString(row + "\n")
			}
			return sb.String(), nil
		}
	}
	if codemodel.IsDeclarationOnlyLang(re.model.Language) || e.Kind == codemodel.KindFunctionSignature {
		sb.WriteString(re.model.NumberedElement(e))
	} else {
		sb.WriteString(re.model.NumberedLines(e.StartLine, e.EndLine))
	}
	return sb.String(), nil
}
