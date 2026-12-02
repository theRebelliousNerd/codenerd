package codemodel

import (
	"slices"
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

func cCompiledDecls(n *sitter.Node, src []byte) []compiledDecl {
	return cFamilyDecls(n, src, false)
}

func cppCompiledDecls(n *sitter.Node, src []byte) []compiledDecl {
	return cFamilyDecls(n, src, true)
}

func cFamilyDecls(n *sitter.Node, src []byte, cpp bool) []compiledDecl {
	switch n.Type() {
	case "namespace_definition":
		return []compiledDecl{{name: n.ChildByFieldName("name"), kind: KindNamespace, body: n.ChildByFieldName("body"), descend: true}}
	case "namespace_alias_definition":
		return []compiledDecl{{name: n.ChildByFieldName("name"), kind: KindNamespace}}
	case "template_declaration", "export_declaration":
		var out []compiledDecl
		for i := 0; i < int(n.NamedChildCount()); i++ {
			out = append(out, cFamilyWrappedDecls(n, n.NamedChild(i), src, cpp)...)
		}
		return out
	case "linkage_specification":
		body := n.ChildByFieldName("body")
		if body == nil {
			return nil
		}
		if body.Type() == "declaration_list" {
			return []compiledDecl{{body: body, descend: true}}
		}
		return cFamilyWrappedDecls(n, body, src, cpp)
	case "class_specifier", "struct_specifier", "union_specifier", "enum_specifier":
		return []compiledDecl{cFamilyTag(n)}
	case "enumerator":
		return []compiledDecl{{name: n.ChildByFieldName("name"), kind: KindConst}}
	case "alias_declaration", "concept_definition":
		return []compiledDecl{{name: n.ChildByFieldName("name"), kind: KindType}}
	case "function_definition", "declaration", "field_declaration", "type_definition":
		return cFamilyDeclarators(n, src, cpp)
	}
	return nil
}

func cFamilyWrappedDecls(outer, inner *sitter.Node, src []byte, cpp bool) []compiledDecl {
	decls := cFamilyDecls(inner, src, cpp)
	for i := range decls {
		if decls[i].name != nil {
			decls[i].span = outer
		}
	}
	return decls
}

func cFamilyTag(n *sitter.Node) compiledDecl {
	kind := KindStruct
	switch n.Type() {
	case "class_specifier":
		kind = KindClass
	case "union_specifier":
		kind = KindType
	case "enum_specifier":
		kind = KindEnum
	}
	name := n.ChildByFieldName("name")
	return compiledDecl{name: name, kind: kind, body: n.ChildByFieldName("body"), descend: name != nil}
}

func cFamilyDeclarators(n *sitter.Node, src []byte, cpp bool) []compiledDecl {
	var out []compiledDecl
	var anonymousBody *sitter.Node
	if tag := n.ChildByFieldName("type"); tag != nil {
		switch tag.Type() {
		case "class_specifier", "struct_specifier", "union_specifier", "enum_specifier":
			decl := cFamilyTag(tag)
			if decl.body != nil && decl.name != nil {
				out = append(out, decl)
			} else if decl.body != nil && n.Type() == "type_definition" {
				anonymousBody = decl.body
			}
		}
	}
	for i := 0; i < int(n.ChildCount()); i++ {
		if n.FieldNameForChild(i) != "declarator" {
			continue
		}
		declarator := n.Child(i)
		name, qualifier, callable := cFamilyDeclaredName(declarator, src)
		if name == nil || name.IsMissing() {
			continue
		}
		if cpp && qualifier != "" {
			qualifier = cFamilyQualifiedOwner(n, qualifier, src)
		}
		decl := compiledDecl{name: name, qualifier: qualifier, kind: KindVar}
		if name.Type() == "operator_cast" {
			decl.name = name.ChildByFieldName("type")
			decl.namePrefix = directToken(name, "operator")
		}
		switch {
		case n.Type() == "type_definition":
			decl.kind = KindType
			// An anonymous typedef's single direct alias is its source owner.
			// Pointer aliases do not own the body's fields.
			if declarator.Type() == "type_identifier" {
				decl.body = anonymousBody
			}
		case callable:
			decl.kind = KindFunction
			if cpp && cFamilyInsideType(n) {
				decl.kind = KindMethod
			}
			decl.body = n.ChildByFieldName("body")
		}
		out = append(out, decl)
	}
	if anonymousBody != nil && len(out) == 1 && out[0].body != nil {
		out[0].descend = true
	} else if anonymousBody != nil {
		for i := range out {
			out[i].body = nil
		}
	}
	return out
}

// The declarator operator closest to the name distinguishes a function from
// a variable holding a function pointer. For example f in (*f)(int) is
// enclosed by a pointer first, while f in (*f(int))(double) is callable.
func cFamilyDeclaredName(n *sitter.Node, src []byte) (*sitter.Node, string, bool) {
	var owner []string
	var callable bool
	var absolute bool
	for n != nil {
		switch n.Type() {
		case "identifier", "field_identifier", "type_identifier", "destructor_name", "operator_name", "operator_cast":
			qualifier := strings.Join(owner, ".")
			if absolute {
				qualifier = "::" + qualifier
			}
			return n, qualifier, callable || n.Type() == "operator_cast"
		case "qualified_identifier":
			if scope := n.ChildByFieldName("scope"); scope != nil && scope.EndByte() > scope.StartByte() {
				owner = append(owner, scope.Content(src))
			} else if len(owner) == 0 && strings.HasPrefix(n.Content(src), "::") {
				absolute = true
			}
			n = n.ChildByFieldName("name")
			continue
		case "template_function", "template_method":
			n = n.ChildByFieldName("name")
			continue
		case "function_declarator":
			callable = true
		case "pointer_declarator", "reference_declarator", "array_declarator":
			callable = false
		case "init_declarator", "parenthesized_declarator", "attributed_declarator":
		default:
			return nil, "", false
		}
		cur := n
		n = cur.ChildByFieldName("declarator")
		if n == nil {
			// The C and C++ grammars leave the child of parentheses and
			// some C++ reference declarators unnamed. Skip any attributes.
			for i := 0; i < int(cur.NamedChildCount()); i++ {
				child := cur.NamedChild(i)
				switch child.Type() {
				case "identifier", "field_identifier", "type_identifier", "destructor_name", "operator_name", "qualified_identifier", "template_function", "template_method", "function_declarator", "pointer_declarator", "reference_declarator", "array_declarator", "parenthesized_declarator", "attributed_declarator":
					n = child
				}
				if n != nil {
					break
				}
			}
		}
	}
	return nil, "", false
}

// Relative spellings like C::f in namespace A::B keep that lexical owner.
// If the spelling already begins with a suffix of the containing namespace
// (B::C or A::B::C), retain each component once. This is a source address,
// without lookup through namespace aliases, templates, or other files.
func cFamilyQualifiedOwner(n *sitter.Node, qualifier string, src []byte) string {
	if absolute, ok := strings.CutPrefix(qualifier, "::"); ok {
		return absolute
	}
	var scopes []string
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Type() == "namespace_definition" {
			if name := p.ChildByFieldName("name"); name != nil {
				scopes = append(scopes, compiledNamespaceKey(name.Content(src)))
			}
		}
	}
	if len(scopes) == 0 {
		return qualifier
	}
	slices.Reverse(scopes)
	parents := strings.Split(strings.Join(scopes, "."), ".")
	qualified := strings.Split(qualifier, ".")
	// A one-component qualifier can itself be a type named after its
	// namespace. Always retain a final member owner from the spelling.
	for i := min(len(parents), len(qualified)-1); i > 0; i-- {
		if slices.Equal(parents[len(parents)-i:], qualified[:i]) {
			parents = parents[:len(parents)-i]
			break
		}
	}
	return strings.Join(append(parents, qualified...), ".")
}

func cFamilyInsideType(n *sitter.Node) bool {
	for parent := n.Parent(); parent != nil; parent = parent.Parent() {
		switch parent.Type() {
		case "field_declaration_list":
			return true
		case "template_declaration", "preproc_if", "preproc_ifdef", "preproc_elif", "preproc_elifdef", "preproc_else":
		default:
			return false
		}
	}
	return false
}
