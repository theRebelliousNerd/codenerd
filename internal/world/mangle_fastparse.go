package world

import (
	"codenerd/internal/core"
	"codenerd/internal/world/codemodel"
	"fmt"
	"path/filepath"
	"strings"
)

// mangleFastSymbolVersion versions the Mangle symbol_graph projection
// independently of declaration-only languages and their deep cache.
const mangleFastSymbolVersion = 1

// scriptAliasFastVersion refreshes older scans that stored unknown topology
// for these paths even when the file was too large to extract symbols.
const scriptAliasFastVersion = 1

func (s *Scanner) fastSymbolProjectionVersion(path string, size int64) int {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".pyi", ".mjs", ".cjs", ".mts", ".cts":
		return scriptAliasFastVersion
	case ".tsx":
		// The previous projection parsed TSX as plain TypeScript.
		if s.config.MaxASTFileBytes <= 0 || size <= s.config.MaxASTFileBytes {
			return scriptAliasFastVersion
		}
	}
	if s.config.MaxASTFileBytes > 0 && size > s.config.MaxASTFileBytes {
		return 0
	}
	lang := codemodel.LanguageOf(path)
	if lang == codemodel.LangMangle {
		return mangleFastSymbolVersion
	}
	if codemodel.IsDeclarationOnlyLang(lang) {
		return compiledSymbolVersion
	}
	return 0
}

func extractMangleSymbolFacts(path string, content string) []core.Fact {
	statements := codemodel.SplitMangleStatements(content)
	seen := make(map[string]struct{}, len(statements))

	facts := make([]core.Fact, 0, len(statements))
	for _, st := range statements {
		head, _ := codemodel.MangleHead(st.Text)
		pred, arity := codemodel.ManglePredicate(head)
		if pred == "" {
			continue
		}
		sig := fmt.Sprintf("%s/%d", pred, arity)
		symbolID := "pred:" + sig
		if _, ok := seen[symbolID]; ok {
			continue
		}
		seen[symbolID] = struct{}{}
		facts = append(facts, core.Fact{
			Predicate: "symbol_graph",
			Args:      []any{symbolID, "/predicate", "/public", path, sig},
		})
	}
	return facts
}
