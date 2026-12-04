package codemodel

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	rgrammar "github.com/r-lib/tree-sitter-r/bindings/go"
	sitter "github.com/smacker/go-tree-sitter"
	"github.com/smacker/go-tree-sitter/bash"
	cgrammar "github.com/smacker/go-tree-sitter/c"
	"github.com/smacker/go-tree-sitter/cpp"
	"github.com/smacker/go-tree-sitter/csharp"
	"github.com/smacker/go-tree-sitter/css"
	"github.com/smacker/go-tree-sitter/java"
	"github.com/smacker/go-tree-sitter/kotlin"
	"github.com/smacker/go-tree-sitter/php"
	"github.com/smacker/go-tree-sitter/ruby"
	"github.com/smacker/go-tree-sitter/rust"
	"github.com/smacker/go-tree-sitter/scala"
	"github.com/smacker/go-tree-sitter/svelte"
	"github.com/smacker/go-tree-sitter/swift"
	lua "github.com/tree-sitter-grammars/tree-sitter-lua/bindings/go"
	powershell "github.com/wharflab/tree-sitter-powershell/bindings/go"
)

// A dialect describes a declaration node without resolving names. Descend
// admits its member body as a new owner scope. An empty kind with Descend
// admits a scope without claiming that the owner is a new declaration.
type compiledDecl struct {
	name                   *sitter.Node
	namePrefix             *sitter.Node
	kind                   Kind
	body                   *sitter.Node
	span                   *sitter.Node
	qualifier              string
	ownerSuffix            string
	keySuffix              string
	keySeparator           string
	absoluteOwner          bool
	descend                bool
	exported               bool
	cppTypeOwner           bool
	cppQualifiedDefinition bool
}

type compiledClassifier func(*sitter.Node, []byte) []compiledDecl

func compiledGrammar(lang string) (*sitter.Language, compiledClassifier) {
	switch lang {
	case LangC:
		return cgrammar.GetLanguage(), cCompiledDecls
	case LangCPP:
		return cpp.GetLanguage(), cppCompiledDecls
	case LangCSharp:
		return csharp.GetLanguage(), csharpCompiledDecls
	case LangJava:
		return java.GetLanguage(), javaCompiledDecls
	case LangRust:
		return rust.GetLanguage(), rustCompiledDecls
	case LangRuby:
		return ruby.GetLanguage(), rubyDeclarations
	case LangPHP:
		return php.GetLanguage(), phpDeclarations
	case LangSwift:
		return swift.GetLanguage(), swiftDeclarations
	case LangKotlin:
		return kotlin.GetLanguage(), kotlinDeclarations
	case LangBash:
		return bash.GetLanguage(), bashDeclarations
	case LangLua:
		return sitter.NewLanguage(lua.Language()), luaDeclarations
	case LangScala:
		return scala.GetLanguage(), scalaDeclarations
	case LangR:
		return sitter.NewLanguage(rgrammar.Language()), rDeclarations
	case LangCSS:
		return css.GetLanguage(), nil
	case LangPowerShell:
		return sitter.NewLanguage(powershell.Language()), powerShellDeclarations
	case LangSvelte:
		return svelte.GetLanguage(), svelteRegions
	}
	return nil, nil
}

func parseCompiled(path, raw string, structure bool) *File {
	src := Normalize(raw)
	f := newFile(path, LanguageOf(path), src)
	if structure && src != raw && UsesExactCompiledFingerprint(f.Language) {
		f.compiledSource = newCompiledFingerprintSource(raw)
	}
	grammar, classify := compiledGrammar(f.Language)
	parser := sitter.NewParser()
	defer parser.Close()
	parser.SetLanguage(grammar)
	bytes := []byte(src)
	tree, err := parser.ParseCtx(context.Background(), nil, bytes)
	if err != nil || tree == nil {
		if err == nil {
			err = fmt.Errorf("parser returned no tree")
		}
		f.Err = err
		f.Errors = []SyntaxError{{Line: 1, Column: 1, Msg: err.Error()}}
		return f
	}
	var declarationEnds map[uint32]uint32
	var validatedOriginal bool
	if tree.RootNode().HasError() {
		var compatible *sitter.Tree
		switch f.Language {
		case LangSwift:
			compatible, declarationEnds = reparseSwiftTypedThrows(parser, tree.RootNode(), bytes)
		case LangKotlin:
			validatedOriginal = validateKotlinCompactInterfaces(parser, tree.RootNode(), bytes)
			if !validatedOriginal {
				compatible = reparseKotlinAdjacentMethods(parser, tree.RootNode(), bytes)
				if compatible == nil {
					compatible = reparseKotlinParserGaps(parser, tree.RootNode(), bytes)
				}
				validatedOriginal = compatible != nil
			}
		}
		if compatible != nil {
			tree.Close()
			tree = compatible
		}
	}
	defer tree.Close()
	root := tree.RootNode()
	f.Parsed = validatedOriginal || !root.HasError()
	switch f.Language {
	case LangJava:
		f.Package = javaPackage(root, bytes)
	case LangKotlin:
		f.Package = kotlinPackage(root, bytes)
	}
	scan := compiledScan{file: f, source: bytes, classify: classify, declarationEnds: declarationEnds}
	if f.Language == LangCSS {
		collectCSSRules(f, root, "")
	} else {
		scan.walk(root, "")
	}
	if !f.Parsed {
		scan.errors(root)
		if len(f.Errors) == 0 {
			f.Errors = append(f.Errors, SyntaxError{Line: 1, Column: 1, Msg: "unrecognized syntax"})
		}
		f.Err = fmt.Errorf("syntax error at %d:%d: %s", f.Errors[0].Line, f.Errors[0].Column, f.Errors[0].Msg)
	}
	sort.SliceStable(f.Elements, func(i, j int) bool {
		if f.Elements[i].Start != f.Elements[j].Start {
			return f.Elements[i].Start < f.Elements[j].Start
		}
		return f.Elements[i].NameStart < f.Elements[j].NameStart
	})
	counts := make(map[string]int)
	for _, e := range f.Elements {
		counts[e.Key]++
	}
	ordinals := make(map[string]int)
	for i := range f.Elements {
		e := &f.Elements[i]
		if counts[e.Key] > 1 {
			ordinals[e.Key]++
			e.Key += "#" + strconv.Itoa(ordinals[e.Key])
		}
	}
	return f
}

func compiledKeyBase(key string) string {
	if i := strings.LastIndexByte(key, '#'); i >= 0 {
		if _, err := strconv.Atoi(key[i+1:]); err == nil {
			return key[:i]
		}
	}
	return key
}

type compiledScan struct {
	file            *File
	source          []byte
	classify        compiledClassifier
	extensionScopes map[string]int
	declarationEnds map[uint32]uint32
	cppTypeOwners   map[string]struct{}
}

func compiledOwner(owner, name string) string {
	if owner == "" {
		return name
	}
	return owner + "." + name
}

func (s *compiledScan) walk(n *sitter.Node, owner string) {
	decls := s.classify(n, s.source)
	if len(decls) == 0 {
		switch n.Type() {
		case "source_file", "translation_unit", "compilation_unit", "program", "chunk", "declaration_list",
			"field_declaration_list", "class_body", "interface_body", "enum_body", "enum_variant_list", "enumerator_list",
			"enum_body_declarations", "annotation_type_body", "record_body",
			"template_declaration", "linkage_specification", "export_declaration",
			"preproc_if", "preproc_ifdef", "preproc_else", "preproc_elif", "preproc_elifdef",
			"foreign_mod_item", "body_statement", "protocol_body", "enum_class_body":
			s.walkChildren(n, owner)
		}
		return
	}
	for _, d := range decls {
		parent := owner
		if d.absoluteOwner {
			parent = ""
		}
		if d.ownerSuffix != "" {
			parent = compiledOwner(parent, d.ownerSuffix)
		}
		if d.name == nil {
			if d.descend && d.body != nil {
				if d.qualifier != "" {
					parent = compiledOwner(parent, d.qualifier)
				}
				s.walkChildren(d.body, parent)
			}
			continue
		}
		if d.name.IsMissing() || d.name.HasError() {
			continue
		}
		name := d.name.Content(s.source)
		if d.namePrefix != nil {
			name = d.namePrefix.Content(s.source) + " " + strings.Join(strings.Fields(name), " ")
		}
		if strings.TrimSpace(name) == "" {
			continue
		}
		if d.qualifier != "" {
			parent = d.qualifier
		}
		keyName := strings.ReplaceAll(name, "::", ".")
		if d.kind == KindNamespace {
			keyName = compiledNamespaceKey(name)
		}
		key := compiledOwner(parent, keyName+d.keySuffix)
		if d.keySeparator != "" {
			key = parent + d.keySeparator + keyName + d.keySuffix
		}
		if d.kind == KindExtension {
			if s.extensionScopes == nil {
				s.extensionScopes = make(map[string]int)
			}
			s.extensionScopes[key]++
			key += "." + strconv.Itoa(s.extensionScopes[key])
		}
		if d.kind != "" && (s.file.Parsed || !n.HasError()) {
			if s.file.Language == LangCPP {
				if d.cppTypeOwner && cppVisibleTypeOwner(n) {
					if s.cppTypeOwners == nil {
						s.cppTypeOwners = make(map[string]struct{})
					}
					s.cppTypeOwners[key] = struct{}{}
				}
				if d.cppQualifiedDefinition && d.kind == KindFunction {
					if _, knownType := s.cppTypeOwners[parent]; knownType {
						d.kind = KindMethod
					}
				}
			}
			s.add(n, d, name, key, parent)
		}
		if d.descend && d.body != nil {
			s.walk(d.body, key)
		}
	}
}

func (s *compiledScan) walkChildren(n *sitter.Node, owner string) {
	for i := 0; i < int(n.NamedChildCount()); i++ {
		child := n.NamedChild(i)
		s.walk(child, owner)
		// Consecutive unbraced Scala package clauses nest subsequent declarations.
		if s.file.Language == LangScala && child.Type() == "package_clause" && child.ChildByFieldName("body") == nil {
			pkg := scalaPackageName(child, s.source)
			if pkg == "" {
				// The remaining siblings' qualified identities are unknown.
				return
			}
			owner = compiledOwner(owner, pkg)
		}
		// A semicolon PHP namespace, like C#'s file-scoped form, owns
		// subsequent siblings until a new namespace. Braced namespaces
		// own only their explicit body and never change sibling scope.
		fileScoped := child.Type() == "file_scoped_namespace_declaration" ||
			(s.file.Language == LangPHP && child.Type() == "namespace_definition" && child.ChildByFieldName("body") == nil)
		if fileScoped && !child.HasError() {
			if name := child.ChildByFieldName("name"); name != nil {
				owner = compiledNamespaceKey(name.Content(s.source))
			}
		}
	}
}

func compiledNamespaceKey(name string) string {
	parts := strings.Split(strings.ReplaceAll(strings.ReplaceAll(name, "::", "."), "\\", "."), ".")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, ".")
}

func (s *compiledScan) add(n *sitter.Node, d compiledDecl, name, key, owner string) {
	if d.span != nil {
		n = d.span
	}
	start := int(n.StartByte())
	end := int(max(n.EndByte(), s.declarationEnds[n.StartByte()]))
	sigEnd := end
	if d.body != nil && d.body.StartByte() > n.StartByte() {
		sigEnd = int(d.body.StartByte())
	}
	nameStart := int(d.name.StartByte())
	if d.namePrefix != nil {
		nameStart = int(d.namePrefix.StartByte())
	}
	f := s.file
	if f.Language == LangJava && n.Type() == "method_declaration" && d.body != nil && d.body.Type() == "block" {
		if f.javaMethodBodies == nil {
			f.javaMethodBodies = make(map[int]sourceBlockSpan)
		}
		f.javaMethodBodies[start] = sourceBlockSpan{start: int(d.body.StartByte()), end: int(d.body.EndByte())}
	}
	f.Elements = append(f.Elements, Element{
		Key: key, Name: name, Receiver: owner, Kind: d.kind,
		Start: start, End: end, UnitStart: start, UnitEnd: end,
		NameStart: nameStart, NameEnd: int(d.name.EndByte()),
		StartLine: f.LineOf(start), EndLine: f.LineOf(max(start, end-1)),
		DeclLine:  f.LineOf(nameStart),
		Signature: strings.Join(strings.Fields(f.Source[start:sigEnd]), " "),
		Revision:  Revision(f.Source[start:end]), Exported: d.exported,
	})
}

func (s *compiledScan) errors(n *sitter.Node) {
	if n.IsError() || n.IsMissing() {
		start, end := int(n.StartByte()), int(n.EndByte())
		p := n.StartPoint()
		msg := "unrecognized syntax"
		if n.IsMissing() {
			msg = "missing " + n.Type()
		}
		s.file.Errors = append(s.file.Errors, SyntaxError{Line: int(p.Row) + 1, Column: int(p.Column) + 1, Msg: msg})
		s.file.Elements = append(s.file.Elements, Element{
			Key: "syntax_error@" + strconv.Itoa(start), Kind: KindSyntaxError,
			Start: start, End: end, UnitStart: start, UnitEnd: end,
			StartLine: int(p.Row) + 1, DeclLine: int(p.Row) + 1, EndLine: s.file.LineOf(max(start, end-1)),
			Err: msg, Revision: Revision(s.file.Source[start:end]),
		})
		return
	}
	if n.HasError() {
		for i := 0; i < int(n.ChildCount()); i++ {
			s.errors(n.Child(i))
		}
	}
}

// compiledHasModifier reads a grammar-owned modifier node, never the method
// body or a comment which happens to name a keyword.
func compiledHasModifier(n *sitter.Node, modifier string) bool {
	for i := 0; i < int(n.NamedChildCount()); i++ {
		child := n.NamedChild(i)
		if child.Type() != "modifiers" && child.Type() != "visibility_modifier" {
			continue
		}
		for j := 0; j < int(child.ChildCount()); j++ {
			if child.Child(j).Type() == modifier {
				return true
			}
		}
	}
	return false
}
