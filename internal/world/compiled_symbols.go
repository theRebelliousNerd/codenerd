package world

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"strconv"
	"strings"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/tools"
	"codenerd/internal/world/codemodel"
)

const compiledSymbolVersion = 8
const cppSymbolVersion = 9
const kotlinSymbolVersion = 9
const luaSymbolVersion = 1
const scalaSymbolVersion = 1
const rSymbolVersion = 1
const powerShellSymbolVersion = 1
const cssSymbolVersion = 1
const htmlSymbolVersion = 1

var compiledSymbolStamp = "codemodel" + strconv.Itoa(compiledSymbolVersion) + "|"
var cppSymbolStamp = "codemodel" + strconv.Itoa(cppSymbolVersion) + "|"
var kotlinSymbolStamp = "codemodel" + strconv.Itoa(kotlinSymbolVersion) + "|"
var luaSymbolStamp = "lua" + strconv.Itoa(luaSymbolVersion) + "|"
var scalaSymbolStamp = "scala" + strconv.Itoa(scalaSymbolVersion) + "|"
var rSymbolStamp = "r" + strconv.Itoa(rSymbolVersion) + "|"
var htmlSymbolStamp = "html" + strconv.Itoa(htmlSymbolVersion) + "|"
var powerShellSymbolStamp = "powershell" + strconv.Itoa(powerShellSymbolVersion) + "|"
var cssSymbolStamp = "css" + strconv.Itoa(cssSymbolVersion) + "|"

// Fast manifest versions and deep fingerprint prefixes describe the same
// projection. Bump only the language whose emitted facts changed.
func versionedSymbolProjection(lang string) (int, string) {
	switch lang {
	case codemodel.LangPython:
		return pythonRecoveryFastVersion, pythonRecoveryDeepProjectionStamp
	case codemodel.LangTypeScript, codemodel.LangTSX:
		return typeScriptSignatureFastVersion, typeScriptDeepProjectionStamp
	case codemodel.LangCPP:
		return cppSymbolVersion, cppSymbolStamp
	case codemodel.LangKotlin:
		return kotlinSymbolVersion, kotlinSymbolStamp
	case codemodel.LangLua:
		return luaSymbolVersion, luaSymbolStamp
	case codemodel.LangScala:
		return scalaSymbolVersion, scalaSymbolStamp
	case codemodel.LangR:
		return rSymbolVersion, rSymbolStamp
	case codemodel.LangCSS:
		return cssSymbolVersion, cssSymbolStamp
	case codemodel.LangPowerShell:
		return powerShellSymbolVersion, powerShellSymbolStamp
	case codemodel.LangHTML:
		return htmlSymbolVersion, htmlSymbolStamp
	case codemodel.LangNPMManifest:
		return 1, "npm_manifest1|"
	case codemodel.LangGraphQL:
		return 1, "graphql1|"
	case codemodel.LangOpenAPI:
		return 1, "openapi1|"
	}
	if codemodel.IsDeclarationOnlyLang(lang) {
		return compiledSymbolVersion, compiledSymbolStamp
	}
	return 0, ""
}

const deepSourceProjectionStamp = "snapshot1|"

// deepProjectionStamp also versions the source observation behind deep rows.
// Producer and fast-refresh retirement must interpret the same fingerprint.
func deepProjectionStamp(lang string) string {
	_, stamp := versionedSymbolProjection(lang)
	switch lang {
	case codemodel.LangGo, codemodel.LangRust, codemodel.LangPython,
		codemodel.LangJavaScript, codemodel.LangTypeScript, codemodel.LangTSX:
		// Older cache rows may pair the hash of one open with facts from
		// another, even when their stored digest matches the latest bytes.
		stamp += deepSourceProjectionStamp
	}
	return stamp
}

// compiledWorldLanguage is the fast and structure declaration projection.
func compiledWorldLanguage(path string) bool {
	return codemodel.IsDeclarationOnlyLang(codemodel.LanguageOf(path))
}

// fastDeclarationSource retains ordinary declaration scanning while gating the
// filename-specific declaration projections before their extra source read.
func fastDeclarationSource(path string, info fs.FileInfo) bool {
	if limit := codemodel.NamedDeclarationByteLimit(codemodel.LanguageOf(path)); limit > 0 {
		return info.Mode().IsRegular() && info.Size() <= limit && !tools.IsSecretPath(path)
	}
	return compiledWorldLanguage(path)
}

func compiledSymbolID(canonical string, element *codemodel.Element) string {
	return canonical + ":" + element.Key
}

func compiledFastFacts(canonical string, content []byte) []core.Fact {
	if codemodel.NamedDeclarationByteLimit(codemodel.LanguageOf(canonical)) > 0 && tools.IsSecretPath(canonical) {
		return nil
	}
	model, ok := codemodel.Parse(canonical, string(content))
	if !ok || model == nil {
		return nil
	}
	var facts []core.Fact
	for i := range model.Elements {
		e := &model.Elements[i]
		if !compiledDeclaration(e) {
			continue
		}
		visibility := core.MangleAtom("/unknown")
		if e.Exported {
			visibility = core.MangleAtom("/public")
		}
		facts = append(facts, core.Fact{
			Predicate: "symbol_graph",
			Args: []any{
				compiledSymbolID(canonical, e), core.MangleAtom("/" + string(e.Kind)),
				visibility, canonical, e.Signature,
			},
		})
	}
	return facts
}

func compiledDeepFacts(canonical string, content []byte) []core.Fact {
	if codemodel.NamedDeclarationByteLimit(codemodel.LanguageOf(canonical)) > 0 && tools.IsSecretPath(canonical) {
		return nil
	}
	model, ok := codemodel.Parse(canonical, string(content))
	if !ok || model == nil {
		return nil
	}
	var facts []core.Fact
	for i := range model.Elements {
		e := &model.Elements[i]
		if !compiledDeclaration(e) {
			continue
		}
		facts = append(facts, core.Fact{
			Predicate: "code_defines",
			Args: []any{
				canonical, compiledSymbolID(canonical, e), core.MangleAtom("/" + string(e.Kind)),
				int64(e.StartLine), int64(e.EndLine),
			},
		})
	}
	return facts
}

func compiledDeclaration(e *codemodel.Element) bool {
	return e.Kind != codemodel.KindHeader && e.Kind != codemodel.KindSyntaxError && e.Name != ""
}

func hashObservedBytes(content []byte) string {
	hash := sha256.Sum256(content)
	return hex.EncodeToString(hash[:])
}

// staleNonGoDepths retires deep evidence superseded by a fast scan. A
// non-Go fast refresh does not remap these files deeply. Go has a separate
// package-level dependency path through prepareSiblingCallRows.
func staleNonGoDepths(db *store.LocalStore, root string, changed, deleted []string, updates []store.FileUpdates) ([]string, []core.Fact, bool, map[string]string, error) {
	if db == nil || (len(changed) == 0 && len(deleted) == 0) {
		return nil, nil, false, nil, nil
	}
	candidates := make([]string, 0, len(changed)+len(deleted))
	for _, group := range [][]string{changed, deleted} {
		for _, path := range group {
			if codemodel.LanguageOf(path) != codemodel.LangGo && IsDeepMappablePath(path) {
				candidates = append(candidates, canonicalScanPath(root, path))
			}
		}
	}
	cached, err := db.LoadDeepWorldFilesForRetirement(candidates)
	if err != nil || len(cached) == 0 {
		return nil, nil, false, nil, err
	}
	hashes := make(map[string]string, len(updates))
	for _, update := range updates {
		hashes[update.Meta.Path] = update.Meta.Hash
	}
	var paths []string
	var facts []core.Fact
	corrupt := false
	var acknowledge map[string]string
	for _, canonical := range candidates {
		old, ok := cached[canonical]
		if !ok {
			continue
		}
		delete(cached, canonical) // Each owner is retired at most once.
		if old.Corrupt {
			corrupt = true
		} else {
			// The previous fast manifest is not evidence of what the deep
			// mapper saw. Only a matching, current deep fingerprint proves
			// these rows describe the observed bytes.
			lang := codemodel.LanguageOf(canonical)
			stamp, current := strings.CutPrefix(old.Fingerprint, deepProjectionStamp(lang))
			if current && (codemodel.NamedDeclarationByteLimit(lang) == 0 || !tools.IsSecretPath(canonical)) {
				if deep, ok := parseContentFingerprint(stamp); ok && deep.hash == hashes[canonical] {
					continue
				}
			}
		}
		if len(old.Facts) == 0 && len(old.Retractions) == 0 && !old.Corrupt && !old.JournalCorrupt {
			continue // Only the acknowledged generation marker remains.
		}
		paths = append(paths, canonical)
		corrupt = corrupt || old.JournalCorrupt
		if old.Generation != "" && (len(old.Retractions) != 0 || old.JournalCorrupt) {
			if acknowledge == nil {
				acknowledge = make(map[string]string)
			}
			acknowledge[canonical] = old.Generation
		}
		for _, rows := range [][]store.WorldFactInput{old.Facts, old.Retractions} {
			for _, input := range rows {
				facts = append(facts, core.Fact{Predicate: input.Predicate, Args: input.Args})
			}
		}
	}
	return paths, facts, corrupt, acknowledge, nil
}
