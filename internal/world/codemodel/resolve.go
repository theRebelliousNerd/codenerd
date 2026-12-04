package codemodel

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func displayPath(root, abs string) string {
	abs = filepath.Clean(abs)
	if root == "" {
		return filepath.ToSlash(abs)
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return filepath.ToSlash(abs)
	}
	rel = filepath.ToSlash(rel)
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return filepath.ToSlash(abs)
	}
	return rel
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// resolvePythonModule finds the file a Python import names. level is the
// number of leading dots; an absolute import walks ancestors of the file
// and takes the nearest one that contains the module.
func resolvePythonModule(absFile, root, module string, level int) string {
	if absFile == "" {
		return ""
	}
	dir := filepath.Dir(absFile)
	if level > 0 {
		base := dir
		for i := 1; i < level; i++ {
			parent := filepath.Dir(base)
			if parent == base {
				return ""
			}
			base = parent
		}
		if module == "" {
			return ""
		}
		return probePython(base, module)
	}
	if module == "" {
		return ""
	}
	// `import os.path` probes os/path.py and, failing that, os.py.
	cur := dir
	stop := ""
	if root != "" {
		stop = filepath.Clean(root)
	}
	for i := 0; i < 32; i++ {
		if file := probePython(cur, module); file != "" {
			return file
		}
		if stop != "" && filepath.Clean(cur) == stop {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

func probePython(dir, dotted string) string {
	if dotted == "" {
		return ""
	}
	rel := filepath.Join(strings.Split(dotted, ".")...)
	candidates := []string{
		filepath.Join(dir, rel+".py"),
		filepath.Join(dir, rel, "__init__.py"),
		filepath.Join(dir, rel+".pyi"),
		filepath.Join(dir, rel, "__init__.pyi"),
	}
	for _, c := range candidates {
		if isFile(c) {
			return c
		}
	}
	return ""
}

var jsSourceExts = []string{".ts", ".tsx", ".d.ts", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}

func isRelativeSpec(spec string) bool {
	return spec == "." || spec == ".." || strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../")
}

// resolveTSImport resolves an ESM or require specifier. Relative specifiers
// are resolved from the file's directory; bare specifiers go through the
// nearest tsconfig or jsconfig, including extends.
func resolveTSImport(absFile, root, spec string, viaRequire bool, readConfig ModuleConfigReader) string {
	if absFile == "" || spec == "" {
		return ""
	}
	dir := filepath.Dir(absFile)
	lang := LanguageOf(absFile)
	typed := lang == LangTypeScript || lang == LangTSX
	if isRelativeSpec(spec) {
		return ResolveRelativeECMAScriptImport(absFile, root, spec, viaRequire, readConfig, isFile)
	}
	cfg, err := loadNearestTSConfig(dir, root, readConfig)
	if err != nil || cfg == nil {
		return ""
	}
	if rel, ok := matchTSPaths(cfg.paths, spec); ok {
		base := cfg.base
		if base == "" {
			base = filepath.Dir(cfg.path)
		}
		if file := resolveRelativeJS(base, rel, typed, isFile); file != "" {
			return file
		}
		if file := resolveRelativeJS(base, "./"+rel, typed, isFile); file != "" {
			return file
		}
	}
	if cfg.base != "" {
		if file := resolveRelativeJS(cfg.base, spec, typed, isFile); file != "" {
			return file
		}
		if file := resolveRelativeJS(cfg.base, "./"+spec, typed, isFile); file != "" {
			return file
		}
	}
	return ""
}

// ResolveRelativeECMAScriptImport selects the same relative target as the
// CodeDOM reader, with the caller deciding which absolute file candidates it
// can observe. It never reads module configuration outside readConfig.
func ResolveRelativeECMAScriptImport(absFile, root, spec string, viaRequire bool, readConfig ModuleConfigReader, admitted func(string) bool) string {
	if absFile == "" || !isRelativeSpec(spec) || admitted == nil {
		return ""
	}
	if filepath.Ext(spec) == "" && !implicitRelativeModuleCandidates(absFile, root, viaRequire, readConfig) {
		return ""
	}
	lang := LanguageOf(absFile)
	return resolveRelativeJS(filepath.Dir(absFile), spec, lang == LangTypeScript || lang == LangTSX, admitted)
}

// implicitRelativeModuleCandidates gates extension and index probing where a
// native ESM mode requires an explicit specifier. An explicit .mts/.mjs file
// needs evidence for Bundler-style fallback; NodeNext rejects that fallback.
func implicitRelativeModuleCandidates(absFile, root string, viaRequire bool, readConfig ModuleConfigReader) bool {
	ext := strings.ToLower(filepath.Ext(absFile))
	switch ext {
	case ".mts", ".mjs", ".ts", ".tsx", ".js":
	default:
		return true
	}
	dir := filepath.Dir(absFile)
	cfg, err := loadNearestTSConfig(dir, root, readConfig)
	if err != nil {
		return false
	}
	mode := cfg.resolutionMode()
	if mode == "bundler" {
		return true
	}
	switch ext {
	case ".mts", ".mjs":
		return false
	case ".js":
		// Native Node detects authored ESM syntax without a package type.
		return viaRequire && nearestPackageAllowsImplicit(dir, root, readConfig)
	default:
		if mode == "node16" || mode == "nodenext" {
			return nearestPackageAllowsImplicit(dir, root, readConfig)
		}
		return true
	}
}

func nearestPackageAllowsImplicit(dir, root string, readConfig ModuleConfigReader) bool {
	if readConfig == nil {
		return false
	}
	for current := dir; ; current = filepath.Dir(current) {
		raw, err := readConfig(filepath.Join(current, "package.json"))
		if err == nil {
			var doc struct{ Type string }
			return json.Unmarshal(raw, &doc) == nil && (doc.Type == "" || doc.Type == "commonjs")
		}
		// Only an absent manifest lets a package inherit an outer scope.
		if !os.IsNotExist(err) {
			return false
		}
		if current == root || filepath.Dir(current) == current {
			return true
		}
	}
}

func resolvedECMAScriptImport(absFile, root, spec string, viaRequire bool, readConfig ModuleConfigReader) string {
	if file := resolveTSImport(absFile, root, spec, viaRequire, readConfig); file != "" {
		return displayPath(root, file)
	}
	return ""
}

// ECMAScriptImportCheck compares cached bindings with current filesystem
// targets. Repeated probes share an answer only within one structure refresh.
type ECMAScriptImportCheck struct {
	targets map[ecmascriptImportKey]string
}

type ecmascriptImportKey struct {
	dir, root, extension, spec string
	require                    bool
}

func (c *ECMAScriptImportCheck) Current(absFile, root string, imports []Import, readConfig ModuleConfigReader) bool {
	key := ecmascriptImportKey{
		dir: filepath.Dir(absFile), root: root, extension: strings.ToLower(filepath.Ext(absFile)),
	}
	for _, imp := range imports {
		key.spec = imp.Spec
		key.require = imp.require
		target, found := c.targets[key]
		if !found {
			target = resolvedECMAScriptImport(absFile, root, imp.Spec, imp.require, readConfig)
			if c.targets == nil {
				c.targets = make(map[ecmascriptImportKey]string)
			}
			c.targets[key] = target
		}
		if target != imp.Resolved {
			return false
		}
	}
	return true
}

func resolveRelativeJS(dir, spec string, typed bool, admitted func(string) bool) string {
	base := filepath.Clean(filepath.Join(dir, filepath.FromSlash(spec)))
	ext := filepath.Ext(spec)
	if ext != "" {
		// TypeScript substitutes within the named emitted extension's
		// family before checking the actual JavaScript output file.
		if typed {
			stem := strings.TrimSuffix(base, ext)
			for _, candidate := range typedModuleExtensions(ext) {
				if path := stem + candidate; admitted(path) {
					return path
				}
			}
		}
		if admitted(base) {
			return base
		}
		return ""
	}
	if admitted(base) {
		return base
	}
	for _, e := range jsSourceExts {
		if admitted(base + e) {
			return base + e
		}
	}
	for _, e := range jsSourceExts {
		p := filepath.Join(base, "index"+e)
		if admitted(p) {
			return p
		}
	}
	return ""
}

// typedModuleExtensions lists source candidates for an explicit emitted
// specifier. Other explicit extensions name their existing file directly.
func typedModuleExtensions(ext string) []string {
	switch ext {
	case ".js":
		return []string{".ts", ".tsx", ".d.ts"}
	case ".jsx":
		return []string{".tsx", ".ts", ".d.ts"}
	case ".mjs":
		return []string{".mts", ".d.mts"}
	case ".cjs":
		return []string{".cts", ".d.cts"}
	}
	return nil
}

type tsConfig struct {
	path, base         string
	paths              map[string][]string
	module, resolution string
}

func (c *tsConfig) resolutionMode() string {
	if c == nil {
		return ""
	}
	if c.resolution != "" {
		return c.resolution
	}
	switch c.module {
	case "node16", "node18", "node20":
		return "node16"
	case "nodenext":
		return "nodenext"
	}
	return ""
}

func loadNearestTSConfig(dir, root string, readConfig ModuleConfigReader) (*tsConfig, error) {
	if readConfig == nil {
		return nil, nil
	}
	stop := ""
	if root != "" {
		stop = filepath.Clean(root)
	}
	cur := dir
	for i := 0; i < 32; i++ {
		for _, name := range []string{"tsconfig.json", "jsconfig.json"} {
			p := filepath.Join(cur, name)
			cfg, err := loadTSConfig(p, map[string]bool{}, readConfig)
			if !os.IsNotExist(err) {
				return cfg, err
			}
		}
		if stop != "" && filepath.Clean(cur) == stop {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil, nil
}

func loadTSConfig(path string, seen map[string]bool, readConfig ModuleConfigReader) (*tsConfig, error) {
	path = filepath.Clean(path)
	if seen[path] {
		return nil, fmt.Errorf("cyclic module configuration")
	}
	seen[path] = true
	data, err := readConfig(path)
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stripJSONC(string(data))), &doc); err != nil {
		return nil, err
	}
	cfg := &tsConfig{path: path, paths: map[string][]string{}}
	if raw, ok := doc["extends"]; ok {
		var ext string
		if json.Unmarshal(raw, &ext) == nil && ext != "" && isRelativeSpec(ext) {
			parent := filepath.Join(filepath.Dir(path), filepath.FromSlash(ext))
			if info, err := os.Stat(parent); err == nil && info.IsDir() {
				parent = filepath.Join(parent, "tsconfig.json")
			} else if !strings.HasSuffix(strings.ToLower(parent), ".json") {
				parent += ".json"
			}
			if p, err := loadTSConfig(parent, seen, readConfig); err == nil {
				cfg.base = p.base
				cfg.paths = p.paths
				cfg.module = p.module
				cfg.resolution = p.resolution
			}
		}
	}
	var opts map[string]json.RawMessage
	if raw, ok := doc["compilerOptions"]; ok {
		_ = json.Unmarshal(raw, &opts)
	}
	for name, output := range map[string]*string{"module": &cfg.module, "moduleResolution": &cfg.resolution} {
		var value string
		if raw, ok := opts[name]; ok && json.Unmarshal(raw, &value) == nil {
			*output = strings.ToLower(value)
		}
	}

	if raw, ok := opts["baseUrl"]; ok {
		var base string
		if json.Unmarshal(raw, &base) == nil {
			if base == "" || base == "." {
				cfg.base = filepath.Dir(path)
			} else {
				cfg.base = filepath.Join(filepath.Dir(path), filepath.FromSlash(base))
			}
		}
	}
	if raw, ok := opts["paths"]; ok {
		var paths map[string][]string
		if json.Unmarshal(raw, &paths) == nil && paths != nil {
			cfg.paths = paths
		}
	}
	return cfg, nil
}

// matchTSPaths applies the longest matching paths pattern. A star matches
// across slashes, the way TypeScript's path mapping does.
func matchTSPaths(paths map[string][]string, spec string) (string, bool) {
	bestScore := -1
	best := ""
	for pat, targets := range paths {
		if len(targets) == 0 || targets[0] == "" {
			continue
		}
		star := strings.Index(pat, "*")
		var captured string
		score := 0
		switch {
		case star < 0:
			if pat != spec {
				continue
			}
			score = len(pat) + 1
		default:
			prefix, suffix := pat[:star], pat[star+1:]
			if !strings.HasPrefix(spec, prefix) || !strings.HasSuffix(spec[len(prefix):], suffix) {
				continue
			}
			rest := spec[len(prefix):]
			if len(suffix) > len(rest) {
				continue
			}
			captured = rest[:len(rest)-len(suffix)]
			score = len(prefix)
		}
		if score > bestScore {
			bestScore = score
			repl := targets[0]
			if star >= 0 {
				repl = strings.Replace(repl, "*", captured, 1)
			}
			best = repl
		}
	}
	if bestScore < 0 {
		return "", false
	}
	return best, true
}

// stripJSONC removes comments and trailing commas so encoding/json can read
// a tsconfig. Strings are left intact, including comment-like text inside them.
func stripJSONC(s string) string {
	var b strings.Builder
	inStr := false
	esc := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			b.WriteByte(c)
			if esc {
				esc = false
				continue
			}
			if c == '\\' {
				esc = true
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			b.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '/' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			if i < len(s) {
				b.WriteByte('\n')
			}
			continue
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '*' {
			i += 2
			for i+1 < len(s) && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			if i+1 < len(s) {
				i++
			}
			continue
		}
		b.WriteByte(c)
	}
	out := b.String()
	// Trailing commas before a close. Applied outside strings: the comment
	// strip already copied string contents through unchanged, and a comma
	// inside a string is followed by more string, not by } or ].
	var c strings.Builder
	inStr = false
	esc = false
	for i := 0; i < len(out); i++ {
		ch := out[i]
		if inStr {
			c.WriteByte(ch)
			if esc {
				esc = false
				continue
			}
			if ch == '\\' {
				esc = true
				continue
			}
			if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			c.WriteByte(ch)
			continue
		}
		if ch == ',' {
			j := i + 1
			for j < len(out) && (out[j] == ' ' || out[j] == '\t' || out[j] == '\n' || out[j] == '\r') {
				j++
			}
			if j < len(out) && (out[j] == '}' || out[j] == ']') {
				continue
			}
		}
		c.WriteByte(ch)
	}
	return c.String()
}
