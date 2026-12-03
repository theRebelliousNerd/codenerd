package world

import (
	"fmt"
	"path/filepath"

	"codenerd/internal/core"
	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"
)

// compiledScopeParser projects the same declaration identities used by the
// fast and deep world scans into the per-file CodeElement scope.
type compiledScopeParser struct {
	root, physicalRoot, language string
	extensions                   []string
}

func (p *compiledScopeParser) Language() string              { return p.language }
func (p *compiledScopeParser) SupportedExtensions() []string { return p.extensions }
func (*compiledScopeParser) EmitLanguageFacts([]CodeElement) []core.Fact {
	return nil
}

func (p *compiledScopeParser) Parse(path string, content []byte) ([]CodeElement, error) {
	canonical := types.CanonicalPath(p.root, path)
	if p.physicalRoot != "" && filepath.IsAbs(canonical) {
		// Callers may supply the physical path under an aliased root. Keep
		// already relative identities, including the name of a file alias.
		if relative := types.CanonicalPath(p.physicalRoot, path); !filepath.IsAbs(relative) {
			canonical = relative
		} else if filepath.IsAbs(path) {
			// An outside spelling is remapped only when it resolves inside.
			if physical, err := filepath.EvalSymlinks(path); err == nil {
				if relative := types.CanonicalPath(p.physicalRoot, physical); !filepath.IsAbs(relative) {
					canonical = relative
				}
			}
		}
	}
	model, ok := codemodel.Parse(canonical, string(content))
	if !ok || model == nil {
		return nil, fmt.Errorf("unable to parse compiled declarations for %s", path)
	}
	var elements []CodeElement
	for i := range model.Elements {
		e := &model.Elements[i]
		if !compiledDeclaration(e) {
			continue
		}
		visibility := VisibilityUnknown
		if e.Exported {
			visibility = VisibilityPublic
		}
		elements = append(elements, CodeElement{
			Ref: compiledSymbolID(canonical, e), Type: ElementType(e.Kind), File: path,
			StartLine: e.StartLine, EndLine: e.EndLine, Signature: e.Signature,
			Body: model.Source[e.Start:e.End], Visibility: visibility,
			Actions: []ActionType{ActionView}, Package: model.Package, Name: e.Name,
		})
	}
	if len(elements) == 0 {
		return nil, model.Err
	}
	return elements, nil
}
