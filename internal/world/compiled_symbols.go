package world

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/world/codemodel"
)

const compiledSymbolVersion = 8
const cppSymbolVersion = 9

var compiledSymbolStamp = "codemodel" + strconv.Itoa(compiledSymbolVersion) + "|"
var cppSymbolStamp = "codemodel" + strconv.Itoa(cppSymbolVersion) + "|"

// Fast manifest versions and deep fingerprint prefixes describe the same
// projection. Bump only the language whose emitted facts changed.
func versionedSymbolProjection(lang string) (int, string) {
	switch lang {
	case codemodel.LangPython:
		return pythonRecoveryFastVersion, pythonRecoveryDeepProjectionStamp
	case codemodel.LangTypeScript, codemodel.LangTSX:
		return typeScriptSignatureFastVersion, typeScriptDeepProjectionStamp
	}
	if lang == codemodel.LangCPP {
		return cppSymbolVersion, cppSymbolStamp
	}
	if codemodel.IsDeclarationOnlyLang(lang) {
		return compiledSymbolVersion, compiledSymbolStamp
	}
	return 0, ""
}

// compiledWorldLanguage is the fast and structure declaration projection.
func compiledWorldLanguage(path string) bool {
	return codemodel.IsDeclarationOnlyLang(codemodel.LanguageOf(path))
}

func compiledSymbolID(canonical string, element *codemodel.Element) string {
	return canonical + ":" + element.Key
}

func compiledFastFacts(canonical string, content []byte) []core.Fact {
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
func staleNonGoDepths(db *store.LocalStore, root string, changed, deleted []string, updates []store.FileUpdates) ([]string, []core.Fact, bool, error) {
	if db == nil || (len(changed) == 0 && len(deleted) == 0) {
		return nil, nil, false, nil
	}
	hashes := make(map[string]string, len(updates))
	for _, update := range updates {
		hashes[update.Meta.Path] = update.Meta.Hash
	}
	var paths []string
	var facts []core.Fact
	corrupt := false
	for _, path := range append(append([]string(nil), changed...), deleted...) {
		lang := codemodel.LanguageOf(path)
		if lang == codemodel.LangGo || !IsDeepMappablePath(path) {
			continue
		}
		canonical := canonicalScanPath(root, path)
		old, fingerprint, err := db.LoadWorldFactsForFile(canonical, "deep")
		if errors.Is(err, store.ErrCorruptWorldCache) {
			corrupt = true
		} else if err != nil {
			return nil, nil, false, err
		} else {
			if len(old) == 0 {
				continue
			}
			// The previous fast manifest is not evidence of what the deep
			// mapper saw. Only a matching, current deep fingerprint proves
			// these rows describe the observed bytes.
			_, projection := versionedSymbolProjection(lang)
			stamp, current := strings.CutPrefix(fingerprint, projection)
			if current {
				if deep, ok := parseContentFingerprint(stamp); ok && deep.hash == hashes[canonical] {
					continue
				}
			}
		}
		paths = append(paths, canonical)
		for _, input := range old {
			facts = append(facts, core.Fact{Predicate: input.Predicate, Args: input.Args})
		}
	}
	return paths, facts, corrupt, nil
}
