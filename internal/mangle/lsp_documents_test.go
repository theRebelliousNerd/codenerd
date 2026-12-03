package mangle

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestLSPFileURIUsesNativePathIdentity(t *testing.T) {
	const encoded = "/folder%20space/%23%25%E9%9B%AA.mg"
	if got := FileURI("/folder space/#%雪.mg"); got != "file://"+encoded {
		t.Fatalf("POSIX URI: %q", got)
	}
	for _, drive := range []string{`c:\folder space\#%雪.mg`, `C:/folder space/#%雪.mg`} {
		if got := FileURI(drive); got != "file:///C:"+encoded {
			t.Fatalf("drive URI for %q: %q", drive, got)
		}
	}
	want := "/C:/folder space/#%雪.mg"
	if runtime.GOOS == "windows" {
		want = `C:\folder space\#%雪.mg`
	}
	if got := uriToPath("file:///c%3A" + encoded); !strings.EqualFold(got, want) {
		t.Fatalf("native path: got %q want %q", got, want)
	}
	for _, malformed := range []string{"file:///broken%xx.mg", "file:///tmp/a.mg?b", "file:///tmp/a.mg#b", "untitled:test"} {
		if p := uriToPath(malformed); p != "" {
			t.Fatalf("invalid document URI %q became path %q", malformed, p)
		}
	}
}

func TestLSPWorkspaceURIAndEditorSync(t *testing.T) {
	t.Run("native root", func(t *testing.T) {
		root := t.TempDir()
		testLSPWorkspaceURIAndEditorSync(t, root, root)
	})
	t.Run("workspace root alias", func(t *testing.T) {
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(base, "indexed")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(base, "visible")
		if err := os.Symlink(root, alias); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("directory symlinks unavailable: %v", err)
			}
			t.Fatal(err)
		}
		testLSPWorkspaceURIAndEditorSync(t, alias, root)
	})
}

func testLSPWorkspaceURIAndEditorSync(t *testing.T, root, physicalRoot string) {
	t.Helper()
	filename := filepath.Join(root, "space # percent% 雪.mg")
	if err := os.WriteFile(filename, []byte("Decl disk_symbol(X).\ndisk_symbol(/a).\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewLSPServer(nil)
	if err := s.IndexWorkspace(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	uriPath := filepath.ToSlash(filename)
	if runtime.GOOS == "windows" {
		uriPath = "/" + uriPath
	}
	uri := (&url.URL{Scheme: "file", Path: uriPath}).String()
	alias := strings.Replace(uri, "file://", "file://localhost", 1)
	physical := FileURI(filepath.Join(physicalRoot, filepath.Base(filename)))
	lookup := func(id int, address string) LSPRequest {
		return LSPRequest{JSONRPC: "2.0", ID: id, Method: "textDocument/definition", Params: json.RawMessage(
			fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":1,"character":2}}`, address))}
	}
	change := func(version int, changes string) LSPRequest {
		return LSPRequest{JSONRPC: "2.0", Method: "textDocument/didChange", Params: json.RawMessage(
			fmt.Sprintf(`{"textDocument":{"uri":%q,"version":%d},"contentChanges":%s}`, physical, version, changes))}
	}
	open := LSPRequest{JSONRPC: "2.0", Method: "textDocument/didOpen", Params: json.RawMessage(
		fmt.Sprintf(`{"textDocument":{"uri":%q,"version":0,"text":"Decl open_symbol(X).\nopen_symbol(/a).\n"}}`, alias))}
	closeDoc := LSPRequest{JSONRPC: "2.0", Method: "textDocument/didClose", Params: json.RawMessage(
		fmt.Sprintf(`{"textDocument":{"uri":%q}}`, physical))}
	var input, output bytes.Buffer
	for _, req := range []LSPRequest{
		closeDoc,         // A stray editor close cannot remove workspace-indexed text.
		lookup(1, alias), // The alias must resolve the workspace-indexed text.
		change(8, `[{"text":"premature(/a)."}]`),
		open,
		{JSONRPC: "2.0", Method: "textDocument/didOpen", Params: json.RawMessage(
			fmt.Sprintf(`{"textDocument":{"uri":%q,"version":99,"text":"Decl duplicate(X)."}}`, physical))},
		change(5, `[{"text":"Decl discarded(X).\ndiscarded(/a)."},{"text":"Decl latest(X).\nlatest(/a)."}]`),
		change(4, `[{"text":"Decl stale(X).\nstale(/a)."}]`),
		change(5, `[{"text":"Decl equal(X).\nequal(/a)."}]`),
		change(6, `[{"range":{"start":{"line":0,"character":0},"end":{"line":0,"character":1}},"text":"unsupported(/a)."}]`),
		lookup(2, uri),
	} {
		if err := writeLSPFrame(&input, req); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.serveFrames(t.Context(), &input, &output); err != nil {
		t.Fatal(err)
	}
	assertLSPDefinitions(t, &output, uri, 2, 2)
	if len(s.GetDefinitions("latest")) == 0 {
		t.Fatal("the final full replacement was discarded")
	}
	for _, name := range []string{"disk_symbol", "open_symbol", "premature", "duplicate", "discarded", "stale", "equal", "unsupported"} {
		if len(s.GetDefinitions(name)) != 0 {
			t.Errorf("%s survived a newer accepted editor revision", name)
		}
	}
	for _, req := range []LSPRequest{closeDoc, change(9, `[{"text":"resurrected(/a)."}]`), lookup(3, alias)} {
		if err := writeLSPFrame(&input, req); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.serveFrames(t.Context(), &input, &output); err != nil {
		t.Fatal(err)
	}
	assertLSPDefinitions(t, &output, uri, 0, 1)
	if len(s.GetDefinitions("latest")) != 0 || len(s.GetDefinitions("resurrected")) != 0 {
		t.Fatal("close left stale symbols or allowed a late change")
	}
	if got, err := os.ReadFile(filename); err != nil || string(got) != "Decl disk_symbol(X).\ndisk_symbol(/a).\n" {
		t.Fatalf("editor synchronization modified disk: %q, %v", got, err)
	}
}

func assertLSPDefinitions(t *testing.T, output *bytes.Buffer, uri string, wantDefinitions, wantDiagnostics int) {
	t.Helper()
	reader := bufio.NewReader(output)
	var definitions, diagnostics int
	for {
		body, err := readLSPFrame(reader)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var message struct {
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *LSPError       `json:"error"`
		}
		if err := json.Unmarshal(body, &message); err != nil || message.Error != nil {
			t.Fatalf("bad server message %s: %v", body, err)
		}
		if message.Method == "textDocument/publishDiagnostics" {
			diagnostics++
		}
		if len(message.Result) != 0 && string(message.Result) != "null" {
			var location struct{ URI string }
			if err := json.Unmarshal(message.Result, &location); err != nil || location.URI != uri {
				t.Fatalf("definition %s did not use the canonical URI %q", body, uri)
			}
			definitions++
		}
	}
	if definitions != wantDefinitions || diagnostics != wantDiagnostics {
		t.Fatalf("got %d definition results and %d diagnostic notifications; want %d and %d", definitions, diagnostics, wantDefinitions, wantDiagnostics)
	}
}

func TestLSPProgrammaticDocumentOperationsPreserveExplicitReplacement(t *testing.T) {
	const uri = "file:///programmatic.mg"
	s := NewLSPServer(nil)
	s.indexWorkspaceDocument(uri, "Decl indexed(X).")
	if !s.CloseDocument(uri) || len(s.GetDefinitions("indexed")) != 0 {
		t.Fatal("a programmatic close did not remove the indexed document")
	}
	if !s.OpenDocument(uri, "Decl original(X).", 7) ||
		!s.OpenDocument(uri, "Decl replacement(X).", 2) ||
		len(s.GetDefinitions("original")) != 0 ||
		len(s.GetDefinitions("replacement")) == 0 {
		t.Fatal("a programmatic replacement was subjected to editor version ordering")
	}
}

func TestLSPConcurrentEditorChangesKeepHighestVersion(t *testing.T) {
	const uri = "file:///concurrent.mg"
	s := NewLSPServer(nil)
	if !s.OpenDocument(uri, "Decl initial(X).", 0, editorDidOpen) {
		t.Fatal("initial open refused")
	}
	const count = 16
	start := make(chan struct{})
	var senders sync.WaitGroup
	for version := 1; version <= count; version++ {
		senders.Go(func() {
			<-start
			s.handleDocumentNotification(LSPRequest{
				Method: "textDocument/didChange", Params: json.RawMessage(fmt.Sprintf(
					`{"textDocument":{"uri":%q,"version":%d},"contentChanges":[{"text":"Decl revision_%d(X)."}]}`,
					uri, version, version)),
			})
		})
	}
	close(start)
	senders.Wait()
	if result := s.documents[uri]; result.Version != count ||
		len(s.GetDefinitions(fmt.Sprintf("revision_%d", count))) == 0 {
		t.Fatalf("concurrent editor updates ended at version %d, want %d", result.Version, count)
	}
}
