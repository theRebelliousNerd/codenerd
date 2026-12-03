package mangle

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const validDiagnosticFixture = `Decl source(Value)
  bound [/string].
source("quoted ( and :-"). # trailing comment with )
result(Value) :- # The body continues after the comment.
  source(
    Value
  ).
`

func TestLSPDiagnosticsFollowMangleUnit(t *testing.T) {
	const uri = "file:///policy.mg"
	server := NewLSPServer(nil)
	_, err := ParseUnit(strings.NewReader(validDiagnosticFixture))
	require.NoError(t, err)
	server.OpenDocument(uri, validDiagnosticFixture, 1)
	require.Empty(t, server.GetDiagnostics(uri))
	for _, input := range []string{
		"broken(/value.",
		"unfinished(X) :-\n",
		"missing(/value)",
		"Decl malformed(X) bound [/string.\n",
		"source(\"\\q\").\n",
	} {
		_, err := ParseUnit(strings.NewReader(input))
		require.Error(t, err, input)
		server.OpenDocument(uri, input, 2)
		diagnostics := server.GetDiagnostics(uri)
		require.NotEmpty(t, diagnostics, input)
		require.Equal(t, DiagError, diagnostics[0].Severity, input)
	}
}

func TestLSPDiagnosticsFramesClearWithFixedDocument(t *testing.T) {
	const uri = "file:///policy.mg"
	var input, output bytes.Buffer
	send := func(method, text string, version int) {
		t.Helper()
		params := map[string]any{
			"textDocument": map[string]any{"uri": uri, "version": version},
		}
		if method == "textDocument/didOpen" {
			params["textDocument"] = map[string]any{"uri": uri, "text": text, "version": version}
		} else {
			params["contentChanges"] = []map[string]any{{"text": text}}
		}
		payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
		require.NoError(t, err)
		fmt.Fprintf(&input, "Content-Length: %d\r\n\r\n%s", len(payload), payload)
	}
	send("textDocument/didOpen", validDiagnosticFixture, 1)
	// The supplementary Unicode rune adds one extra UTF-16 unit before
	// the unexpected period. The source position sent to the editor is 13.
	send("textDocument/didChange", "broken(\"😀x\" .", 2)
	send("textDocument/didChange", validDiagnosticFixture, 3)
	require.NoError(t, NewLSPServer(nil).serveFrames(context.Background(), &input, &output))

	frames := bufio.NewReader(&output)
	for _, want := range []int{0, 1, 0} {
		data, err := readLSPFrame(frames)
		require.NoError(t, err)
		var message struct {
			Method string
			Params struct {
				URI         string
				Diagnostics []struct {
					Range struct {
						Start struct {
							Line, Character int
						}
					}
				}
			}
		}
		require.NoError(t, json.Unmarshal(data, &message))
		require.Equal(t, "textDocument/publishDiagnostics", message.Method)
		require.Equal(t, uri, message.Params.URI)
		require.Len(t, message.Params.Diagnostics, want)
		if want > 0 {
			start := message.Params.Diagnostics[0].Range.Start
			require.Equal(t, 0, start.Line)
			require.Equal(t, 13, start.Character)
		}
	}
	_, err := readLSPFrame(frames)
	require.ErrorIs(t, err, io.EOF)
}

func TestLSPIdenticalEditorOpenKeepsRecoveredSymbolsAndDiagnostics(t *testing.T) {
	const uri = "file:///policy.mg"
	const alias = "file://localhost/policy.mg"
	const text = "Decl live(X).\nlive(/item).\nunfinished(X) :-"
	s := NewLSPServer(nil)
	s.indexWorkspaceDocument(uri, text)
	workspaceEntry := s.documents[uri]
	require.NotEmpty(t, s.GetDefinitions("live"))
	require.NotEmpty(t, s.GetDiagnostics(uri), "successful prefix recovery must not clear the full-document error")

	open := lspRequest("textDocument/didOpen", fmt.Sprintf(
		`{"textDocument":{"uri":%q,"version":0,"text":%q}}`, alias, text))
	require.True(t, s.handleDocumentNotification(open))
	require.Same(t, workspaceEntry, s.documents[uri])
	require.True(t, workspaceEntry.editorOpen)
	require.Equal(t, 0, workspaceEntry.Version)
	s.indexWorkspaceDocument(uri, "Decl obsolete().")
	require.Same(t, workspaceEntry, s.documents[uri], "index refresh must not overwrite an editor-owned document")
	require.Empty(t, s.GetDefinitions("obsolete"))

	change := lspRequest("textDocument/didChange", fmt.Sprintf(
		`{"textDocument":{"uri":%q,"version":1},"contentChanges":[{"text":%q}]}`, uri, "Decl fixed(X).\nfixed(/item)."))
	require.True(t, s.handleDocumentNotification(change))
	require.Empty(t, s.GetDiagnostics(alias))
	require.Empty(t, s.GetDefinitions("live"))
	require.NotEmpty(t, s.GetDefinitions("fixed"))
	closeDoc := lspRequest("textDocument/didClose", fmt.Sprintf(`{"textDocument":{"uri":%q}}`, alias))
	require.True(t, s.handleDocumentNotification(closeDoc))
	require.Empty(t, s.GetDefinitions("fixed"))
	require.False(t, s.handleDocumentNotification(change))
}
