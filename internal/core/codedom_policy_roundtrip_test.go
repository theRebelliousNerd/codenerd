package core

import (
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
	"codeberg.org/TauCeti/mangle-go/symbols"
	"codenerd/internal/mangle"
	"codenerd/internal/world/codemodel"
)

// Check the shipped source, including schemas and nested policy modules.
// The parser is the grammar authority. CodeDOM must select complete ranges so
// callers can read and edit those statements without dropping or merging them.
func TestEmbeddedMangleCodeDOMStatementRoundTrip(t *testing.T) {
	files := 0
	err := fs.WalkDir(coreLogic, "defaults", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".mg") {
			return err
		}
		files++
		t.Run(path, func(t *testing.T) {
			source, err := fs.ReadFile(coreLogic, path)
			if err != nil {
				t.Fatal(err)
			}
			original, err := mangle.ParseUnit(strings.NewReader(string(source)))
			if err != nil {
				t.Fatalf("embedded source is invalid: %v", err)
			}
			model := codemodel.ParseMangle(path, string(source))
			if !model.Parsed {
				t.Fatalf("normalized CodeDOM source is invalid: %v", model.Err)
			}
			wantDecls := statementDecls(original)
			var declIndex, clauseIndex int
			for _, element := range model.Elements {
				if element.UnitStart < 0 || element.UnitEnd <= element.UnitStart || element.UnitEnd > len(model.Source) {
					t.Fatalf("invalid range for %s: [%d:%d]", element.Key, element.UnitStart, element.UnitEnd)
				}
				unit, err := mangle.ParseUnit(strings.NewReader(model.Source[element.UnitStart:element.UnitEnd]))
				if err != nil {
					t.Fatalf("%s at line %d has an invalid span: %v", element.Key, element.DeclLine, err)
				}
				decls := statementDecls(unit)
				switch {
				case len(decls) == 1 && len(unit.Clauses) == 0:
					got := decls[0]
					if declIndex >= len(wantDecls) || !reflect.DeepEqual(got, wantDecls[declIndex]) {
						t.Fatalf("%s at line %d does not match declaration %d: %v", element.Key, element.DeclLine, declIndex+1, got.DeclaredAtom)
					}
					declIndex++
				case len(decls) == 0 && len(unit.Clauses) == 1:
					got := unit.Clauses[0]
					if clauseIndex >= len(original.Clauses) || !reflect.DeepEqual(got, original.Clauses[clauseIndex]) {
						t.Fatalf("%s at line %d does not match clause %d: %v", element.Key, element.DeclLine, clauseIndex+1, got)
					}
					clauseIndex++
				default:
					t.Fatalf("%s at line %d spans %d declarations and %d clauses, want one statement",
						element.Key, element.DeclLine, len(decls), len(unit.Clauses))
				}
			}
			if declIndex != len(wantDecls) || clauseIndex != len(original.Clauses) {
				t.Fatalf("projected %d/%d declarations and %d/%d clauses", declIndex, len(wantDecls), clauseIndex, len(original.Clauses))
			}
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("no embedded Mangle files found")
	}
	t.Logf("discovered %d embedded Mangle files", files)
}

func statementDecls(unit parse.SourceUnit) (decls []ast.Decl) {
	for _, decl := range unit.Decls {
		switch decl.DeclaredAtom.Predicate {
		case symbols.Package, symbols.Use:
			// The parser supplies an implicit Package even for a bare clause.
			// File-level directives are not editable statement elements.
		default:
			decls = append(decls, decl)
		}
	}
	return decls
}
