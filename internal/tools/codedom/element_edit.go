package codedom

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"codenerd/internal/logging"
	"codenerd/internal/tactile"
	"codenerd/internal/tools"
	"codenerd/internal/world/codemodel"
)

// =============================================================================
// ELEMENT-ADDRESSED EDITS
// =============================================================================
// The only code edits the model had were line-number edits (edit_lines and
// friends) and whole-file text tools. Line numbers are the first thing an edit
// invalidates -- stale ones silently duplicated and shredded declarations in a
// live run -- and the mandatory prompt atom spent twelve lines teaching the
// arithmetic to correct them. These verbs address an element by ref instead,
// and every call is validated before anything is written:
//
//   - the file parses afterwards (a file that already did not parse may not
//     parse worse);
//   - every element the call does not target keeps its ref and its bytes
//     (gofmt may realign a group's whitespace, nothing else);
//   - the touched declarations are gofmt'd, each on its own;
//   - imports are derived: a newly used package qualifier is imported, an
//     import the edit left unused is dropped;
//   - an optional rev precondition is the element's own revision, so an edit
//     elsewhere in the file does not invalidate it.
//
// The answer carries the edited element's new text and rev, so the model never
// has to read after writing -- which it could not do under the commit regime,
// which closes every read tool.
//
// Every call takes path as well as ref. path is what every write gate reads
// (nerd.md write protection, the campaign's lease guard, the Dreamer
// preflight, the written-path record the turn's verification runs on), so an
// edit without it would either be refused by all of them or bypass them.

// resultWholeLines is the element size up to which an edit's answer shows
// the whole edited element; above it, the changed lines with context.
const resultWholeLines = 80

// resultContextLines is the context shown around the changed lines of a
// larger element.
const resultContextLines = 4

var (
	revisionProperty = tools.Property{Type: "string", Description: "Optional precondition: the element's rev as get_element or get_elements printed it. The edit is refused if the element changed since."}
	pathProperty     = tools.Property{Type: "string", Description: "Workspace-relative file the element is in"}
	refProperty      = tools.Property{Type: "string", Description: "The element: its ref as the structural tools print it (internal/world.StructureIndex.Refresh) or its name in the file (StructureIndex.Refresh, header, syntax_error)"}
)

// EditElementTool is the anchored replace scoped to one element.
func EditElementTool() *tools.Tool {
	return &tools.Tool{
		Name: "edit_element",
		Description: "Replace text inside one element: old must occur exactly once in that element (or in the part named), so a short anchor is enough. " +
			"The file must parse afterwards, every other element keeps its bytes, the element is gofmt'd and imports are derived. " +
			"Answers with the element's new text and rev. Use this for most code changes; replace_element rewrites a whole element. " +
			"In a Markdown file the element is a section (ref = its heading path, \"Install > Linux\"; its heading, body and nested sections): " +
			"edit a doc's text this way, not by line numbers.",
		Category: tools.CategoryCode,
		Priority: 85,
		Effect:   tools.EffectWrite,
		Execute:  executeEditElement,
		Schema: tools.ToolSchema{
			Required: []string{"path", "ref", "old", "new"},
			Properties: map[string]tools.Property{
				"path":     pathProperty,
				"ref":      refProperty,
				"old":      {Type: "string", Description: "Text to replace, exactly as it appears in the element, unique within it"},
				"new":      {Type: "string", Description: "Replacement text (empty deletes old)"},
				"part":     {Type: "string", Description: "Optional nested part (from get_element's outline, e.g. 12.3) that old must be unique within"},
				"revision": revisionProperty,
			},
		},
	}
}

// ReplaceElementTool replaces a whole element, doc comment included.
func ReplaceElementTool() *tools.Tool {
	return &tools.Tool{
		Name: "replace_element",
		Description: "Replace one whole element -- its doc comment included -- with new source (one or more declarations). " +
			"Validated like edit_element; the answer carries the new text and rev. Also repairs a broken file: ref=syntax_error replaces the region that does not parse. " +
			"A Markdown section is replaced whole, heading and nested sections included: source starts with the heading. Change only some of a section's text with edit_element. " +
			"For Java methods and qualified CSS rules, body_only replaces exactly one existing brace-delimited block with an exact ref and current revision. CSS blocks must contain only declarations and comments. Pass dry_run=true to preview.",
		Category: tools.CategoryCode,
		Priority: 84,
		Effect:   tools.EffectWrite,
		Execute:  executeReplaceElement,
		Schema: tools.ToolSchema{
			Required: []string{"path", "ref", "source"},
			Properties: map[string]tools.Property{
				"path":      pathProperty,
				"ref":       refProperty,
				"source":    {Type: "string", Description: "The complete new source of the element, doc comment included. In body_only mode, exactly one brace-delimited block"},
				"revision":  revisionProperty,
				"body_only": {Type: "boolean", Description: "Replace an existing Java method block or a qualified CSS rule declaration block. Requires its exact ref and revision"},
				"dry_run":   {Type: "boolean", Description: "Preview a body_only replacement without writing (default false)"},
			},
		},
	}
}

// InsertElementTool adds declarations next to an anchor element.
func InsertElementTool() *tools.Tool {
	return &tools.Tool{
		Name: "insert_element",
		Description: "Insert new declarations before or after an anchor element; anchor header puts them after the imports, anchor end at the end of the file. " +
			"Validated like edit_element (imports derived, gofmt'd); answers with the new elements' refs, text and revs. " +
			"In Markdown the anchor is a section: position before or after adds a sibling section (after the anchor's nested sections), position inside adds a child as its last subsection; " +
			"the source's headings are re-levelled to fit and the answer says by how much.",
		Category: tools.CategoryCode,
		Priority: 83,
		Effect:   tools.EffectWrite,
		Execute:  executeInsertElement,
		Schema: tools.ToolSchema{
			Required: []string{"path", "anchor", "source"},
			Properties: map[string]tools.Property{
				"path":     pathProperty,
				"anchor":   {Type: "string", Description: "Ref or name of the element to insert next to, or header, or end"},
				"position": {Type: "string", Description: "before or after the anchor (default after); inside (Markdown only) adds a child section at the end of the anchor section", Enum: []any{"before", "after", "inside"}},
				"source":   {Type: "string", Description: "The declarations to insert, doc comments included"},
			},
		},
	}
}

// DeleteElementTool removes an element whose name nothing else uses.
func DeleteElementTool() *tools.Tool {
	return &tools.Tool{
		Name: "delete_element",
		Description: "Delete one element, doc comment included. Refused while anything outside it still uses its name -- the uses are listed -- unless replace_with names what those uses should point at instead " +
			"(a package-qualified name, e.g. articulation.PiggybackEnvelope) and paths lists every file holding a use: then the uses are rewritten and the element deleted in one transaction. " +
			"A Markdown section is deleted with its nested sections.",
		Category: tools.CategoryCode,
		Priority: 82,
		Effect:   tools.EffectWrite,
		Execute:  executeDeleteElement,
		Schema: tools.ToolSchema{
			Required: []string{"path", "ref"},
			Properties: map[string]tools.Property{
				"path":         pathProperty,
				"ref":          refProperty,
				"revision":     revisionProperty,
				"replace_with": {Type: "string", Description: "Optional: the ref or package-qualified name the element's remaining uses should point at instead"},
				"paths":        {Type: "array", Description: "With replace_with: every file holding a use (the write set of the transaction)", Items: &tools.PropertyItems{Type: "string"}},
			},
		},
	}
}

// elementEdit is one validated single-file edit, ready to commit.
type elementEdit struct {
	lf     *loadedFile
	before *codemodel.File
	out    *codemodel.Outcome
	refs   map[string]string
	// reads are what the edit relied on beyond its own file's bytes,
	// re-established at commit (a delete's empty use set).
	reads []readDependency
}

// parsedTarget loads the file at path and resolves ref within it.
func parsedTarget(ctx context.Context, path, ref string) (*resolvedElement, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("path is required: it is what the write gates check")
	}
	re, err := resolveElement(ctx, ref, path)
	if err != nil {
		return nil, err
	}
	if re.elem.Kind == codemodel.KindFunctionSignature {
		return nil, fmt.Errorf("structural edits are unavailable for a declaration-only signature")
	}
	if err := requireStructuralEdits(re.model.Language); err != nil {
		return nil, err
	}
	return re, nil
}

// requireStructuralEdits keeps read-only declaration models out of every
// structural mutator, including idempotent/no-op outcomes.
func requireStructuralEdits(lang string) error {
	if codemodel.IsDeclarationOnlyLang(lang) {
		return fmt.Errorf("structural edits are unavailable for %s declaration models", lang)
	}
	return nil
}

// checkRevision refuses malformed preconditions with format guidance, and
// stale revisions with the element as it is now so the edit can be redone
// without a read.
func checkRevision(re *resolvedElement, rev string) error {
	rev, applies := tools.RevisionPrecondition(rev)
	if !applies {
		return nil
	}
	if len(rev) != 12 || strings.Trim(rev, "0123456789abcdef") != "" {
		return fmt.Errorf("malformed revision %q: expected 12 lowercase hexadecimal characters (for example 1f11f9cf40f7); use the element's rev from get_element or get_elements, or omit revision to edit without a precondition", rev)
	}
	if rev == re.elem.Revision {
		return nil
	}
	return fmt.Errorf("precondition failed: %s is at rev %s, not %s -- it changed since it was read. It is now:\n%s",
		RefOf(re.file.rel, re.elem, re.refs), re.elem.Revision, rev, re.model.NumberedLines(re.elem.StartLine, re.elem.EndLine))
}

// importResolver is the workspace's resolver for imports in rel, or nil when
// no index is registered (imports are then left as the edit wrote them).
func importResolver(ctx context.Context, rel string) codemodel.Resolver {
	provider := optionalStructureProvider()
	if provider == nil {
		return nil
	}
	res, err := provider.ImportResolver(ctx, rel)
	if err != nil {
		logging.ToolsDebug("import resolver for %s unavailable: %v", rel, err)
		return nil
	}
	return res
}

// apply validates a change against the resolved file.
func applyChange(ctx context.Context, re *resolvedElement, ch codemodel.Change, targeted []string) (*elementEdit, error) {
	out, err := codemodel.Apply(re.model, ch, targeted, importResolver(ctx, re.file.rel))
	if err != nil {
		return nil, err
	}
	if out.File.Source == re.model.Source {
		return nil, fmt.Errorf("the edit changes nothing in %s", re.file.rel)
	}
	return &elementEdit{lf: re.file, before: re.model, out: out, refs: re.refs}, nil
}

// commit writes the edit with every line the edit left alone byte-identical
// (mixed line endings included), records
// what it changed for the kernel, and renders the answer.
func (ee *elementEdit) commit(ctx context.Context, verb string) (string, error) {
	data := tactile.SpliceLineEndings(ee.lf.data, ee.out.File.Source)
	mode := os.FileMode(0o644)
	if info, err := os.Stat(ee.lf.abs); err == nil {
		mode = info.Mode().Perm()
	}
	if err := commitFiles(ctx, []plannedWrite{{abs: ee.lf.abs, rel: ee.lf.rel, orig: ee.lf.data, data: data, mode: mode}}, ee.reads...); err != nil {
		return "", err
	}
	tools.RecordEdit(ctx, editedElements(ee.lf.rel, ee.before, ee.out)...)
	refs := canonicalRefs(ctx, ee.lf.rel, ee.out.File)
	logging.Tools("%s completed: %s (%d elements touched, %d removed)", verb, ee.lf.rel, len(ee.out.Touched), len(ee.out.Removed))
	return renderOutcome(verb, ee.lf.rel, ee.before, ee.out, refs), nil
}

// editedElements are the kernel's record of an edit: every element it
// created or changed, and every targeted element it removed.
func editedElements(rel string, before *codemodel.File, out *codemodel.Outcome) []tools.EditedElement {
	var edits []tools.EditedElement
	for _, e := range out.Touched {
		edits = append(edits, tools.EditedElement{
			File: rel, Language: out.File.Language, Package: out.File.Package,
			Kind: string(e.Kind), Name: e.Name, Receiver: e.Receiver, Key: e.Key,
		})
	}
	for _, key := range out.Removed {
		if e := before.Element(key); e != nil {
			edits = append(edits, tools.EditedElement{
				File: rel, Language: before.Language, Package: before.Package,
				Kind: string(e.Kind), Name: e.Name, Receiver: e.Receiver, Key: e.Key, Removed: true,
			})
		}
	}
	return edits
}

// renderOutcome is an edit's answer: what changed, then each touched element
// as it now is, so no read is needed after the write.
func renderOutcome(verb, rel string, before *codemodel.File, out *codemodel.Outcome, refs map[string]string) string {
	nf := out.File
	var sb strings.Builder
	if nf.Language == codemodel.LangMarkdown {
		fmt.Fprintf(&sb, "%s: %s written; %d lines (%+d); every other section keeps its ref and rev, except same-named duplicates, which renumber (#2, #3) in file order.\n", verb, rel, nf.LineCount(), nf.LineCount()-before.LineCount())
	} else {
		fmt.Fprintf(&sb, "%s: %s now parses", verb, rel)
		if nf.Language == codemodel.LangGo {
			sb.WriteString(" and is gofmt'd where it changed")
		}
		fmt.Fprintf(&sb, "; %d lines (%+d); every other element keeps its ref and rev.\n", nf.LineCount(), nf.LineCount()-before.LineCount())
	}
	if !nf.Parsed {
		sb.Reset()
		fmt.Fprintf(&sb, "%s: %s still does not parse (it did not before either); %d lines.\n", verb, rel, nf.LineCount())
		for _, se := range nf.Errors {
			fmt.Fprintf(&sb, "-- syntax error at line %d:%d: %s\n", se.Line, se.Column, se.Msg)
		}
	}
	if len(out.Imports.Added) > 0 {
		fmt.Fprintf(&sb, "-- imports added: %s\n", strings.Join(out.Imports.Added, ", "))
	}
	if len(out.Imports.Removed) > 0 {
		fmt.Fprintf(&sb, "-- imports dropped (no longer used): %s\n", strings.Join(out.Imports.Removed, ", "))
	}
	for _, note := range out.Imports.Notes {
		fmt.Fprintf(&sb, "-- import note: %s\n", note)
	}
	for _, key := range out.Removed {
		fmt.Fprintf(&sb, "-- removed %s\n", key)
	}
	for _, e := range out.Touched {
		if e.Kind == codemodel.KindHeader && len(out.Touched) > 1 && out.Imports.Changed() {
			continue
		}
		sb.WriteString("\n")
		sb.WriteString(renderTouched(before, nf, e, refs))
	}
	return sb.String()
}

// renderTouched shows one edited element: whole when it is small, otherwise
// the lines that changed with a little context.
func renderTouched(before, nf *codemodel.File, e *codemodel.Element, refs map[string]string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s  %s  %s:%d-%d  rev %s\n", RefOf(nf.Path, e, refs), e.Kind, nf.Path, e.StartLine, e.EndLine, e.Revision)
	lines := e.EndLine - e.StartLine + 1
	if lines <= resultWholeLines {
		sb.WriteString(nf.NumberedLines(e.StartLine, e.EndLine))
		return sb.String()
	}
	lo, hi := changedLines(before, nf, e)
	lo = max(e.StartLine, lo-resultContextLines)
	hi = min(e.EndLine, hi+resultContextLines)
	fmt.Fprintf(&sb, "-- %d lines; the changed lines %d-%d with context:\n", lines, lo, hi)
	sb.WriteString(nf.NumberedLines(lo, hi))
	return sb.String()
}

// changedLines is the span of an element's lines that differ from the element
// of the same key before the edit (the whole element when it is new).
func changedLines(before, nf *codemodel.File, e *codemodel.Element) (int, int) {
	old := before.Element(e.Key)
	if old == nil {
		return e.StartLine, e.EndLine
	}
	a := strings.Split(before.Text(old), "\n")
	b := strings.Split(nf.Text(e), "\n")
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	s := 0
	for s < len(a)-p && s < len(b)-p && a[len(a)-1-s] == b[len(b)-1-s] {
		s++
	}
	lo := e.StartLine + p
	hi := e.StartLine + len(b) - 1 - s
	if hi < lo {
		hi = lo
	}
	return lo, hi
}

func withOptimisticRetry(fn func() (string, error)) (string, error) {
	out, err := fn()
	if err != nil && errors.Is(err, errOptimisticConflict) {
		return fn()
	}
	return out, err
}

func executeEditElement(ctx context.Context, args map[string]any) (string, error) {
	return withOptimisticRetry(func() (string, error) {
		return executeEditElementOnce(ctx, args)
	})
}

func executeEditElementOnce(ctx context.Context, args map[string]any) (string, error) {
	path, _ := args["path"].(string)
	ref, _ := args["ref"].(string)
	oldText, _ := args["old"].(string)
	newText, hasNew := args["new"].(string)
	part, _ := args["part"].(string)
	rev, _ := args["revision"].(string)
	if oldText == "" {
		return "", fmt.Errorf("old is required: the text to replace, unique within the element")
	}
	if !hasNew {
		return "", fmt.Errorf("new is required (an empty string deletes old)")
	}
	re, err := parsedTarget(ctx, path, ref)
	if err != nil {
		return "", err
	}
	if err := checkRevision(re, rev); err != nil {
		return "", err
	}
	spanStart, spanEnd, where := re.elem.Start, re.elem.End, RefOf(re.file.rel, re.elem, re.refs)
	if strings.TrimSpace(part) != "" {
		p, err := re.model.FindPart(re.elem, part)
		if err != nil {
			return "", err
		}
		spanStart, spanEnd, where = p.Start, p.End, where+" part "+p.Path
	}
	oldNorm := codemodel.Normalize(oldText)
	newNorm := codemodel.Normalize(newText)
	start, end, err := anchor(re.model, spanStart, spanEnd, oldNorm, where)
	if err != nil {
		if alreadyAppliedEditElement(ctx, re, spanStart, spanEnd, oldNorm, newNorm, where) {
			out := &codemodel.Outcome{File: re.model, Touched: []*codemodel.Element{re.elem}}
			tools.RecordEdit(ctx, editedElements(re.file.rel, re.model, out)...)
			logging.Tools("edit_element completed (already in target state): %s", re.file.rel)
			return renderOutcome("edit_element", re.file.rel, re.model, out, re.refs), nil
		}
		return "", err
	}
	if oldNorm == newNorm {
		out := &codemodel.Outcome{File: re.model, Touched: []*codemodel.Element{re.elem}}
		tools.RecordEdit(ctx, editedElements(re.file.rel, re.model, out)...)
		logging.Tools("edit_element completed (no-op target state): %s", re.file.rel)
		return renderOutcome("edit_element", re.file.rel, re.model, out, re.refs), nil
	}
	ee, err := applyChange(ctx, re, codemodel.Change{Start: start, End: end, Text: newText}, []string{re.elem.Key})
	if err != nil {
		return "", err
	}
	return ee.commit(ctx, "edit_element")
}

// alreadyAppliedEditElement reports whether an edit_element whose old text is
// absent from [spanStart, spanEnd) has already been applied on disk (for
// example by a concurrent human edit or a preserved prior attempt): new occurs
// uniquely in [spanStart, spanEnd), old does not occur elsewhere in the file,
// and replacing new back with old parses cleanly.
func alreadyAppliedEditElement(ctx context.Context, re *resolvedElement, spanStart, spanEnd int, oldNorm, newNorm, where string) bool {
	if strings.TrimSpace(newNorm) == "" || len(strings.TrimSpace(newNorm)) < 3 || oldNorm == newNorm {
		return false
	}
	if strings.Count(re.model.Source, oldNorm) > 0 {
		return false
	}
	newStart, newEnd, err := anchor(re.model, spanStart, spanEnd, newNorm, where)
	if err != nil {
		return false
	}
	revOut, err := codemodel.Apply(re.model, codemodel.Change{Start: newStart, End: newEnd, Text: oldNorm}, []string{re.elem.Key}, importResolver(ctx, re.file.rel))
	return err == nil && revOut.File != nil && revOut.File.Parsed
}

// anchor finds old within [spanStart, spanEnd) of the source: exactly once,
// verbatim; or, when the verbatim text is absent, exactly one run of whole
// lines equal to old's lines with leading and trailing whitespace ignored (a
// tab written as spaces is the usual cause). Anything else is refused with
// what would make it unique.
func anchor(f *codemodel.File, spanStart, spanEnd int, old, where string) (int, int, error) {
	span := f.Source[spanStart:spanEnd]
	switch n := strings.Count(span, old); {
	case n == 1:
		i := strings.Index(span, old)
		return spanStart + i, spanStart + i + len(old), nil
	case n > 1:
		var lines []string
		for off := 0; ; {
			i := strings.Index(span[off:], old)
			if i < 0 {
				break
			}
			lines = append(lines, fmt.Sprint(f.LineOf(spanStart+off+i)))
			off += i + len(old)
		}
		return 0, 0, fmt.Errorf("old occurs %d times in %s (lines %s); extend it until it is unique, or name a part", n, where, strings.Join(lines, ", "))
	}
	want := trimmedLines(old)
	if len(want) > 0 {
		startLine, endLine := f.LineOf(spanStart), f.LineOf(max(spanEnd-1, spanStart))
		var hits []int
		for l := startLine; l+len(want)-1 <= endLine; l++ {
			ok := true
			for k := range want {
				if strings.TrimSpace(f.LineText(l+k, l+k)) != want[k] {
					ok = false
					break
				}
			}
			if ok {
				hits = append(hits, l)
			}
		}
		if len(hits) == 1 {
			lo := max(f.LineStart(hits[0]), spanStart)
			hi := f.LineStart(hits[0]+len(want)) - 1
			if hits[0]+len(want) > f.LineCount() {
				hi = len(f.Source)
			}
			return lo, min(hi, spanEnd), nil
		}
	}
	e := f.LineOf(spanStart)
	return 0, 0, fmt.Errorf("old does not occur in %s.%s Its text is:\n%s", where, missDiagnosis(f, spanStart, spanEnd, old), f.NumberedLines(e, f.LineOf(max(spanEnd-1, spanStart))))
}

// missDiagnosis says why old is not in the span, when the file can tell: the
// text is in the file but runs past the element (an edit of two elements was
// sent to one), or old agrees with the element's lines up to a line where
// they differ. Recorded 2026-10-29: four edit_element calls failed with only
// the element's text to go on -- two whose old ran into the next
// declaration, two whose old had one line wrong -- and each cost a round of
// re-reading before the edit that worked.
func missDiagnosis(f *codemodel.File, spanStart, spanEnd int, old string) string {
	startLine, endLine := f.LineOf(spanStart), f.LineOf(max(spanEnd-1, spanStart))
	if n := strings.Count(f.Source, old); n == 1 {
		i := strings.Index(f.Source, old)
		from, to := f.LineOf(i), f.LineOf(max(i+len(old)-1, i))
		if i+len(old) <= spanStart || i >= spanEnd {
			return fmt.Sprintf(" It occurs once in the file, at lines %d-%d, outside this element (lines %d-%d): it is another declaration's text; address that one.", from, to, startLine, endLine)
		}
		return fmt.Sprintf(" It occurs once in the file, at lines %d-%d, which runs past this element (lines %d-%d): a change to more than one declaration is edit_file's, or one edit per element.", from, to, startLine, endLine)
	}
	want := trimmedLines(old)
	if len(want) == 0 {
		return ""
	}
	bestLine, bestLen := 0, 0
	for l := startLine; l <= endLine; l++ {
		k := 0
		for k < len(want) && l+k <= endLine && strings.TrimSpace(f.LineText(l+k, l+k)) == want[k] {
			k++
		}
		if k > bestLen {
			bestLine, bestLen = l, k
		}
	}
	switch {
	case bestLen == 0:
		return ""
	case bestLen == len(want):
		return " Its lines, whitespace aside, occur more than once here; extend old until it is unique."
	case bestLine+bestLen > endLine:
		return fmt.Sprintf(" Its first %d line(s) match lines %d-%d, where the element ends; old goes on with %q.", bestLen, bestLine, endLine, want[bestLen])
	default:
		at := bestLine + bestLen
		return fmt.Sprintf(" Its first %d line(s) match from line %d; line %d differs: the file has %q, old has %q.", bestLen, bestLine, at, strings.TrimSpace(f.LineText(at, at)), want[bestLen])
	}
}

func trimmedLines(s string) []string {
	lines := strings.Split(strings.Trim(s, "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func executeReplaceElement(ctx context.Context, args map[string]any) (string, error) {
	return withOptimisticRetry(func() (string, error) {
		return executeReplaceElementOnce(ctx, args)
	})
}

func executeReplaceElementOnce(ctx context.Context, args map[string]any) (string, error) {
	path, _ := args["path"].(string)
	ref, _ := args["ref"].(string)
	source, _ := args["source"].(string)
	rev, _ := args["revision"].(string)
	bodyOnly, bodyOnlyOK := args["body_only"].(bool)
	if raw, present := args["body_only"]; present && !bodyOnlyOK {
		return "", fmt.Errorf("body_only expected boolean, got %T", raw)
	}
	dryRun, dryRunOK := args["dry_run"].(bool)
	if raw, present := args["dry_run"]; present && !dryRunOK {
		return "", fmt.Errorf("dry_run expected boolean, got %T", raw)
	}
	if bodyOnly {
		return replaceElementBody(ctx, path, ref, source, rev, dryRun)
	}
	if dryRun {
		return "", fmt.Errorf("dry_run requires body_only")
	}
	if strings.TrimSpace(source) == "" {
		return "", fmt.Errorf("source is required; delete_element removes an element")
	}
	re, err := parsedTarget(ctx, path, ref)
	if err != nil {
		return "", err
	}
	if err := checkRevision(re, rev); err != nil {
		return "", err
	}
	if re.elem.Kind == codemodel.KindSection && !codemodel.StartsWithMarkdownHeading(source) {
		return "", fmt.Errorf("replace_element replaces the whole section %s, heading included, so source must start with a heading; to change some of its text use edit_element", RefOf(re.file.rel, re.elem, re.refs))
	}
	out, err := codemodel.Apply(re.model, codemodel.Change{Start: re.elem.Start, End: re.elem.End, Text: strings.Trim(source, "\n")}, []string{re.elem.Key}, importResolver(ctx, re.file.rel))
	if err != nil {
		return "", err
	}
	if out.File.Source == re.model.Source {
		ne := out.File.Element(re.elem.Key)
		if ne == nil {
			return "", fmt.Errorf("the source declares nothing; delete_element removes an element")
		}
		out.Touched = []*codemodel.Element{ne}
		tools.RecordEdit(ctx, editedElements(re.file.rel, re.model, out)...)
		refs := canonicalRefs(ctx, re.file.rel, out.File)
		logging.Tools("replace_element completed (already in target state): %s", re.file.rel)
		return renderOutcome("replace_element", re.file.rel, re.model, out, refs), nil
	}
	if len(out.Touched) == 0 {
		return "", fmt.Errorf("the source declares nothing; delete_element removes an element")
	}
	ee := &elementEdit{lf: re.file, before: re.model, out: out, refs: re.refs}
	return ee.commit(ctx, "replace_element")
}

func executeInsertElement(ctx context.Context, args map[string]any) (string, error) {
	return withOptimisticRetry(func() (string, error) {
		return executeInsertElementOnce(ctx, args)
	})
}

func executeInsertElementOnce(ctx context.Context, args map[string]any) (string, error) {
	path, _ := args["path"].(string)
	anchorRef, _ := args["anchor"].(string)
	position, _ := args["position"].(string)
	source, _ := args["source"].(string)
	source = strings.Trim(codemodel.Normalize(source), "\n")
	if strings.TrimSpace(source) == "" {
		return "", fmt.Errorf("source is required")
	}
	position = strings.ToLower(strings.TrimSpace(position))
	if position == "" {
		position = "after"
	}
	if position != "before" && position != "after" && position != "inside" {
		return "", fmt.Errorf("position must be before, after or inside, got %q", position)
	}
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("path is required: it is what the write gates check")
	}
	markdown := codemodel.IsMarkdownPath(path)
	if position == "inside" && !markdown {
		return "", fmt.Errorf("position inside adds a child section to a Markdown section; code is inserted before or after an element")
	}

	var re *resolvedElement
	var note string
	var ch codemodel.Change
	if strings.TrimSpace(anchorRef) == codemodel.EndKey {
		lf, err := loadFile(ctx, path)
		if err != nil {
			return "", err
		}
		model, ok := codemodel.Parse(lf.rel, string(lf.data))
		if !ok {
			return "", fmt.Errorf("%s is not a file CodeDOM parses (Go, Mangle, Python, TypeScript, JavaScript or Markdown)", lf.rel)
		}
		if err := requireStructuralEdits(model.Language); err != nil {
			return "", err
		}
		if position == "inside" {
			return "", fmt.Errorf("position inside needs a section as the anchor, not end")
		}
		re = &resolvedElement{file: lf, model: model, refs: canonicalRefs(ctx, lf.rel, model)}
		tail := strings.TrimRight(model.Source, "\n")
		ch = codemodel.Change{Start: len(tail), End: len(model.Source), Text: "\n\n" + source + "\n"}
		if markdown {
			// A document keeps the ending it had: no trailing newline stays none.
			ch.Text = "\n\n" + source + model.Source[len(tail):]
			if tail == "" {
				ch.Text = source + "\n"
			}
		}
	} else {
		var err error
		re, err = parsedTarget(ctx, path, anchorRef)
		if err != nil {
			return "", err
		}
		e := re.elem
		sep := "\n\n"
		if e.Grouped {
			sep = "\n"
		}
		if markdown {
			source, note, err = markdownInsertSource(re, position, source)
			if err != nil {
				return "", err
			}
		}
		switch {
		case e.Kind == codemodel.KindHeader && position == "before":
			return "", fmt.Errorf("nothing goes before the header; insert after it, or before the first declaration")
		case position == "after" || position == "inside":
			ch = codemodel.Change{Start: e.End, End: e.End, Text: sep + source}
		default:
			ch = codemodel.Change{Start: e.Start, End: e.Start, Text: source + sep}
		}
	}
	ee, err := applyChange(ctx, re, ch, nil)
	if err != nil {
		return "", err
	}
	// Text inserted into a Markdown section declares no new element; the edit
	// is the lines it added, shown below.
	if len(ee.out.Touched) == 0 && !markdown {
		return "", fmt.Errorf("the source declares nothing new")
	}
	answer, err := ee.commit(ctx, "insert_element")
	if err != nil {
		return "", err
	}
	if markdown && len(ee.out.Touched) == 0 {
		answer += "\n" + renderInsertedText(ee, ch)
	}
	if note != "" {
		answer += "\n-- " + note + "\n"
	}
	return answer, nil
}

// markdownInsertSource fits the source of an insert into the section it goes
// next to. A section anchor takes sections: the source starts with a heading
// (text put after a section's last nested section would become that
// subsection's body, not the anchor's), and its headings are re-levelled so
// the shallowest is a sibling of the anchor (before, after) or its child
// (inside). Other anchors take the source as written.
func markdownInsertSource(re *resolvedElement, position, source string) (string, string, error) {
	e := re.elem
	ref := RefOf(re.file.rel, e, re.refs)
	if e.Kind != codemodel.KindSection {
		if position == "inside" {
			return "", "", fmt.Errorf("position inside needs a section as the anchor; %s is a %s", ref, e.Kind)
		}
		return source, "", nil
	}
	if !codemodel.StartsWithMarkdownHeading(source) {
		return "", "", fmt.Errorf("insert_element next to the section %s adds sections, so source must start with a heading; to add text inside a section use edit_element, or anchor on one of its code blocks or tables", ref)
	}
	level := e.Level
	if position == "inside" {
		level++
	}
	out, shift, err := codemodel.RelevelMarkdown(source, level)
	if err != nil {
		return "", "", err
	}
	if shift == 0 {
		return out, "", nil
	}
	return out, fmt.Sprintf("the source's headings were moved %+d level(s) so its top heading is level %d, %s %s", shift, level, positionPhrase(position), ref), nil
}

func positionPhrase(position string) string {
	if position == "inside" {
		return "a child of"
	}
	return "a sibling of"
}

// renderInsertedText shows where text inserted into a Markdown section
// landed: the innermost element of the new file that holds it, with the
// inserted lines in context.
func renderInsertedText(ee *elementEdit, ch codemodel.Change) string {
	nf := ee.out.File
	// The separating blank lines around the text are not the text.
	inserted := codemodel.Normalize(ch.Text)
	lead := len(inserted) - len(strings.TrimLeft(inserted, "\n"))
	body := strings.TrimRight(inserted[lead:], "\n")
	first := nf.LineOf(ch.Start + lead)
	last := nf.LineOf(max(ch.Start+lead+len(body)-1, ch.Start+lead))
	var inner *codemodel.Element
	for i := range nf.Elements {
		e := &nf.Elements[i]
		if e.StartLine <= last && e.EndLine >= first && (inner == nil || e.End-e.Start < inner.End-inner.Start) {
			inner = e
		}
	}
	lo, hi := max(1, first-resultContextLines), min(nf.LineCount(), last+resultContextLines)
	if inner == nil {
		return "inserted at lines " + fmt.Sprintf("%d-%d", first, last) + ":\n" + nf.NumberedLines(lo, hi)
	}
	lo, hi = max(inner.StartLine, lo), min(inner.EndLine, hi)
	return fmt.Sprintf("inserted into %s:%d-%d (rev %s), lines %d-%d with context:\n%s", nf.Path+":"+inner.Key, inner.StartLine, inner.EndLine, inner.Revision, lo, hi, nf.NumberedLines(lo, hi))
}

// deletionChange removes an element's whole lines, and one blank line with
// them when that would leave two in a row.
func deletionChange(f *codemodel.File, e *codemodel.Element) codemodel.Change {
	start := f.LineStart(e.StartLine)
	end := f.LineStart(e.EndLine + 1)
	if e.EndLine >= f.LineCount() {
		end = len(f.Source)
	}
	before, after := f.Source[:start], f.Source[end:]
	if before == "" {
		// The first element of a file (a Markdown section at the top) leaves no
		// blank lines to start the file with.
		end += len(after) - len(strings.TrimLeft(after, "\n"))
	} else if strings.HasSuffix(before, "\n\n") && strings.HasPrefix(after, "\n") {
		end++
	} else if start > 0 && after == "" && strings.HasSuffix(before, "\n\n") {
		start--
	}
	return codemodel.Change{Start: start, End: end}
}

func executeDeleteElement(ctx context.Context, args map[string]any) (string, error) {
	path, _ := args["path"].(string)
	ref, _ := args["ref"].(string)
	rev, _ := args["revision"].(string)
	replaceWith, _ := args["replace_with"].(string)
	re, err := parsedTarget(ctx, path, ref)
	if err != nil {
		return "", err
	}
	if err := checkRevision(re, rev); err != nil {
		return "", err
	}
	if re.elem.Kind == codemodel.KindHeader {
		return "", fmt.Errorf("the header cannot be deleted; replace_element edits it")
	}
	ref = RefOf(re.file.rel, re.elem, re.refs)

	uses, obs, err := usesOutside(ctx, re)
	if err != nil {
		return "", err
	}
	if !obs.Complete() {
		return "", unresolvedUses("delete", ref, len(uses), obs)
	}
	if len(uses) > 0 && strings.TrimSpace(replaceWith) == "" {
		return "", tools.Refuse("refusing to delete %s: %d uses remain outside it --\n%s\nRewrite them first, or call again with replace_with (what they should point at) and paths (their files)", ref, len(uses), renderUses(uses))
	}
	if len(uses) > 0 {
		return repointAndDelete(ctx, re, uses, replaceWith, parseStringArray(args["paths"]))
	}
	ee, err := applyChange(ctx, re, deletionChange(re.model, re.elem), []string{re.elem.Key})
	if err != nil {
		return "", err
	}
	// No use was found; that must still hold when the delete is written.
	ee.reads = append(ee.reads, usesUnchanged(ref, uses, func(ctx context.Context) ([]StructureUse, Observation, error) {
		return usesOutside(ctx, re)
	}))
	return ee.commit(ctx, "delete_element")
}

// usesOutside lists the uses of an element's name outside the element, from
// the index, with the observation they come from: an empty list with an
// incomplete observation is not "unused". A syntax_error region has no name
// to be used.
func usesOutside(ctx context.Context, re *resolvedElement) ([]StructureUse, Observation, error) {
	if re.elem.Kind == codemodel.KindSyntaxError || re.elem.Name == "_" || re.elem.Name == "init" {
		return nil, Observation{}, nil
	}
	// A Markdown section is not a name the index resolves uses of.
	if re.model.Language == codemodel.LangMarkdown {
		return nil, Observation{}, nil
	}
	// Uses is the Go and Mangle scan. A script name is resolved from the
	// bindings the element model already computed, which is what keeps a
	// same-named local out of the list.
	if codemodel.IsScriptLang(re.model.Language) {
		uses, err := scriptUsesOutside(ctx, re)
		return uses, Observation{}, err
	}
	provider := optionalStructureProvider()
	if provider == nil {
		return nil, Observation{}, fmt.Errorf("delete_element needs the structure index to check for remaining uses, and none is registered in this process")
	}
	_, uses, obs, err := provider.Uses(ctx, RefOf(re.file.rel, re.elem, re.refs))
	if err != nil {
		return nil, Observation{}, err
	}
	return uses, obs, nil
}

func renderUses(uses []StructureUse) string {
	sort.SliceStable(uses, func(i, j int) bool {
		if uses[i].File != uses[j].File {
			return uses[i].File < uses[j].File
		}
		return uses[i].Line < uses[j].Line
	})
	var sb strings.Builder
	for _, u := range uses {
		fmt.Fprintf(&sb, "  %s:%d  %s  in %s\n", u.File, u.Line, u.Match, u.Ref)
	}
	return strings.TrimSuffix(sb.String(), "\n")
}
