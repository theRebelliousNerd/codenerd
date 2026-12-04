package world

import (
	"codenerd/internal/core"
	"codenerd/internal/tools"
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

// Version 3 distinguishes require from ESM in the cached raw import tokens.
const scriptImportFastVersion = 3
const scriptImportAliasFastVersion = 2
const typeScriptSignatureFastVersion = scriptImportFastVersion
const typeScriptDeepProjectionStamp = "ts-signatures1|"

// Python's second stamp retires symbols inferred from recovered headers.
const pythonRecoveryFastVersion = 2
const pythonRecoveryDeepProjectionStamp = "python-recovery1|"

func (s *Scanner) fastSymbolProjectionVersion(path string, size int64) int {
	lang := codemodel.LanguageOf(path)
	if limit := codemodel.NamedDeclarationByteLimit(lang); limit > 0 && (tools.IsSecretPath(path) || size > limit) {
		return 0
	}
	tooLarge := s.config.MaxASTFileBytes > 0 && size > s.config.MaxASTFileBytes
	switch strings.ToLower(filepath.Ext(path)) {
	case ".pyi":
		if tooLarge {
			return scriptAliasFastVersion
		}
		return pythonRecoveryFastVersion
	case ".mjs", ".cjs", ".mts", ".cts":
		if tooLarge {
			return scriptImportAliasFastVersion
		}
		return scriptImportFastVersion
	case ".js", ".jsx", ".ts", ".tsx":
		if tooLarge {
			return 0
		}
		return scriptImportFastVersion
	}
	if tooLarge {
		return 0
	}
	if lang == codemodel.LangMangle {
		return mangleFastSymbolVersion
	}
	version, _ := versionedSymbolProjection(lang)
	return version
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
