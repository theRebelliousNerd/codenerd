package codedom

import (
	"context"
	"fmt"
	"os"
	"strings"

	"codenerd/internal/tools"
	"codenerd/internal/world/codemodel"
)

func replaceElementBody(ctx context.Context, path, ref, source, rev string, dryRun bool) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("path is required: it is what the write gates check")
	}
	if _, applies := tools.RevisionPrecondition(rev); !applies {
		return "", fmt.Errorf("body_only requires revision from get_element or get_elements")
	}
	re, err := resolveElement(ctx, ref, path)
	if err != nil {
		return "", err
	}
	label, refKind := "Java method body", "method"
	plan := re.model.ReplaceJavaMethodBody
	switch re.model.Language {
	case codemodel.LangJava:
	case codemodel.LangCSS:
		label, refKind = "CSS declaration block", "CSS rule"
		plan = re.model.ReplaceCSSDeclarationBlock
	default:
		return "", fmt.Errorf("body_only replacement is available only for Java methods and CSS declaration blocks")
	}
	ref = strings.TrimSpace(ref)
	if ref != re.elem.Key && ref != RefOf(re.file.rel, re.elem, re.refs) {
		return "", fmt.Errorf("body_only requires the exact %s ref or key from get_elements", refKind)
	}
	if err := checkRevision(re, rev); err != nil {
		return "", err
	}
	raw := string(re.file.data)
	data, out, err := plan(raw, re.elem.Key, source)
	if err != nil {
		return "", err
	}
	answer := renderTouched(re.model, out.File, out.Touched[0], re.refs)
	if dryRun {
		return "replace_element preview (" + label + ")\n" + answer, nil
	}
	if data == raw {
		return "replace_element already in target state (" + label + ")\n" + answer, nil
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(re.file.abs); err == nil {
		mode = info.Mode().Perm()
	}
	write := plannedWrite{abs: re.file.abs, rel: re.file.rel, orig: re.file.data, data: []byte(data), mode: mode}
	if err := commitFiles(ctx, []plannedWrite{write}); err != nil {
		return "", err
	}
	tools.RecordEdit(ctx, editedElements(re.file.rel, re.model, out)...)
	return "replace_element completed (" + label + ")\n" + answer, nil
}
