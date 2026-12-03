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
	if lang == codemodel.LangPython {
		return pythonRecoveryFastVersion, pythonRecoveryDeepProjectionStamp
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

// staleVersionedDepths retires prior deep ranges on declaration projection
// changes, byte changes, or removal. Fast refresh measures the fast projection.
func staleVersionedDepths(db *store.LocalStore, root string, prior map[string]CacheEntry, changed, deleted []string, updates []store.FileUpdates) ([]string, []core.Fact, bool, error) {
	if db == nil || (len(changed) == 0 && len(deleted) == 0) {
		return nil, nil, false, nil
	}
	hashes := make(map[string]string)
	for _, update := range updates {
		if version, _ := versionedSymbolProjection(codemodel.LanguageOf(update.Meta.Path)); version != 0 {
			hashes[update.Meta.Path] = update.Meta.Hash
		}
	}
	var paths []string
	var facts []core.Fact
	corrupt := false
	for _, path := range append(append([]string(nil), changed...), deleted...) {
		version, stamp := versionedSymbolProjection(codemodel.LanguageOf(path))
		if version == 0 {
			continue
		}
		canonical := canonicalScanPath(root, path)
		previous := prior[path]
		fresh := hashes[canonical]
		sameContent := fresh != "" && previous.Hash == fresh
		if sameContent && previous.CompiledSymbolVersion == version {
			continue
		}
		old, fingerprint, err := db.LoadWorldFactsForFile(canonical, "deep")
		if errors.Is(err, store.ErrCorruptWorldCache) {
			corrupt = true
		} else if err != nil {
			return nil, nil, false, err
		} else if len(old) == 0 || (sameContent && strings.HasPrefix(fingerprint, stamp)) {
			continue
		}
		paths = append(paths, canonical)
		for _, input := range old {
			facts = append(facts, core.Fact{Predicate: input.Predicate, Args: input.Args})
		}
	}
	return paths, facts, corrupt, nil
}
