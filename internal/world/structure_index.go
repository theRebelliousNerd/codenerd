package world

import (
	"context"
	"fmt"
	"go/ast"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"
)

// =============================================================================
// STRUCTURE INDEX
// =============================================================================
// The workspace-wide, symbol-level layer of the world model: every Go,
// Python, TypeScript, TSX and JavaScript declaration and every Mangle
// statement with its line span and revision, and every call site with its line.
//
// Why it exists. The deep facts the Cartographer produces (code_defines,
// code_calls) are computed for the active file and its one-hop neighbours, so
// "who calls X across the repository" had no facts behind it, and no tool a
// model can call read those facts anyway. Measured 2026-09-21 on a 24-task
// campaign: 166 raw filesystem calls (read_file, grep, glob, list_files)
// against 14 get_elements calls, because grep was the only tool that answered a
// question spanning files.
//
// Elements come from codemodel, the one element model every CodeDOM surface
// reads, so a declaration's span, kind, doc and revision mean the same thing
// here, in get_element, and in the edit verbs.
//
// Identity. A symbol's ID follows the Cartographer's convention (pkg.Name,
// pkg.Receiver.Name) so the kernel's code_calls and modified_function facts
// join. Its Ref is the model-facing address, keyed by directory rather than
// package name: this repository has `package main` in 20 directories, and a
// name that resolves to 20 declarations is a search key, not an address.
//
// Freshness. Every query re-stats the tree and re-parses exactly the files
// whose fingerprint moved, so an answer never describes a file as it was
// before the last edit. A file that stops parsing keeps its last clean
// element list beside its current one: the answer from before the edit is
// labelled as such, and the file stays addressable for its repair.

// StructSymbol is one declaration.
type StructSymbol struct {
	ID        string `json:"id"`
	Ref       string `json:"ref"`
	Key       string `json:"key"`
	Kind      string `json:"kind"`
	File      string `json:"file"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Signature string `json:"signature,omitempty"`
	Doc       string `json:"doc,omitempty"`
	Revision  string `json:"revision,omitempty"`
	Exported  bool   `json:"exported"`
	// Fingerprint is what the element says with its layout folded away
	// (codemodel.Fingerprint): the spec pairing judges drift by it, so a
	// reformat is not a change and an edit to a neighbour is not this element's.
	// A file's header element carries the fingerprint of the whole file.
	Fingerprint string `json:"-"`

	startByte, endByte int
	name               string
	receiver           string
	pkg                string
	dir                string
	lang               string
	// bodyPreds are the predicates a Mangle statement's body reads.
	bodyPreds []string
}

// StructCall is one call site, attributed to the declaration containing it.
type StructCall struct {
	Caller    string `json:"caller"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Qualifier string `json:"-"` // identifier before the dot, empty for a bare call
	Name      string `json:"-"`
	callerKey string
	// The fields below are filled for Python, TypeScript and JavaScript,
	// where a call is resolved in its scope. Go leaves them zero and matches
	// calls by package instead. They stay out of the tool JSON.
	Bound      bool   `json:"-"`
	Local      bool   `json:"-"`
	TargetFile string `json:"-"`
	TargetName string `json:"-"`
	TargetRecv string `json:"-"`
	JSX        bool   `json:"-"`
}

// StructCallerMatch is a call site reported for a target symbol.
type StructCallerMatch struct {
	StructCall
	// Match says how the site was tied to the target: "exact" when the package
	// qualifier or a same-package bare call identifies it, "by-name" when only
	// the method or function name matches (a call through a variable).
	Match string `json:"match"`
}

type structFile struct {
	// size is the byte length of the source this entry was parsed from: the
	// material the index holds for the file, summed into StructureStats so a
	// query can report how much it was answered over.
	size        int
	fingerprint string
	sourcePath  string // resolved filesystem identity; canonical remains the workspace-facing alias
	// contentFP is the fingerprint of the whole file (codemodel.Fingerprint).
	contentFP   string
	lang        string
	pkg         string
	dir         string
	imports     []codemodel.Import
	importNames map[string]string // local name -> path
	symbols     []StructSymbol
	calls       []StructCall
	idents      map[string]int // identifier name -> occurrences, declarations included
	parsed      bool
	errors      []string
	// lastGood is the symbol list of the last clean parse, kept while the
	// file does not parse.
	lastGood []StructSymbol
}

// StructureIndex holds the parsed structure of every Go, Mangle, Python,
// TypeScript and JavaScript file under a root.
type StructureIndex struct {
	// A bounded confirmation must re-read bytes even with stable metadata.
	forceContentRead bool
	root             string
	walkDir          func(string, fs.WalkDirFunc) error

	mu       sync.Mutex
	files    map[string]*structFile // canonical path -> parsed file
	module   string
	moduleFP string
	// generation moves whenever a refresh changes what a query can answer:
	// a reparse, a removal, the module path, or the observation deficits.
	// Pagination and edit read sets compare it; it never moves backwards.
	generation uint64
	// deficits are what the last refresh could not observe. The entries they
	// cover are kept as they were last observed, never deleted for it.
	deficits []StructDeficit
	// secretFiles counts, per language, the source files the last refresh
	// left unparsed because execution.secret_paths names them. They may use
	// anything, so a use search cannot call its answer complete (Uses).
	secretFiles map[string]int
}

// NewStructureIndex creates an empty index; the first query fills it.
func NewStructureIndex(root string) *StructureIndex {
	return &StructureIndex{root: root, files: make(map[string]*structFile)}
}

// assignRefsLocked gives every symbol its workspace ref. A Go, Python,
// TypeScript or JavaScript ref is its directory and key; two files of one
// directory declaring the same key (build tag twins, an init per file) get
// the file name as a discriminator. Mangle stays file-and-key.
func (s *StructureIndex) assignRefsLocked(newFiles map[string]bool) {
	counts := make(map[string]int)
	for _, f := range s.files {
		if !dirRefs(f.lang) {
			continue
		}
		for _, sym := range f.symbols {
			counts[f.dir+"\x00"+sym.Key]++
		}
	}
	for canonical, f := range s.files {
		isNew := newFiles[canonical]
		symbols, symbolsChanged := setStructureRefs(f.symbols, isNew, func(sym StructSymbol) string {
			if sym.Kind == string(codemodel.KindFunctionSignature) {
				return sym.ID
			}
			return refFor(f, canonical, sym.Key, counts[f.dir+"\x00"+sym.Key] > 1)
		})
		lastGood, lastGoodChanged := setStructureRefs(f.lastGood, false, func(sym StructSymbol) string {
			if sym.Kind == string(codemodel.KindFunctionSignature) {
				return sym.ID
			}
			return refFor(f, canonical, sym.Key, true)
		})
		if isNew {
			f.symbols, f.lastGood = symbols, lastGood
			continue
		}
		if symbolsChanged || lastGoodChanged {
			fresh := *f
			fresh.symbols, fresh.lastGood = symbols, lastGood
			s.files[canonical] = &fresh
		}
	}
}

// Once a file enters the index, unlocked source queries may retain its symbols.
// Copy an affected slice before assigning refs unless this refresh just parsed it.
func setStructureRefs(symbols []StructSymbol, writable bool, ref func(StructSymbol) string) ([]StructSymbol, bool) {
	changed := false
	for i := range symbols {
		wanted := ref(symbols[i])
		if symbols[i].Ref == wanted {
			continue
		}
		if !writable {
			symbols = slices.Clone(symbols)
			writable = true
		}
		symbols[i].Ref = wanted
		changed = true
	}
	return symbols, changed
}

func refFor(f *structFile, canonical, key string, ambiguous bool) string {
	if !dirRefs(f.lang) || fileScopedKey(key) {
		return canonical + ":" + key
	}
	ref := dirRefPrefix(f.dir) + key
	if ambiguous {
		ref += "@" + filepath.Base(canonical)
	}
	return ref
}

// dirRefs reports a language whose refs are directory-and-key, the way Go's are.
func dirRefs(lang string) bool {
	return lang == codemodel.LangGo || codemodel.IsScriptLang(lang)
}

// fileScopedKey is a pseudo-element the directory ref grammar does not name.
// A header and a broken region stay "file:key" in every language.
func fileScopedKey(key string) bool {
	return key == codemodel.HeaderKey || key == string(codemodel.KindSyntaxError) ||
		strings.HasPrefix(key, string(codemodel.KindSyntaxError)+"#")
}

// dirRefPrefix is the directory part of a Go ref: "internal/world." for a
// directory, "./" for the workspace root.
func dirRefPrefix(dir string) string {
	dir = strings.Trim(dir, "/")
	if dir == "" || dir == "." {
		return "./"
	}
	return dir + "."
}

// parseStructSource builds one file's entry from the bytes the refresh read.
func parseStructSource(data []byte, modelPath, canonical, fingerprint string, readConfig codemodel.ModuleConfigReader) *structFile {
	f := &structFile{
		fingerprint: fingerprint,
		lang:        codemodel.LanguageOf(canonical),
		dir:         filepath.ToSlash(filepath.Dir(canonical)),
		importNames: make(map[string]string),
		idents:      make(map[string]int),
	}
	if f.lang != codemodel.LangGo && f.lang != codemodel.LangMangle && f.lang != codemodel.LangSQL && !codemodel.IsScriptLang(f.lang) {
		f.contentFP = codemodel.Fingerprint(f.lang, string(data))
	}
	if codemodel.IsScriptLang(f.lang) {
		indexScriptFile(f, modelPath, canonical, string(data), readConfig)
		return f
	}
	if compiledWorldLanguage(canonical) {
		model, ok := codemodel.ParseRootForStructure(canonical, modelPath, "", string(data))
		if !ok || model == nil {
			f.errors = append(f.errors, "no element model for "+canonical)
			return f
		}
		f.pkg = model.Package
		f.parsed = model.Parsed
		if f.lang == codemodel.LangSQL {
			f.contentFP = model.StructureFingerprint(nil)
		}
		for _, se := range model.Errors {
			f.errors = append(f.errors, fmt.Sprintf("line %d:%d: %s", se.Line, se.Column, se.Msg))
		}
		for i := range model.Elements {
			e := &model.Elements[i]
			if e.Kind == codemodel.KindHeader {
				continue
			}
			sym := symbolFromElement(e, model, canonical, f.pkg, f.dir, f.lang)
			sym.ID = compiledSymbolID(canonical, e)
			f.symbols = append(f.symbols, sym)
		}
		return f
	}
	if f.lang == codemodel.LangMangle {
		model := codemodel.ParseMangleForStructure(canonical, string(data))
		f.parsed = model.Parsed
		f.contentFP = model.StructureFingerprint(nil)
		for _, se := range model.Errors {
			f.errors = append(f.errors, se.Msg)
		}
		for i := range model.Elements {
			e := &model.Elements[i]
			sym := symbolFromElement(e, model, canonical, "", f.dir, f.lang)
			sym.ID = e.Key
			sym.bodyPreds = codemodel.MangleBodyPredicates(model.Text(e))
			f.symbols = append(f.symbols, sym)
		}
		return f
	}

	source := string(data)
	model, fset, node := codemodel.ParseGoAST(canonical, source)
	if f.lang == codemodel.LangGo {
		f.contentFP = codemodel.GoFileFingerprint(source, model.Parsed)
	}
	f.pkg = model.Package
	f.parsed = model.Parsed
	for _, se := range model.Errors {
		f.errors = append(f.errors, fmt.Sprintf("line %d:%d: %s", se.Line, se.Column, se.Msg))
	}
	f.imports = model.Imports
	for _, imp := range model.Imports {
		f.importNames[imp.LocalName()] = imp.Path
	}
	for i := range model.Elements {
		e := &model.Elements[i]
		if e.Kind == codemodel.KindHeader {
			continue
		}
		f.symbols = append(f.symbols, symbolFromElement(e, model, canonical, f.pkg, f.dir, f.lang))
	}
	if node == nil {
		return f
	}

	var pending *[]callOwnerQuery
	if len(f.symbols) >= callOwnerSweepSymbols {
		pending = new([]callOwnerQuery)
	}
	// Calls inside closures and package initializers belong to their
	// containing source declaration, including documented command vars.
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			f.idents[x.Name]++
		case *ast.CallExpr:
			start := fset.PositionFor(x.Pos(), false).Offset
			end := fset.PositionFor(x.End(), false).Offset
			l := model.LineOf(start)
			switch fun := x.Fun.(type) {
			case *ast.Ident:
				f.addCall(StructCall{File: model.Path, Line: l, Name: fun.Name}, start, end, pending)
			case *ast.SelectorExpr:
				qualifier := ""
				if id, ok := fun.X.(*ast.Ident); ok {
					qualifier = id.Name
				}
				f.addCall(StructCall{File: model.Path, Line: l, Qualifier: qualifier, Name: fun.Sel.Name}, start, end, pending)
			}
		}
		return true
	})
	if pending != nil {
		f.assignCallOwners(*pending)
	}
	return f
}

func symbolFromElement(e *codemodel.Element, model *codemodel.File, canonical, pkg, dir, lang string) StructSymbol {
	var fingerprint string
	if lang == codemodel.LangMangle || lang == codemodel.LangSQL || codemodel.IsScriptLang(lang) || codemodel.UsesExactCompiledFingerprint(lang) {
		fingerprint = model.StructureFingerprint(e)
	} else {
		fingerprint = codemodel.Fingerprint(lang, model.Text(e))
	}
	sym := StructSymbol{
		Key: e.Key, Kind: string(e.Kind), File: canonical,
		StartLine: e.StartLine, EndLine: e.EndLine,
		startByte: e.Start, endByte: e.End,
		Signature: e.Signature, Doc: e.Doc, Revision: e.Revision, Exported: e.Exported,
		Fingerprint: fingerprint,
		name:        e.Name, receiver: e.Receiver, pkg: pkg, dir: dir, lang: lang,
	}
	if e.Kind == codemodel.KindSyntaxError {
		sym.Doc = e.Err
	}
	if e.Kind == codemodel.KindFunctionSignature {
		sym.ID = canonical + ":" + e.Key
	} else if lang == codemodel.LangGo || codemodel.IsScriptLang(lang) {
		sym.ID = pkg + "." + e.Name
		if e.Receiver != "" {
			sym.ID = pkg + "." + e.Receiver + "." + e.Name
		}
	}
	// A component or a hook stays a function in the element model. The index
	// shows the role, which is the kind the tools print and filter on.
	if e.Role == "component" || e.Role == "hook" {
		sym.Kind = e.Role
	}
	return sym
}

// indexScriptFile fills one Python, TypeScript or JavaScript file from the
// element model. Imports are resolved against the file's real directory, and
// a call is owned by the innermost declaration whose bytes hold it: a method
// sits inside its class, and the call belongs to the method.
func indexScriptFile(f *structFile, fsPath, canonical, src string, readConfig codemodel.ModuleConfigReader) {
	root := workspaceRootOf(fsPath, canonical)
	model, ok := codemodel.ParseRootForStructure(canonical, fsPath, root, src, readConfig)
	if !ok || model == nil {
		f.parsed = false
		f.errors = append(f.errors, "no element model for "+canonical)
		return
	}
	f.pkg = strings.TrimSuffix(filepath.Base(canonical), filepath.Ext(canonical))
	f.parsed = model.Parsed
	f.contentFP = model.StructureFingerprint(nil)
	for _, se := range model.Errors {
		f.errors = append(f.errors, fmt.Sprintf("line %d:%d: %s", se.Line, se.Column, se.Msg))
	}
	f.imports = model.Imports
	for _, imp := range model.Imports {
		path := imp.Path
		if len(imp.Imported) == 0 {
			if name := imp.LocalName(); name != "" {
				f.importNames[name] = path
			}
			continue
		}
		for _, n := range imp.Imported {
			if n.Local != "" {
				f.importNames[n.Local] = path
			}
		}
	}
	if model.Idents != nil {
		f.idents = model.Idents
	}
	for i := range model.Elements {
		e := &model.Elements[i]
		if e.Kind == codemodel.KindHeader {
			continue
		}
		f.symbols = append(f.symbols, symbolFromElement(e, model, canonical, f.pkg, f.dir, f.lang))
	}
	var queries []callOwnerQuery
	var pending *[]callOwnerQuery
	if len(f.symbols) >= callOwnerSweepSymbols && len(model.Calls) > callOwnerSweepCalls {
		queries = make([]callOwnerQuery, 0, len(model.Calls))
		pending = &queries
	}
	for _, c := range model.Calls {
		f.addCall(StructCall{
			File: canonical, Line: c.Line,
			Qualifier: c.Qualifier, Name: c.Name,
			Bound: c.Bound, Local: c.Local, JSX: c.JSX,
			TargetFile: c.TargetFile, TargetName: c.TargetName, TargetRecv: c.TargetRecv,
		}, c.Start, c.End, pending)
	}
	f.assignCallOwners(queries)
}

func (f *structFile) callOwner(start, end int) (id, key string) {
	bestSpan := int(^uint(0) >> 1)
	var best *StructSymbol
	for i := range f.symbols {
		sym := &f.symbols[i]
		if start < sym.startByte || end > sym.endByte || sym.Kind == string(codemodel.KindSyntaxError) {
			continue
		}
		span := sym.endByte - sym.startByte
		if span < bestSpan {
			best = sym
			bestSpan = span
		}
	}
	if best == nil {
		return f.pkg + ".init", ""
	}
	return best.ID, best.Key
}

// workspaceRootOf recovers the workspace root from an absolute file path and
// the canonical identity the walk stored, so import resolution does not depend
// on the process working directory. The canonical path is a suffix of the
// absolute path, with a separator before it.
func workspaceRootOf(fsPath, canonical string) string {
	abs := filepath.Clean(fsPath)
	suffix := filepath.Clean(filepath.FromSlash(canonical))
	if suffix == "" || suffix == "." {
		return abs
	}
	if len(abs) <= len(suffix) || !strings.EqualFold(abs[len(abs)-len(suffix):], suffix) {
		return ""
	}
	if abs[len(abs)-len(suffix)-1] != os.PathSeparator {
		return ""
	}
	return abs[:len(abs)-len(suffix)-1]
}

// matchSymbol says whether a query names this symbol. A query is a ref as
// the tools print it (internal/world.StructureIndex.Refresh, with or without
// its @file discriminator), a file-scoped ref (internal/world/x.go:Name), a
// bare name ("evaluate"), a receiver-qualified method
// ("RealKernel.evaluate"), a package-qualified name ("core.NewRealKernel"),
// a Cartographer ID, or for Mangle a predicate name or pred/arity.
func (sym *StructSymbol) matchSymbol(query string) bool {
	return sym.matchesRef(query) || sym.matchesName(query)
}

// Only a discriminator introduced by the ref formatter can be omitted.
// Both workspace paths and quoted declaration names can themselves contain @.
func (sym *StructSymbol) matchesRef(query string) bool {
	if query == sym.Ref {
		return true
	}
	if tail, ok := strings.CutPrefix(query, sym.File); ok && strings.HasPrefix(tail, ":") {
		key := tail[1:]
		if key == sym.Key {
			return true
		}
		if sym.lang == codemodel.LangMangle {
			base, _, found := strings.Cut(sym.Key, "@")
			return found && key == base
		}
	}
	if dirRefs(sym.lang) && !fileScopedKey(sym.Key) {
		tail, ok := strings.CutPrefix(sym.Ref, query)
		return ok && strings.HasPrefix(tail, "@") && tail[1:] == filepath.Base(sym.File)
	}
	return false
}

func (sym *StructSymbol) matchesName(query string) bool {
	if query == sym.ID || query == sym.name || query == sym.Key {
		return true
	}
	if sym.lang == codemodel.LangHTML {
		return codemodel.HTMLTagMatches(sym.Key, sym.name, strings.TrimPrefix(query, sym.File+":"))
	}
	if sym.lang == codemodel.LangSvelte {
		base, _, _ := strings.Cut(sym.Key, "#")
		return query == base || query == sym.File+":"+base
	}
	if sym.lang == codemodel.LangAstro {
		base, _, _ := strings.Cut(sym.Key, "#")
		return query == base || query == sym.File+":"+base
	}
	if sym.lang == codemodel.LangMangle {
		pred, _, _ := strings.Cut(strings.TrimPrefix(sym.Key, sym.Kind+":"), "@")
		return query == pred
	}
	if sym.receiver != "" && query == sym.receiver+"."+sym.name {
		return true
	}
	return query == sym.pkg+"."+sym.name
}

func sortSymbols(symbols []StructSymbol) {
	sort.Slice(symbols, func(i, j int) bool {
		a, b := &symbols[i], &symbols[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.StartLine != b.StartLine {
			return a.StartLine < b.StartLine
		}
		// Several declarations can share a physical line. Pagination reruns
		// the query, so their order must be independent of map iteration.
		if a.startByte != b.startByte {
			return a.startByte < b.startByte
		}
		if a.endByte != b.endByte {
			return a.endByte > b.endByte
		}
		return a.Ref < b.Ref
	})
}

// SymbolFilter is what FindSymbol narrows by. Every set field narrows.
type SymbolFilter struct {
	Names   []string
	Pattern string
	Kind    string
	Path    string
}

// FindSymbol returns every declaration the filter names.
func (s *StructureIndex) FindSymbol(ctx context.Context, q SymbolFilter) ([]StructSymbol, StructureStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats, err := s.refreshLocked(ctx)
	if err != nil {
		return nil, stats, err
	}
	var re *regexp.Regexp
	if q.Pattern != "" {
		re, err = regexp.Compile(q.Pattern)
		if err != nil {
			return nil, stats, fmt.Errorf("pattern %q is not a regular expression: %w", q.Pattern, err)
		}
	}
	scope := s.scopeLocked(q.Path)
	var out []StructSymbol
	for canonical, f := range s.files {
		if !scope(canonical, f) {
			continue
		}
		if f.lang == codemodel.LangAstro && !f.parsed {
			stats.Deficits = append(stats.Deficits, StructDeficit{
				Path: canonical, Reason: "Astro source structure withheld after parser diagnostics",
			})
			continue
		}
		for i := range f.symbols {
			sym := &f.symbols[i]
			if sym.Kind == string(codemodel.KindSyntaxError) {
				continue
			}
			if q.Kind != "" && !strings.EqualFold(q.Kind, sym.Kind) {
				continue
			}
			matched := len(q.Names) == 0 && re != nil && re.MatchString(sym.name)
			for _, name := range q.Names {
				if sym.matchSymbol(strings.TrimSpace(name)) {
					matched = true
					break
				}
			}
			if matched && len(q.Names) > 0 && re != nil && !re.MatchString(sym.name) {
				matched = false
			}
			if matched {
				out = append(out, *sym)
			}
		}
	}
	sortSymbols(out)
	return out, stats.scoped(s.target(q.Path)), nil
}

// filepath.Dir returns "." for files at the root. Dots inside ordinary
// directory names are part of their identity.
func workspaceDirectory(dir string) string {
	if dir == "." {
		return ""
	}
	return dir
}

// scopeLocked returns a predicate over files for a path filter: a file, or a
// directory searched recursively. An empty path is the whole workspace.
func (s *StructureIndex) scopeLocked(path string) func(string, *structFile) bool {
	target := s.target(path)
	if target == "" {
		return func(string, *structFile) bool { return true }
	}
	return func(canonical string, f *structFile) bool {
		dir := workspaceDirectory(f.dir)
		return canonical == target || dir == target || strings.HasPrefix(dir, target+"/")
	}
}

func (s *StructureIndex) target(path string) string {
	target := strings.Trim(filepath.ToSlash(types.CanonicalPath(s.root, strings.TrimSpace(path))), "/")
	if target == "." {
		return ""
	}
	return target
}

// Outline returns declarations in a file or supported source files directly
// inside a directory, in file and line order.
func (s *StructureIndex) Outline(ctx context.Context, path string) ([]StructSymbol, StructureStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats, err := s.refreshLocked(ctx)
	if err != nil {
		return nil, stats, err
	}
	target := s.target(path)
	var out []StructSymbol
	for canonical, f := range s.files {
		if filepath.ToSlash(canonical) == target || ((dirRefs(f.lang) || codemodel.IsDeclarationOnlyLang(f.lang)) && workspaceDirectory(f.dir) == target) {
			if f.lang == codemodel.LangAstro && !f.parsed {
				stats.Deficits = append(stats.Deficits, StructDeficit{
					Path: canonical, Reason: "Astro source structure withheld after parser diagnostics",
				})
			}
			out = append(out, f.symbols...)
		}
	}
	sortSymbols(out)
	return out, stats.scoped(target), nil
}

// Resolve returns the declarations a ref or short name names.
func (s *StructureIndex) Resolve(ctx context.Context, ref string) ([]StructSymbol, StructureStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats, err := s.refreshLocked(ctx)
	if err != nil {
		return nil, stats, err
	}
	return s.resolveAnyLocked(strings.TrimSpace(ref)), stats, nil
}

// resolveAnyLocked prefers an exact ref (or the ref without its @file
// discriminator) over the short-name search forms, so a printed ref always
// resolves to what was printed.
func (s *StructureIndex) resolveAnyLocked(query string) []StructSymbol {
	var exact, loose []StructSymbol
	for _, f := range s.files {
		for i := range f.symbols {
			sym := &f.symbols[i]
			if sym.Kind == string(codemodel.KindSyntaxError) {
				continue
			}
			switch {
			case sym.matchesRef(query):
				exact = append(exact, *sym)
			case sym.matchesName(query):
				loose = append(loose, *sym)
			}
		}
	}
	if len(exact) > 0 {
		sortSymbols(exact)
		return exact
	}
	sortSymbols(loose)
	return loose
}

func (s *StructureIndex) resolveLocked(query string) []StructSymbol {
	var targets []StructSymbol
	for _, sym := range s.resolveAnyLocked(query) {
		if callableKind(sym.Kind) || sym.Kind == string(codemodel.KindFunctionSignature) {
			targets = append(targets, sym)
		}
	}
	return targets
}

// refOfCall is the ref of the element a call sits in.
func (s *StructureIndex) refOfCall(c StructCall) string {
	f := s.files[c.File]
	if f == nil || c.callerKey == "" {
		return c.Caller
	}
	for _, sym := range f.symbols {
		if sym.Key == c.callerKey {
			return sym.Ref
		}
	}
	return c.Caller
}

// Callers returns the call sites of the functions or methods the query names.
func (s *StructureIndex) Callers(ctx context.Context, query string) ([]StructSymbol, []StructCallerMatch, StructureStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats, err := s.refreshLocked(ctx)
	if err != nil {
		return nil, nil, stats, err
	}
	targets := s.resolveLocked(strings.TrimSpace(query))
	if len(targets) == 0 {
		return nil, nil, stats, nil
	}
	noteCompiledEdgeDeficits(&stats, targets)
	return targets, s.callersOfLocked(targets), stats, nil
}

// callersOfLocked is the call sites of the resolved targets, exact matches first.
func (s *StructureIndex) callersOfLocked(targets []StructSymbol) []StructCallerMatch {
	names := make(map[string][]StructSymbol)
	for _, t := range targets {
		if !codemodel.IsDeclarationOnlyLang(t.lang) && t.Kind != string(codemodel.KindFunctionSignature) {
			names[t.name] = append(names[t.name], t)
		}
	}
	var out []StructCallerMatch
	for _, f := range s.files {
		for _, call := range f.calls {
			candidates := names[call.Name]
			if codemodel.IsScriptLang(f.lang) && call.Bound && call.TargetName != "" && call.TargetName != call.Name {
				// An aliased import calls the local spelling (`ua()`) but
				// names the remote (`useAuth`). Both candidate lists are tried;
				// a bound call still matches only its resolved target.
				extra := names[call.TargetName]
				merged := make([]StructSymbol, 0, len(candidates)+len(extra))
				merged = append(merged, candidates...)
				merged = append(merged, extra...)
				candidates = merged
			}
			if len(candidates) == 0 {
				continue
			}
			match := ""
			for _, t := range candidates {
				m := s.goCallMatch(f, call, t)
				if codemodel.IsScriptLang(f.lang) {
					m = scriptCallMatch(call, t)
				}
				if m == "exact" {
					match = m
					break
				}
				if m != "" && match == "" {
					match = m
				}
			}
			if match != "" {
				m := StructCallerMatch{StructCall: call, Match: match}
				m.Caller = s.refOfCall(call)
				out = append(out, m)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Match != out[j].Match {
			return out[i].Match == "exact"
		}
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out
}

func (s *StructureIndex) goCallMatch(file *structFile, call StructCall, target StructSymbol) string {
	if file.lang != codemodel.LangGo || target.lang != codemodel.LangGo {
		return ""
	}
	testDeclaration := strings.HasSuffix(target.File, "_test.go")
	if testDeclaration && !strings.HasSuffix(call.File, "_test.go") {
		return ""
	}
	if call.Qualifier == "" {
		if target.receiver == "" && target.dir == file.dir && target.pkg == file.pkg {
			return "exact"
		}
		return ""
	}
	imported := file.importNames[call.Qualifier]
	if imported == "" && target.receiver != "" {
		return "by-name"
	}
	if target.receiver != "" || imported == "" || testDeclaration {
		return ""
	}
	if s.module != "" && imported == s.importPathOfDir(target.dir) {
		return "exact"
	}
	if s.module == "" && target.dir != "" && strings.HasSuffix(imported, "/"+target.dir) {
		return "by-name"
	}
	return ""
}

// StructCallee is one call made from inside a symbol, with the declarations
// its name could refer to.
type StructCallee struct {
	Call       string   `json:"call"`
	Line       int      `json:"line"`
	Candidates []string `json:"candidates,omitempty"` // "ref @ file:line"
}

// Callees returns the calls made inside the functions or methods the query names.
func (s *StructureIndex) Callees(ctx context.Context, query string) ([]StructSymbol, []StructCallee, StructureStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats, err := s.refreshLocked(ctx)
	if err != nil {
		return nil, nil, stats, err
	}
	targets := s.resolveLocked(strings.TrimSpace(query))
	if len(targets) == 0 {
		return nil, nil, stats, nil
	}
	noteCompiledEdgeDeficits(&stats, targets)
	return targets, s.calleesOfLocked(targets), stats, nil
}

func noteCompiledEdgeDeficits(stats *StructureStats, targets []StructSymbol) {
	seen := make(map[string]bool)
	for _, target := range targets {
		if target.Kind == string(codemodel.KindFunctionSignature) && !seen[target.File] {
			seen[target.File] = true
			stats.Deficits = append(stats.Deficits, StructDeficit{Path: target.File, Reason: "runtime call resolution is unavailable for declaration-only signatures"})
		} else if codemodel.IsDeclarationOnlyLang(target.lang) && !seen[target.File] {
			seen[target.File] = true
			stats.Deficits = append(stats.Deficits, StructDeficit{Path: target.File, Reason: "call resolution is unavailable for this language"})
		}
	}
}

// calleesOfLocked is the calls made inside the resolved targets.
func (s *StructureIndex) calleesOfLocked(targets []StructSymbol) []StructCallee {
	byName := make(map[string][]StructSymbol)
	for _, f := range s.files {
		for _, sym := range f.symbols {
			if !codemodel.IsDeclarationOnlyLang(sym.lang) && callableKind(sym.Kind) {
				byName[sym.name] = append(byName[sym.name], sym)
			}
		}
	}
	var out []StructCallee
	for _, t := range targets {
		f := s.files[t.File]
		if f == nil {
			continue
		}
		for _, call := range f.calls {
			if call.callerKey != t.Key || call.Line < t.StartLine || call.Line > t.EndLine {
				continue
			}
			label := call.Name
			if call.Qualifier != "" {
				label = call.Qualifier + "." + call.Name
			}
			callee := StructCallee{Call: label, Line: call.Line}
			if codemodel.IsScriptLang(f.lang) {
				callee.Candidates = scriptCalleeCandidates(call, byName)
			} else {
				for _, c := range byName[call.Name] {
					if s.goCallMatch(f, call, c) != "" {
						callee.Candidates = append(callee.Candidates, fmt.Sprintf("%s @ %s:%d", c.Ref, c.File, c.StartLine))
					}
				}
			}
			// The candidates are returned whole. callees_of pages the rendered
			// rows with an announced offset, and the working-context ledger
			// archives an oversized answer behind a recall handle; cutting here
			// hid valid resolution targets on overloaded names behind an
			// ellipsis the model could not redeem.
			out = append(out, callee)
		}
	}
	return out
}

// Unreferenced returns the Go, Python, TypeScript and JavaScript declarations
// under a path whose name occurs nowhere in the tree except at its own
// declaration. It is conservative on purpose: a name used anywhere, as a call,
// a value or a field, counts as a reference, so everything it returns is
// unreferenced by name. Entry points the toolchain calls (main, init, Test*,
// Benchmark*, Example*, Fuzz*) are left out, as are Python dunder names.
func (s *StructureIndex) Unreferenced(ctx context.Context, path string) ([]StructSymbol, StructureStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats, err := s.refreshLocked(ctx)
	if err != nil {
		return nil, stats, err
	}
	uses := make(map[string]int)
	decls := make(map[string]int)
	for _, f := range s.files {
		for name, n := range f.idents {
			uses[name] += n
		}
		for _, sym := range f.symbols {
			if sym.Kind != string(codemodel.KindFunctionSignature) && (sym.lang == codemodel.LangGo || codemodel.IsScriptLang(sym.lang)) {
				decls[sym.name]++
			}
		}
	}
	scope := s.scopeLocked(path)
	var out []StructSymbol
	seenUnsupported := make(map[string]bool)
	for canonical, f := range s.files {
		if codemodel.IsDeclarationOnlyLang(f.lang) && scope(canonical, f) && !seenUnsupported[f.lang] {
			seenUnsupported[f.lang] = true
			stats.Deficits = append(stats.Deficits, StructDeficit{Path: path, Reason: fmt.Sprintf("unreferenced-symbol analysis is unavailable for %s", f.lang)})
		}
		if (f.lang != codemodel.LangGo && !codemodel.IsScriptLang(f.lang)) || !scope(canonical, f) {
			continue
		}
		for _, sym := range f.symbols {
			if sym.name == "_" || sym.Kind == string(codemodel.KindFunctionSignature) || sym.Kind == string(codemodel.KindSyntaxError) || isToolchainEntryPoint(sym.name) || pythonDunder(sym) || uses[sym.name] > decls[sym.name] {
				continue
			}
			out = append(out, sym)
		}
	}
	sortSymbols(out)
	return out, stats, nil
}

// callableKind is a declaration callers_of and callees_of will resolve.
// A hook or a component is still a function; the index stores the role as
// its kind so a query for the thing the tools printed finds it.
func callableKind(kind string) bool {
	switch kind {
	case "function", "method", "hook", "component":
		return true
	}
	return false
}

// scriptCallMatch ties a scoped call to one target. A bound call matches only
// the declaration scope resolution named, so an external module and a
// same-spelled local do not fall through onto every method of that name. An
// unbound qualifier is by-name, the same idea as a Go call through a value.
func scriptCallMatch(call StructCall, t StructSymbol) string {
	if call.Local {
		return ""
	}
	if call.Bound {
		if call.TargetFile != "" && call.TargetFile == t.File && call.TargetName == t.name && call.TargetRecv == t.receiver {
			return "exact"
		}
		return ""
	}
	if call.Qualifier != "" && t.receiver != "" && call.Name == t.name {
		return "by-name"
	}
	return ""
}

func scriptCalleeCandidates(call StructCall, byName map[string][]StructSymbol) []string {
	if call.Local {
		return nil
	}
	var out []string
	add := func(c StructSymbol) {
		out = append(out, fmt.Sprintf("%s @ %s:%d", c.Ref, c.File, c.StartLine))
	}
	if call.Bound && call.TargetName != "" {
		for _, c := range byName[call.TargetName] {
			if call.TargetFile != "" && c.File == call.TargetFile && c.name == call.TargetName && c.receiver == call.TargetRecv {
				add(c)
			}
		}
		return out
	}
	if call.Qualifier != "" {
		for _, c := range byName[call.Name] {
			if c.receiver != "" {
				add(c)
			}
		}
	}
	return out
}

// pythonDunder is a Python special method (__init__, __all__). The language
// calls it; a name count of one does not make it dead code.
func pythonDunder(sym StructSymbol) bool {
	return sym.lang == codemodel.LangPython && len(sym.name) > 4 && strings.HasPrefix(sym.name, "__") && strings.HasSuffix(sym.name, "__")
}

func isToolchainEntryPoint(name string) bool {
	if name == "main" || name == "init" || name == "TestMain" {
		return true
	}
	for _, prefix := range []string{"Test", "Benchmark", "Example", "Fuzz"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
