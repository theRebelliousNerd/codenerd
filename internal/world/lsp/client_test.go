package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeServer speaks just enough LSP to exercise the client end to end: framing,
// request/response correlation, and unsolicited notifications. It exists so the
// client is verifiable with no language server installed — the environment this
// runs in has no gopls, and a client that is only "tested" by being pointed at a
// binary that may not exist is not tested at all.
type fakeServer struct {
	conn       net.Conn
	t          *testing.T
	diagURI    string
	gotInit    chan string
	gotDidOpen chan string
}

func startFakeServer(t *testing.T, diagURI string) (*Client, *fakeServer) {
	t.Helper()
	clientSide, serverSide := net.Pipe()
	fs := &fakeServer{
		conn:       serverSide,
		t:          t,
		diagURI:    diagURI,
		gotInit:    make(chan string, 1),
		gotDidOpen: make(chan string, 1),
	}
	go fs.serve()
	c := NewClient("/go", clientSide)
	t.Cleanup(func() { _ = c.Close() })
	return c, fs
}

func (f *fakeServer) serve() {
	r := bufio.NewReader(f.conn)
	w := bufio.NewWriter(f.conn)
	send := func(v any) {
		body, _ := json.Marshal(v)
		fmt.Fprintf(w, "Content-Length: %d\r\n\r\n", len(body))
		w.Write(body)
		w.Flush()
	}
	for {
		body, err := readFrame(r)
		if err != nil {
			return
		}
		var msg struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			return
		}
		switch msg.Method {
		case "initialize":
			var p struct{ RootURI string }
			_ = json.Unmarshal(msg.Params, &p)
			select {
			case f.gotInit <- p.RootURI:
			default:
			}
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"capabilities": map[string]any{}}})
		case "textDocument/didOpen":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			select {
			case f.gotDidOpen <- p.TextDocument.URI:
			default:
			}
			// Diagnostics arrive unsolicited, after the fact, exactly as a real
			// server publishes them.
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "textDocument/publishDiagnostics",
				"params": map[string]any{
					"uri": f.diagURI,
					"diagnostics": []any{
						map[string]any{
							"range":    map[string]any{"start": map[string]any{"line": 4, "character": 2}},
							"severity": 1,
							"message":  "undefined: Foo",
						},
					},
				},
			})
		case "textDocument/definition":
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": []any{
				map[string]any{
					"uri":   f.diagURI,
					"range": map[string]any{"start": map[string]any{"line": 9, "character": 5}},
				},
			}})
		case "textDocument/references":
			// LocationLink shape, which servers are free to use instead of
			// Location; the client must accept both.
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": []any{
				map[string]any{
					"targetUri":            f.diagURI,
					"targetSelectionRange": map[string]any{"start": map[string]any{"line": 19, "character": 0}},
				},
			}})
		case "shutdown":
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": nil})
		case "exit":
			return
		}
	}
}

// TestStartServer_WhenBinaryMissing_ShouldReportItPlainly — the offline/no-tool
// path must be a legible error, not a panic or a silent nil client, because
// most environments have no language server installed.
func TestStartServer_WhenBinaryMissing_ShouldReportItPlainly(t *testing.T) {
	_, err := StartServer(t.Context(), "/go", "definitely-not-a-real-language-server-binary")
	if err == nil {
		t.Fatal("expected an error for a missing binary")
	}
	if !strings.Contains(err.Error(), "not found on PATH") {
		t.Errorf("error %q does not explain that the binary is missing", err)
	}
}

// TestLSPClient_WhenClosedWithRequestInFlight_ShouldNotBlockForever — a server
// that dies mid-request must fail its callers, not park them on a channel
// nothing will ever write to.
func TestLSPClient_WhenClosedWithRequestInFlight_ShouldNotBlockForever(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	c := NewClient("/go", clientSide)
	go func() {
		r := bufio.NewReader(serverSide)
		_, _ = readFrame(r) // swallow the request, then hang up
		serverSide.Close()
	}()

	done := make(chan error, 1)
	go func() {
		err := c.Initialize(t.Context(), "/ws")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("expected an error when the server hung up")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Initialize never returned after the server disconnected")
	}
	_ = c.Close()
}

func TestLSPClientMatchesReservedFilenameDiagnostics(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace # %20 雪")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(root, "file # %20 雪.go")
	if err := os.WriteFile(filename, []byte("package sample\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	expectedURI := func(name string) string {
		p := filepath.ToSlash(name)
		if runtime.GOOS == "windows" {
			p = "/" + strings.ToUpper(p[:1]) + p[1:]
		}
		return (&url.URL{Scheme: "file", Path: p}).String()
	}
	openURI := expectedURI(filename)
	// The server can vary the URI authority spelling and percent-hex case.
	diagURI := strings.Replace(openURI, "file://", "file://localhost", 1)
	diagURI = strings.NewReplacer("%E9", "%e9", "%9B", "%9b", "%AA", "%aa").Replace(diagURI)
	client, server := startFakeServer(t, diagURI)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := client.Initialize(ctx, root); err != nil {
		t.Fatal(err)
	}
	if got := <-server.gotInit; got != expectedURI(root) {
		t.Fatalf("initialize rootUri = %q, want %q", got, expectedURI(root))
	}
	if err := client.DidOpen(filename, "go", "package sample\n"); err != nil {
		t.Fatal(err)
	}
	if got := <-server.gotDidOpen; got != openURI {
		t.Fatalf("didOpen URI = %q, want %q", got, openURI)
	}
	diagnostics, err := client.WaitForDiagnostics(ctx, filename)
	if err != nil || len(diagnostics) != 1 || diagnostics[0].URI != diagURI || diagnostics[0].Line != 5 {
		t.Fatalf("diagnostics = %+v, %v", diagnostics, err)
	}
}
