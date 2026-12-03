package mangle

import (
	"strconv"
	"strings"
)

// runDiagnosticsLocked publishes syntax findings from the pinned parser's
// complete document parse. Indexing can pass its own parse outcome so an edit
// needs only one authoritative parse.
func (s *LSPServer) runDiagnosticsLocked(uri, content string, parseErr error) {
	s.diagnostics[uri] = syntaxDiagnostics(uriToPath(uri), content, parseErr)
}

func syntaxDiagnostics(path, content string, parseErr error) []Diagnostic {
	if parseErr == nil {
		return nil
	}
	// mangle-go v0.7.0 emits one "line:column message" record per
	// lexer/parser/visitor error. It does not expose its internal error list.
	sourceLines := strings.Split(content, "\n")
	var diagnostics []Diagnostic
	for _, row := range strings.Split(strings.TrimSpace(parseErr.Error()), "\n") {
		lineText, rest, withLine := strings.Cut(row, ":")
		columnText, message, withColumn := strings.Cut(rest, " ")
		line, lineErr := strconv.Atoi(lineText)
		column, columnErr := strconv.Atoi(columnText)
		if !withLine || !withColumn || lineErr != nil || columnErr != nil || line < 1 || column < 0 {
			if len(diagnostics) > 0 {
				diagnostics[len(diagnostics)-1].Message += "\n" + row
			} else {
				diagnostics = append(diagnostics, newSyntaxDiagnostic(path, 1, 0, row))
			}
			continue
		}
		line = min(line, len(sourceLines))
		column = lspDiagnosticColumn(sourceLines[line-1], column)
		diagnostics = append(diagnostics, newSyntaxDiagnostic(path, line, column, message))
	}
	return diagnostics
}

func newSyntaxDiagnostic(path string, line, column int, message string) Diagnostic {
	return Diagnostic{
		FilePath: path, Line: line, Column: column, EndCol: column,
		Severity: DiagError, Message: message, Code: "syntax", Source: "mangle-lsp",
	}
}

// ANTLR's column counts Unicode code points. LSP defaults to UTF-16 units.
func lspDiagnosticColumn(line string, runeColumn int) int {
	units := 0
	for _, r := range strings.TrimSuffix(line, "\r") {
		if runeColumn == 0 {
			break
		}
		runeColumn--
		units++
		if r > 0xffff {
			units++
		}
	}
	return units
}
