package world

import (
	"fmt"

	"codenerd/internal/core"
	"codenerd/internal/tools"
	"codenerd/internal/world/codemodel"
)

// compiledScopeParser projects the same declaration identities used by the
// fast and deep world scans into the per-file CodeElement scope.
type compiledScopeParser struct {
	scopePathIdentity
	language   string
	extensions []string
}

func (p *compiledScopeParser) Language() string              { return p.language }
func (p *compiledScopeParser) SupportedExtensions() []string { return p.extensions }
func (*compiledScopeParser) EmitLanguageFacts([]CodeElement) []core.Fact {
	return nil
}

func (p *compiledScopeParser) Parse(path string, content []byte) ([]CodeElement, error) {
	canonical := p.canonicalPath(path)
	if codemodel.NamedDeclarationByteLimit(p.language) > 0 && tools.IsSecretPath(canonical) {
		return nil, nil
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
