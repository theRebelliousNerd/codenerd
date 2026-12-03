package world

import (
	"bytes"
	"codenerd/internal/core"
	"codenerd/internal/logging"
	"codenerd/internal/types"
	"codenerd/internal/workspace"
	"codenerd/internal/world/codemodel"
	"crypto/sha256"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// FileScope manages the 1-hop dependency scope for Code DOM.
// When a file is "opened", it loads the file plus its direct imports
// and files that directly import it.
type FileScope struct {
	mu     sync.RWMutex
	diagMu sync.Mutex
	cbMu   sync.RWMutex

	// ActiveFile is the primary file being worked on
	ActiveFile string

	// InScope contains the observed filesystem paths (active + 1-hop).
	InScope []string

	// scopeFiles indexes those same observations by their published file key.
	scopeFiles map[string][]string

	// Elements contains all code elements in scope
	Elements []CodeElement

	// OutboundDeps maps file -> import paths (files this file imports)
	OutboundDeps map[string][]string

	// InboundDeps maps file -> files that import it
	InboundDeps map[string][]string

	// FileHashes maps file -> content hash for change detection
	FileHashes map[string]string

	// ProjectRoot is the root directory for resolving imports
	ProjectRoot string

	// ModulePath is the Go module path (from go.mod)
	ModulePath string

	// ParserFactory for polyglot parsing
	parserFactory *ParserFactory

	// Fact callback for injecting facts to kernel
	factCallback func(core.Fact)

	// diagnosticFacts captures non-element scope facts (encoding issues, parse errors,
	// generated-code warnings, etc.) so they can be included in ScopeFacts even when
	// no callback is wired.
	diagnosticFacts     []core.Fact
	diagnosticFactIndex map[string]struct{}
}

// NewFileScope creates a new FileScope.
func NewFileScope(projectRoot string) *FileScope {
	logging.World("Creating new FileScope for project: %s", projectRoot)
	return &FileScope{
		InScope:             make([]string, 0),
		Elements:            make([]CodeElement, 0),
		OutboundDeps:        make(map[string][]string),
		InboundDeps:         make(map[string][]string),
		FileHashes:          make(map[string]string),
		ProjectRoot:         projectRoot,
		parserFactory:       DefaultParserFactory(projectRoot),
		diagnosticFacts:     make([]core.Fact, 0),
		diagnosticFactIndex: make(map[string]struct{}),
	}
}

// SetFactCallback sets the callback for fact injection to the kernel.
func (s *FileScope) SetFactCallback(callback func(core.Fact)) {
	s.cbMu.Lock()
	defer s.cbMu.Unlock()
	s.factCallback = callback
	logging.WorldDebug("Fact callback registered for FileScope")
}

func (s *FileScope) resetDiagnostics() {
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	s.diagnosticFacts = nil
	s.diagnosticFactIndex = make(map[string]struct{})
}

func (s *FileScope) recordDiagnosticFact(fact core.Fact) {
	s.diagMu.Lock()
	defer s.diagMu.Unlock()

	if s.diagnosticFactIndex == nil {
		s.diagnosticFactIndex = make(map[string]struct{})
	}
	key := fact.String()
	if _, exists := s.diagnosticFactIndex[key]; exists {
		return
	}
	s.diagnosticFactIndex[key] = struct{}{}
	s.diagnosticFacts = append(s.diagnosticFacts, fact)
}

// Open opens a file and loads its 1-hop dependency scope.
func (s *FileScope) Open(path string) error {
	timer := logging.StartTimer(logging.CategoryWorld, "FileScope.Open")
	logging.World("Opening file scope for: %s", path)

	s.mu.Lock()
	defer s.mu.Unlock()

	// New scope session: clear per-scope diagnostics.
	s.resetDiagnostics()

	// Resolve to absolute path
	absPath, err := filepath.Abs(path)
	if err != nil {
		logging.Get(logging.CategoryWorld).Error("Failed to resolve path: %s - %v", path, err)
		return err
	}
	logging.WorldDebug("Resolved absolute path: %s", absPath)

	s.resetScopeFiles(absPath)
	lang := detectLanguage(filepath.Ext(absPath), absPath)
	if lang != "go" {
		// Declaration-only models have no source-backed inference about what
		// adjacent files belong to the active file's compilation unit.
		if !compiledWorldLanguage(absPath) || lang == codemodel.LangRust {
			// Include sibling files of the same language type (0-hop scope)
			// Similar to how Go includes all files in the same package directory
			pkgDir := filepath.Dir(absPath)
			if entries, err := os.ReadDir(pkgDir); err == nil {
				supportedExts := s.getSupportedExtensionsForLang(lang)
				for _, entry := range entries {
					if entry.IsDir() {
						continue
					}
					name := entry.Name()
					fileExt := strings.ToLower(filepath.Ext(name))
					// Check if this file has a supported extension for the same language
					if slices.Contains(supportedExts, fileExt) && (!compiledWorldLanguage(name) || lang == codemodel.LangRust) {
						s.addScopeFile(filepath.Join(pkgDir, name))
					}
				}
			}
		}

		var loadErrors int
		for _, file := range s.InScope {
			if err := s.loadFile(file); err != nil {
				logging.Get(logging.CategoryWorld).Warn("Failed to load file in scope: %s - %v", file, err)
				loadErrors++
			}
		}
		logging.World("Loaded %d files (%d errors), extracted %d elements", len(s.InScope)-loadErrors, loadErrors, len(s.Elements))
		s.emitScopeFacts()
		timer.StopWithInfo()
		return nil
	}

	// Detect module path from go.mod
	if err := s.detectModulePath(); err != nil {
		logging.WorldDebug("Module path detection failed (non-fatal): %v", err)
	} else {
		logging.WorldDebug("Detected module path: %s", s.ModulePath)
	}

	// 0. For Go, include all non-test files in the same package directory.
	// Go packages compile as a unit; sibling files are effectively 0-hop dependencies.
	pkgDir := filepath.Dir(absPath)
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		logging.WorldDebug("Failed to read package dir (non-fatal): %v", err)
	} else {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if !strings.HasSuffix(name, ".go") {
				continue
			}
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			s.addScopeFile(filepath.Join(pkgDir, name))
		}
	}

	// 1. Parse active file and find its imports
	logging.WorldDebug("Finding outbound dependencies for: %s", filepath.Base(absPath))
	outbound, err := s.findOutboundDeps(absPath)
	if err != nil {
		logging.Get(logging.CategoryWorld).Error("Failed to find outbound deps: %v", err)
		return err
	}
	s.OutboundDeps[absPath] = outbound
	logging.WorldDebug("Found %d outbound dependencies", len(outbound))

	// 2. Find files that import the active file
	logging.WorldDebug("Finding inbound dependencies for: %s", filepath.Base(absPath))
	inbound, err := s.findInboundDeps(absPath)
	if err != nil {
		logging.WorldDebug("Inbound deps search failed (non-fatal): %v", err)
		inbound = []string{}
	}
	s.InboundDeps[absPath] = inbound
	logging.WorldDebug("Found %d inbound dependencies", len(inbound))

	// 3. Add 1-hop files to scope
	for _, dep := range outbound {
		resolved := s.resolveImportPath(dep)
		if resolved != "" && s.addScopeFile(resolved) {
			logging.WorldDebug("Added outbound dep to scope: %s", filepath.Base(resolved))
		}
	}

	for _, dep := range inbound {
		if s.addScopeFile(dep) {
			logging.WorldDebug("Added inbound dep to scope: %s", filepath.Base(dep))
		}
	}

	logging.World("Total files in scope: %d", len(s.InScope))

	// 4. Parse all files in scope and extract elements
	var loadErrors int
	for _, file := range s.InScope {
		if err := s.loadFile(file); err != nil {
			logging.Get(logging.CategoryWorld).Warn("Failed to load file in scope: %s - %v", file, err)
			loadErrors++
			continue
		}
	}
	logging.World("Loaded %d files (%d errors), extracted %d elements", len(s.InScope)-loadErrors, loadErrors, len(s.Elements))

	// 5. Emit facts
	s.emitScopeFacts()

	timer.StopWithInfo()
	return nil
}

// Refresh re-parses all in-scope files and updates element refs.
// Call this after an edit to update line numbers.
func (s *FileScope) Refresh() error {
	timer := logging.StartTimer(logging.CategoryWorld, "FileScope.Refresh")
	s.mu.Lock()
	defer s.mu.Unlock()
	logging.World("Refreshing file scope (%d files)", len(s.InScope))

	s.resetDiagnostics()
	s.Elements = nil
	files := s.InScope
	s.InScope = nil
	s.scopeFiles = make(map[string][]string, len(files))
	s.FileHashes = make(map[string]string, len(files))
	var loadErrors int

	for _, file := range files {
		if !s.addScopeFile(file) {
			continue
		}
		if err := s.loadFile(file); err != nil {
			logging.Get(logging.CategoryWorld).Warn("Refresh failed for: %s - %v", file, err)
			loadErrors++
			continue
		}
	}

	s.emitScopeFacts()
	timer.Stop()
	logging.World("Scope refresh complete: %d files, %d elements, %d errors", len(s.InScope), len(s.Elements), loadErrors)
	return nil
}

// GetElement returns an element by ref.
func (s *FileScope) GetElement(ref string) *CodeElement {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return GetElement(s.Elements, ref)
}

// GetElementBody returns the body text of an element by ref.
func (s *FileScope) GetElementBody(ref string) string {
	elem := s.GetElement(ref)
	if elem == nil {
		return ""
	}
	return elem.Body
}

// QueryElements returns elements matching a filter function.
func (s *FileScope) QueryElements(filter func(CodeElement) bool) []CodeElement {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var result []CodeElement
	for _, e := range s.Elements {
		if filter(e) {
			result = append(result, e)
		}
	}
	return result
}

// GetElementsByFile returns all elements in a specific file.
func (s *FileScope) GetElementsByFile(path string) []CodeElement {
	s.mu.RLock()
	defer s.mu.RUnlock()

	file := s.scopeFileLocked(s.fsPath(path))
	if file == "" {
		return nil
	}
	var result []CodeElement
	for _, elem := range s.Elements {
		if elem.File == file {
			result = append(result, elem)
		}
	}
	return result
}

// IsInScope checks if a file is in the current scope.
func (s *FileScope) IsInScope(path string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.scopeFileLocked(s.fsPath(path)) != ""
}

// Close clears the current scope.
func (s *FileScope) Close() {
	logging.World("Closing FileScope")
	s.mu.Lock()
	defer s.mu.Unlock()

	s.resetDiagnostics()
	logging.WorldDebug("Clearing scope: %d files, %d elements", len(s.InScope), len(s.Elements))
	s.resetScopeFiles("")
}

// getSupportedExtensionsForLang returns the file extensions associated with a language.
// Used for including sibling files of the same language in scope.
func (s *FileScope) getSupportedExtensionsForLang(lang string) []string {
	switch lang {
	case "go":
		return []string{".go"}
	case "python":
		return []string{".py", ".pyw", ".pyi"}
	case "typescript":
		return []string{".ts", ".tsx", ".mts", ".cts"}
	case "javascript":
		return []string{".js", ".jsx", ".mjs", ".cjs"}
	case "rust":
		return []string{".rs"}
	case "mangle":
		return []string{".mg", ".dl", ".mangle"}
	default:
		// Try to get extensions from parser factory
		if s.parserFactory != nil {
			return s.parserFactory.SupportedExtensions()
		}
		return nil
	}
}

// loadFile parses a file and adds its elements to the scope.
// It detects encoding issues and emits appropriate facts.
func (s *FileScope) loadFile(path string) error {
	start := time.Now()
	logging.WorldDebug("Loading file: %s", filepath.Base(path))

	// Check if we have a parser for this file type
	if s.parserFactory != nil && !s.parserFactory.HasParser(path) {
		lang := detectLanguage(filepath.Ext(path), path)
		logging.WorldDebug("Skipping unsupported language for Code DOM: %s (lang=%s)", filepath.Base(path), lang)
		return nil
	}

	// Read file content first for validation
	content, err := os.ReadFile(path)
	if err != nil {
		logging.Get(logging.CategoryWorld).Error("File not found: %s - %v", path, err)
		s.emitErrorFact("file_not_found", path, err.Error())
		return err
	}

	// Check file size thresholds (> 1MB or > 10K lines is "large")
	byteSize := int64(len(content))
	lines := strings.Split(string(content), "\n")
	lineCount := len(lines)
	isLarge := byteSize > 1024*1024 || lineCount > 10000

	// Update hash early so it is available even if parsing fails.
	hash := computeFileHash(content)
	s.FileHashes[path] = hash

	if isLarge {
		logging.Get(logging.CategoryWorld).Warn("Large file detected: %s (%d lines, %d bytes)", filepath.Base(path), lineCount, byteSize)
		s.emitFact(core.Fact{
			Predicate: "large_file_warning",
			Args:      []any{s.factPath(path), int64(lineCount), byteSize},
		})
	}

	// Detect encoding issues
	encoding := detectEncoding(content)
	if encoding.HasBOM {
		logging.Get(logging.CategoryWorld).Warn("BOM detected in file: %s (%s)", filepath.Base(path), encoding.BOMType)
		s.emitFact(core.Fact{
			Predicate: "encoding_issue",
			Args:      []any{s.factPath(path), "/bom_detected"},
		})
	}
	if encoding.MixedLineEnding {
		logging.Get(logging.CategoryWorld).Warn("Mixed line endings in file: %s", filepath.Base(path))
		s.emitFact(core.Fact{
			Predicate: "encoding_issue",
			Args:      []any{s.factPath(path), "/crlf_inconsistent"},
		})
	}
	if !encoding.IsValidUTF8 {
		logging.Get(logging.CategoryWorld).Warn("Invalid UTF-8 in file: %s", filepath.Base(path))
		s.emitFact(core.Fact{
			Predicate: "encoding_issue",
			Args:      []any{s.factPath(path), "/non_utf8"},
		})
	}

	// Parse with panic recovery
	logging.WorldDebug("Parsing file for code elements: %s", filepath.Base(path))
	elements, parseErr := s.safeParseFile(path)
	if parseErr != nil {
		logging.Get(logging.CategoryWorld).Error("Parse error: %s - %v", filepath.Base(path), parseErr)
		s.emitErrorFact("parse_error", path, parseErr.Error())
		return parseErr
	}

	s.Elements = append(s.Elements, elements...)
	logging.WorldDebug("Extracted %d code elements from: %s", len(elements), filepath.Base(path))

	// Go-specific pattern detection
	lang := detectLanguage(filepath.Ext(path), path)
	if lang == "go" {
		// Detect code patterns (generated code, API clients, CGo, etc.)
		patterns := DetectCodePatterns(string(content), elements)
		patternFacts := patterns.ToPatternFacts(s.factPath(path), elements)
		for _, fact := range patternFacts {
			s.emitFact(fact)
		}

		// Warn if editing generated code. The per-element edit_unsafe(Ref,
		// /generated_code) facts are derived by policy/codedom_edit.mg from
		// the generated_code/3 fact emitted just above; a file-keyed copy
		// was emitted here too, into a predicate declared over a Ref.
		if patterns.IsGenerated {
			logging.Get(logging.CategoryWorld).Warn("Generated code detected: %s (generator: %s)", filepath.Base(path), patterns.Generator)
		}
	}

	hashPreview := hash
	if len(hashPreview) > 16 {
		hashPreview = hashPreview[:16]
	}
	logging.WorldDebug("File loaded: %s (hash=%s, %d elements, %v)", filepath.Base(path), hashPreview, len(elements), time.Since(start))

	return nil
}

// safeParseFile wraps parser.ParseFile with panic recovery.
// Uses the parser factory for polyglot support when available.
func (s *FileScope) safeParseFile(path string) (elements []CodeElement, err error) {
	defer func() {
		if r := recover(); r != nil {
			logging.Get(logging.CategoryWorld).Error("Panic during parse of %s: %v", filepath.Base(path), r)
			err = fmt.Errorf("panic during parse: %v", r)
		}
	}()

	// Try parser factory first for polyglot support
	if s.parserFactory != nil && s.parserFactory.HasParser(path) {
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, readErr
		}
		result, parseErr := s.parserFactory.ParseWithFacts(path, content)
		if parseErr != nil {
			return nil, parseErr
		}
		// Emit language-specific facts
		for _, fact := range result.LanguageFacts {
			s.emitFact(fact)
		}
		return result.Elements, nil
	}

	return nil, fmt.Errorf("no parser factory registered for file: %s", filepath.Base(path))
}

// emitFact emits a single fact via the callback.
func (s *FileScope) emitFact(fact core.Fact) {
	s.recordDiagnosticFact(fact)

	s.cbMu.RLock()
	callback := s.factCallback
	s.cbMu.RUnlock()
	if callback != nil {
		callback(fact)
	}
}

// emitErrorFact emits an error fact with timestamp.
func (s *FileScope) emitErrorFact(predicate, path, errMsg string) {
	ts := time.Now().Unix()
	path = s.factPath(path)
	var args []any
	switch predicate {
	case "file_not_found":
		args = []any{path, ts}
	case "scope_refresh_failed":
		args = []any{path, errMsg}
	case "parse_error":
		args = []any{path, errMsg, ts}
	default:
		args = []any{path, errMsg, ts}
	}
	s.emitFact(core.Fact{
		Predicate: predicate,
		Args:      args,
	})
}

// VerifyFileHash checks if a file has been modified since it was loaded.
// Returns true if the file is unchanged, false if it was modified externally.
func (s *FileScope) VerifyFileHash(path string) (bool, error) {
	path = s.fsPath(path)
	logging.WorldDebug("Verifying hash for: %s", filepath.Base(path))

	s.mu.RLock()
	expectedHash, exists := s.FileHashes[path]
	if !exists {
		if observed := s.scopeFileLocked(path); observed != "" {
			path = observed
			expectedHash, exists = s.FileHashes[path]
		}
	}
	s.mu.RUnlock()

	if !exists {
		logging.Get(logging.CategoryWorld).Warn("Hash verification failed - file not in scope: %s", path)
		return false, fmt.Errorf("file not in scope: %s", path)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		logging.Get(logging.CategoryWorld).Error("Hash verification failed - read error: %s - %v", path, err)
		return false, err
	}

	actualHash := computeFileHash(content)
	if actualHash != expectedHash {
		logging.Get(logging.CategoryWorld).Warn("Hash mismatch detected: %s (expected=%s, actual=%s)", filepath.Base(path), expectedHash[:16], actualHash[:16])
		s.emitFact(core.Fact{
			Predicate: "file_hash_mismatch",
			Args:      []any{s.factPath(path), expectedHash, actualHash},
		})
		return false, nil
	}

	logging.WorldDebug("Hash verified for: %s", filepath.Base(path))
	return true, nil
}

// ValidateElementRef checks if an element reference is still valid.
// Returns the element if valid, nil and an error otherwise.
func (s *FileScope) ValidateElementRef(ref string) (*CodeElement, error) {
	// Get element under read lock
	s.mu.RLock()
	elem := GetElement(s.Elements, ref)
	if elem == nil {
		s.mu.RUnlock()
		return nil, fmt.Errorf("element not found: %s", ref)
	}
	// Copy the file path before releasing lock
	filePath := elem.File
	s.mu.RUnlock()

	// Verify the file hasn't changed (without holding lock)
	valid, err := s.VerifyFileHash(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to verify file: %w", err)
	}
	if !valid {
		s.emitFact(core.Fact{
			Predicate: "element_stale",
			Args:      []any{ref, "file_modified"},
		})
		return nil, fmt.Errorf("element stale: file was modified externally")
	}

	// Re-acquire lock to return element (it could have changed, but caller should handle)
	s.mu.RLock()
	elem = GetElement(s.Elements, ref)
	s.mu.RUnlock()

	return elem, nil
}

// RefreshWithRetry attempts to refresh the scope with retry logic.
func (s *FileScope) RefreshWithRetry(maxRetries int) error {
	var lastErr error
	for i := range maxRetries {
		if err := s.Refresh(); err != nil {
			lastErr = err
			// Brief pause before retry
			time.Sleep(time.Duration(50*(i+1)) * time.Millisecond)
			continue
		}
		return nil
	}
	if lastErr != nil {
		s.emitErrorFact("scope_refresh_failed", s.ActiveFile, lastErr.Error())
	}
	return lastErr
}

// findOutboundDeps finds import paths from a Go file.
func (s *FileScope) findOutboundDeps(path string) ([]string, error) {
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}

	var imports []string
	for _, imp := range node.Imports {
		importPath := strings.Trim(imp.Path.Value, "\"")
		imports = append(imports, importPath)
	}
	return imports, nil
}

// findInboundDeps finds files in the project that import the given file's package.
func (s *FileScope) findInboundDeps(path string) ([]string, error) {
	// Get the package name of the target file
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, path, nil, parser.PackageClauseOnly)
	if err != nil {
		return nil, err
	}
	pkgName := node.Name.Name

	// Get the import path for this package
	pkgImportPath := s.getImportPathForFile(path)
	if pkgImportPath == "" {
		return nil, nil // Can't determine import path
	}

	var inbound []string

	mem, memErr := workspace.For(s.ProjectRoot)
	if memErr != nil {
		return nil, memErr
	}
	if err := mem.Refresh(); err != nil {
		return nil, err
	}

	// Walk project to find files that import this package
	err = filepath.Walk(s.ProjectRoot, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // Skip errors
		}
		member, admErr := mem.Admit(p, info.IsDir())
		if admErr != nil {
			return admErr
		}
		if !member || info.IsDir() {
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		if p == path {
			return nil // Skip self
		}

		// Check if this file imports the target package
		imports, _ := s.findOutboundDeps(p)
		for _, imp := range imports {
			if imp == pkgImportPath || strings.HasSuffix(imp, "/"+pkgName) {
				inbound = append(inbound, p)
				break
			}
		}
		return nil
	})

	return inbound, err
}

// resolveImportPath resolves an import path to an absolute file path.
func (s *FileScope) resolveImportPath(importPath string) string {
	// Standard library: skip
	if !strings.Contains(importPath, ".") && !strings.Contains(importPath, "/") {
		return ""
	}

	// Module-relative import
	if s.ModulePath != "" && strings.HasPrefix(importPath, s.ModulePath) {
		relative := strings.TrimPrefix(importPath, s.ModulePath)
		relative = strings.TrimPrefix(relative, "/")
		pkgDir := filepath.Join(s.ProjectRoot, relative)

		// Find first .go file in package
		entries, err := os.ReadDir(pkgDir)
		if err != nil {
			return ""
		}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
				return filepath.Join(pkgDir, entry.Name())
			}
		}
	}

	return ""
}

// getImportPathForFile returns the import path for a file's package.
func (s *FileScope) getImportPathForFile(path string) string {
	if s.ModulePath == "" {
		return ""
	}

	absPath := s.fsPath(path)
	dir := filepath.Dir(absPath)

	relPath, err := filepath.Rel(s.ProjectRoot, dir)
	if err != nil {
		return ""
	}

	// Convert to forward slashes for import path
	relPath = strings.ReplaceAll(relPath, "\\", "/")
	if relPath == "." {
		return s.ModulePath
	}
	return s.ModulePath + "/" + relPath
}

// detectModulePath reads the go.mod file to find the module path.
func (s *FileScope) detectModulePath() error {
	modPath := filepath.Join(s.ProjectRoot, "go.mod")
	content, err := os.ReadFile(modPath)
	if err != nil {
		return err
	}

	lines := strings.SplitSeq(string(content), "\n")
	for line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			s.ModulePath = strings.TrimSpace(strings.TrimPrefix(line, "module"))
			return nil
		}
	}
	return fmt.Errorf("module directive not found in go.mod")
}

// factPath is the identity a fact carries for p. The scope keeps every path
// absolute internally (it opens, hashes and re-parses them), but a fact keyed
// by an absolute path joins nothing the scanners emitted for the same file:
// file_topology, dependency_link, code_defines and modified are all canonical
// (types.CanonicalPath), and seven policy rules joining the two families were
// dead for as long as this family was absolute.
func (s *FileScope) factPath(p string) string {
	if s.parserFactory != nil && s.parserFactory.projectRoot == s.ProjectRoot {
		return s.parserFactory.canonicalPath(p)
	}
	return types.CanonicalPath(s.ProjectRoot, p)
}

// fsPath accepts either a canonical identity or an absolute path and returns
// the absolute spelling used to query the scope. Lookups used filepath.Abs on
// the argument, which resolves against the process working directory rather
// than the project root, so a canonical identity coming back from a fact
// resolved to the wrong file whenever the process was not chdir'd into the
// workspace.
func (s *FileScope) fsPath(p string) string {
	abs, err := filepath.Abs(types.ResolveWorkspacePath(s.ProjectRoot, p))
	if err != nil {
		return p
	}
	return abs
}

// resetScopeFiles installs a new scope under s.mu. Closing the scope uses
// the same reset so no previous spelling can hit the next generation.
func (s *FileScope) resetScopeFiles(active string) {
	s.ActiveFile = active
	s.InScope = nil
	s.Elements = nil
	s.OutboundDeps = make(map[string][]string)
	s.InboundDeps = make(map[string][]string)
	s.FileHashes = make(map[string]string)
	s.scopeFiles = make(map[string][]string)
	if active != "" {
		s.addScopeFile(active)
	}
}

// addScopeFile records one observation under s.mu. Distinct lexical workspace
// names remain distinct even when they are links to the same file.
func (s *FileScope) addScopeFile(path string) bool {
	key := s.factPath(path)
	observations := s.scopeFiles[key]
	if matchingScopeFile(path, observations) != "" {
		return false
	}
	s.InScope = append(s.InScope, path)
	s.scopeFiles[key] = append(observations, path)
	return true
}

func (s *FileScope) scopeFileLocked(path string) string {
	if slices.Contains(s.InScope, path) {
		return path
	}
	return matchingScopeFile(path, s.scopeFiles[s.factPath(path)])
}

// matchingScopeFile only compares candidates with the same logical file key.
// For different spellings, confirm both still address the same filesystem
// object before reusing the recorded observation.
func matchingScopeFile(path string, observations []string) string {
	if slices.Contains(observations, path) {
		return path
	}
	if len(observations) == 0 {
		return ""
	}
	requested, err := os.Stat(path)
	if err != nil {
		return ""
	}
	for _, observed := range observations {
		if current, err := os.Stat(observed); err == nil && os.SameFile(requested, current) {
			return observed
		}
	}
	return ""
}

// emitScopeFacts emits Mangle facts for the current scope.
func (s *FileScope) emitScopeFacts() {
	s.cbMu.RLock()
	callback := s.factCallback
	s.cbMu.RUnlock()
	if callback == nil {
		return
	}

	// Emit active_file fact
	callback(core.Fact{
		Predicate: "active_file",
		Args:      []any{s.factPath(s.ActiveFile)},
	})

	// Emit file_in_scope facts
	for _, file := range s.InScope {
		hash := s.FileHashes[file]
		lineCount := 0
		if lines, err := readFileLines(file); err == nil {
			lineCount = len(lines)
		}
		lang := detectLanguage(filepath.Ext(file), file)
		callback(core.Fact{
			Predicate: "file_in_scope",
			Args:      []any{s.factPath(file), hash, "/" + lang, int64(lineCount)},
		})
	}

	// Emit code element facts
	for _, elem := range s.Elements {
		for _, fact := range types.RelabelPathArgs(elem.ToFacts(), elem.File, s.factPath(elem.File)) {
			callback(fact)
		}
	}
}

// readFileLines reads a file and returns its lines.
func readFileLines(path string) ([]string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return strings.Split(string(content), "\n"), nil
}

// computeFileHash computes a SHA256 hash of file content.
func computeFileHash(content []byte) string {
	if len(content) == 0 {
		return "empty"
	}
	hash := sha256.Sum256(content)
	return fmt.Sprintf("%x", hash[:8]) // First 8 bytes = 16 hex chars
}

// EncodingInfo contains file encoding detection results.
type EncodingInfo struct {
	HasBOM          bool
	BOMType         string // "utf8", "utf16le", "utf16be"
	HasCRLF         bool
	HasLF           bool
	MixedLineEnding bool
	IsValidUTF8     bool
}

// detectEncoding analyzes file content for encoding issues.
func detectEncoding(content []byte) EncodingInfo {
	info := EncodingInfo{
		IsValidUTF8: utf8.Valid(content),
	}

	// Check for BOM (Byte Order Mark)
	if len(content) >= 3 && bytes.Equal(content[:3], []byte{0xEF, 0xBB, 0xBF}) {
		info.HasBOM = true
		info.BOMType = "utf8"
	} else if len(content) >= 2 {
		if bytes.Equal(content[:2], []byte{0xFF, 0xFE}) {
			info.HasBOM = true
			info.BOMType = "utf16le"
		} else if bytes.Equal(content[:2], []byte{0xFE, 0xFF}) {
			info.HasBOM = true
			info.BOMType = "utf16be"
		}
	}

	// Check line endings
	info.HasCRLF = bytes.Contains(content, []byte{'\r', '\n'})
	// Check for standalone LF (not preceded by CR)
	for i := range content {
		if content[i] == '\n' {
			if i == 0 || content[i-1] != '\r' {
				info.HasLF = true
				break
			}
		}
	}
	info.MixedLineEnding = info.HasCRLF && info.HasLF

	return info
}

// FileLoadResult contains the result of loading a file with metadata.
type FileLoadResult struct {
	Path        string
	Elements    []CodeElement
	Hash        string
	LineCount   int
	Encoding    EncodingInfo
	ParseError  error
	LoadTime    time.Time
	ByteSize    int64
	IsLargeFile bool // > 10K lines or > 1MB
}

// ScopeFacts returns all current scope facts as a slice.
func (s *FileScope) ScopeFacts() []core.Fact {
	s.mu.RLock()
	activeFile := s.ActiveFile
	inScope := append([]string(nil), s.InScope...)
	elements := append([]CodeElement(nil), s.Elements...)
	fileHashes := make(map[string]string, len(s.FileHashes))
	maps.Copy(fileHashes, s.FileHashes)
	s.mu.RUnlock()

	var facts []core.Fact

	// Active file
	if activeFile != "" {
		facts = append(facts, core.Fact{
			Predicate: "active_file",
			Args:      []any{s.factPath(activeFile)},
		})
	}

	// Files in scope
	for _, file := range inScope {
		hash := fileHashes[file]
		lineCount := 0
		if lines, err := readFileLines(file); err == nil {
			lineCount = len(lines)
		}
		lang := detectLanguage(filepath.Ext(file), file)
		facts = append(facts, core.Fact{
			Predicate: "file_in_scope",
			Args:      []any{s.factPath(file), hash, "/" + lang, int64(lineCount)},
		})
	}

	// Elements
	for _, elem := range elements {
		facts = append(facts, types.RelabelPathArgs(elem.ToFacts(), elem.File, s.factPath(elem.File))...)
	}

	// Per-scope diagnostics/meta facts
	s.diagMu.Lock()
	if len(s.diagnosticFacts) > 0 {
		facts = append(facts, append([]core.Fact(nil), s.diagnosticFacts...)...)
	}
	s.diagMu.Unlock()

	return facts
}

// =============================================================================
// CORE.CODESCOPE INTERFACE ADAPTER METHODS
// =============================================================================
// These methods adapt FileScope to satisfy the core.CodeScope interface
// by converting world.CodeElement to core.CodeElement.

// toCoreElement converts a world.CodeElement to core.CodeElement.
func toCoreElement(e *CodeElement) *core.CodeElement {
	if e == nil {
		return nil
	}
	actions := make([]string, len(e.Actions))
	for i, a := range e.Actions {
		actions[i] = string(a)
	}
	return &core.CodeElement{
		Ref:        e.Ref,
		Type:       string(e.Type),
		File:       e.File,
		StartLine:  e.StartLine,
		EndLine:    e.EndLine,
		Signature:  e.Signature,
		Body:       e.Body,
		Parent:     e.Parent,
		Visibility: string(e.Visibility),
		Actions:    actions,
	}
}

// toCoreElements converts a slice of world.CodeElement to core.CodeElement.
func toCoreElements(elements []CodeElement) []core.CodeElement {
	result := make([]core.CodeElement, len(elements))
	for i, e := range elements {
		ce := toCoreElement(&e)
		if ce != nil {
			result[i] = *ce
		}
	}
	return result
}

// GetCoreElement implements core.CodeScope.GetElement.
func (s *FileScope) GetCoreElement(ref string) *core.CodeElement {
	s.mu.RLock()
	defer s.mu.RUnlock()
	elem := GetElement(s.Elements, ref)
	return toCoreElement(elem)
}

// GetCoreElementsByFile implements core.CodeScope.GetElementsByFile.
func (s *FileScope) GetCoreElementsByFile(path string) []core.CodeElement {
	return toCoreElements(s.GetElementsByFile(path))
}

// GetActiveFile returns the currently active file.
func (s *FileScope) GetActiveFile() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ActiveFile
}

// GetInScopeFiles returns all files in the current scope.
func (s *FileScope) GetInScopeFiles() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]string, len(s.InScope))
	copy(result, s.InScope)
	return result
}
