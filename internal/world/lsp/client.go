package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"codenerd/internal/logging"
	"codenerd/internal/mangle"
)

// Generic LSP client.
//
// lsp/README.md sketched "Phase 3: gopls integration" as a GoplsClient type.
// This is that, generalized: the protocol work (framing, request correlation,
// notification fan-in) is language-agnostic, so a single Client drives gopls,
// rust-analyzer, pyright or anything else that speaks LSP over stdio. The
// session's critic grounding starts one per language a turn wrote
// (internal/session/lsp_diagnostics.go).
//
// The transport is an io.ReadWriteCloser rather than an *exec.Cmd so the client
// is testable without any language server installed: a test drives it over an
// in-memory pipe. StartServer is the thin subprocess wrapper on top.

// Transport is a bidirectional LSP byte stream (a subprocess's stdio, a socket,
// or an in-memory pipe in tests).
type Transport interface {
	io.ReadWriteCloser
}

// Client speaks LSP to one language server.
type Client struct {
	lang      string // Mangle atom form, e.g. "/go"
	transport Transport
	enc       *bufio.Writer
	dec       *bufio.Reader

	mu       sync.Mutex
	nextID   int64
	pending  map[int64]chan json.RawMessage
	errs     map[int64]error
	closed   bool
	writeMu  sync.Mutex
	diagsMu  sync.Mutex
	diags    map[string][]Diagnostic
	diagWait map[string]*diagnosticWait
	doneCh   chan struct{}
	doneOnce sync.Once
	readOnce sync.Once
}

// diagnosticWait is shared by waiters for one unpublished URI.
type diagnosticWait struct {
	published chan struct{}
	waiters   int
}

// Diagnostic is a language-agnostic diagnostic from a server.
type Diagnostic struct {
	URI      string
	Line     int
	Severity int
	Message  string
}

// Location is a resolved position in a file.
type Location struct {
	URI  string
	Line int
	Col  int
}

// NewClient wraps a transport. lang is the Mangle atom the projected facts are
// tagged with ("/go", "/rust", ...).
func NewClient(lang string, transport Transport) *Client {
	if !strings.HasPrefix(lang, "/") {
		lang = "/" + lang
	}
	c := &Client{
		lang:      lang,
		transport: transport,
		enc:       bufio.NewWriter(transport),
		dec:       bufio.NewReader(transport),
		pending:   make(map[int64]chan json.RawMessage),
		errs:      make(map[int64]error),
		diags:     make(map[string][]Diagnostic),
		doneCh:    make(chan struct{}),
	}
	c.readOnce.Do(func() { go c.readLoop() })
	return c
}

// StartServer launches a language server binary and returns a Client bound to
// its stdio. A missing binary is reported as a plain error so callers can
// degrade to AST-only intelligence instead of failing the session — no
// environment is required to have gopls installed.
func StartServer(ctx context.Context, lang, binary string, args ...string) (*Client, error) {
	path, err := exec.LookPath(binary)
	if err != nil {
		return nil, fmt.Errorf("language server %q not found on PATH: %w", binary, err)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// A server's stderr is its own chatter, not diagnostics, and a TUI owns
	// the terminal it would otherwise write over.
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", binary, err)
	}
	logging.World("LSP: started %s for %s (pid %d)", binary, lang, cmd.Process.Pid)
	return NewClient(lang, &processTransport{in: stdin, out: stdout, cmd: cmd}), nil
}

type processTransport struct {
	in  io.WriteCloser
	out io.ReadCloser
	cmd *exec.Cmd
}

func (p *processTransport) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *processTransport) Write(b []byte) (int, error) { return p.in.Write(b) }
func (p *processTransport) Close() error {
	_ = p.in.Close()
	_ = p.out.Close()
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	return p.cmd.Wait()
}

// Close shuts the transport down. In-flight callers are released with an error
// rather than left blocked forever on a channel nobody will write to.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	for id, ch := range c.pending {
		c.errs[id] = fmt.Errorf("lsp client closed")
		close(ch)
	}
	c.pending = make(map[int64]chan json.RawMessage)
	c.mu.Unlock()
	c.signalDone()
	return c.transport.Close()
}

func (c *Client) signalDone() {
	c.doneOnce.Do(func() { close(c.doneCh) })
}

// ---------------------------------------------------------------------------
// Wire protocol
// ---------------------------------------------------------------------------

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (c *Client) writeMessage(v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := fmt.Fprintf(c.enc, "Content-Length: %d\r\n\r\n", len(body)); err != nil {
		return err
	}
	if _, err := c.enc.Write(body); err != nil {
		return err
	}
	return c.enc.Flush()
}

// readLoop demultiplexes responses to their waiting caller and accumulates
// server-pushed diagnostics.
func (c *Client) readLoop() {
	defer c.signalDone()
	for {
		body, err := readFrame(c.dec)
		if err != nil {
			c.mu.Lock()
			for id, ch := range c.pending {
				c.errs[id] = err
				close(ch)
			}
			c.pending = make(map[int64]chan json.RawMessage)
			c.mu.Unlock()
			return
		}
		var msg rpcMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			logging.WorldWarn("LSP: undecodable message: %v", err)
			continue
		}
		switch {
		case msg.ID != nil && msg.Method == "":
			c.mu.Lock()
			ch, ok := c.pending[*msg.ID]
			if ok {
				delete(c.pending, *msg.ID)
				if msg.Error != nil {
					c.errs[*msg.ID] = fmt.Errorf("lsp error %d: %s", msg.Error.Code, msg.Error.Message)
				}
			}
			c.mu.Unlock()
			if ok {
				ch <- msg.Result
				close(ch)
			}
		case msg.Method == "textDocument/publishDiagnostics":
			c.handleDiagnostics(msg.Params)
		case msg.ID != nil:
			// Server->client request. Answering null keeps servers that ask for
			// configuration or registration from blocking their own startup.
			_ = c.writeMessage(map[string]any{"jsonrpc": "2.0", "id": *msg.ID, "result": nil})
		}
	}
}

// readFrame reads one Content-Length framed LSP message.
func readFrame(r *bufio.Reader) ([]byte, error) {
	length := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return nil, fmt.Errorf("bad Content-Length %q: %w", value, err)
			}
			length = n
		}
	}
	if length < 0 {
		return nil, fmt.Errorf("message without Content-Length header")
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// call issues a request and waits for its response.
func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("lsp client closed")
	}
	c.nextID++
	id := c.nextID
	ch := make(chan json.RawMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	if err := c.writeMessage(req); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}

	select {
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	case res, ok := <-ch:
		c.mu.Lock()
		err := c.errs[id]
		delete(c.errs, id)
		c.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("lsp request %s cancelled", method)
		}
		return res, nil
	}
}

func (c *Client) notify(method string, params any) error {
	return c.writeMessage(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// ---------------------------------------------------------------------------
// LSP methods
// ---------------------------------------------------------------------------

// Initialize performs the LSP handshake for a workspace root.
func (c *Client) Initialize(ctx context.Context, root string) error {
	if root == "" {
		root = "."
	}
	uri := pathToURI(root)
	if uri == "" {
		return fmt.Errorf("invalid LSP workspace path %q", root)
	}
	_, err := c.call(ctx, "initialize", map[string]any{
		"processId": os.Getpid(),
		"rootUri":   uri,
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"publishDiagnostics": map[string]any{"relatedInformation": false},
				"definition":         map[string]any{"linkSupport": false},
				"references":         map[string]any{},
			},
		},
	})
	if err != nil {
		return err
	}
	return c.notify("initialized", map[string]any{})
}

// DidOpen tells the server about a file's contents. Servers only publish
// diagnostics for documents they have been told about.
func (c *Client) DidOpen(path, languageID, text string) error {
	uri := pathToURI(path)
	if uri == "" {
		return fmt.Errorf("invalid LSP document path %q", path)
	}
	return c.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{
			"uri":        uri,
			"languageId": languageID,
			"version":    1,
			"text":       text,
		},
	})
}

// Shutdown performs the polite LSP shutdown/exit sequence, then closes.
func (c *Client) Shutdown(ctx context.Context) error {
	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _ = c.call(shutdownCtx, "shutdown", nil)
	_ = c.notify("exit", nil)
	return c.Close()
}

// WaitForDiagnostics returns an available publication for path, including an
// empty publication. The server can publish more diagnostics after this
// observation. A wait without a publication ends on cancellation or closure.
func (c *Client) WaitForDiagnostics(ctx context.Context, path string) ([]Diagnostic, error) {
	uri := pathToURI(path)
	if uri == "" {
		return nil, fmt.Errorf("invalid LSP document path %q", path)
	}
	c.diagsMu.Lock()
	if diagnostics, ok := c.diags[uri]; ok {
		c.diagsMu.Unlock()
		return diagnostics, nil
	}
	// Check the cache and register interest under the same lock. A
	// publication can then either be found above or wake this wait.
	wait := c.diagWait[uri]
	if wait == nil {
		if c.diagWait == nil {
			c.diagWait = make(map[string]*diagnosticWait)
		}
		wait = &diagnosticWait{published: make(chan struct{})}
		c.diagWait[uri] = wait
	}
	wait.waiters++
	c.diagsMu.Unlock()

	var err error
	select {
	case <-wait.published:
		c.diagsMu.Lock()
		diagnostics := c.diags[uri]
		c.diagsMu.Unlock()
		return diagnostics, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-c.doneCh:
		err = fmt.Errorf("lsp client closed")
	}

	c.diagsMu.Lock()
	if c.diagWait[uri] == wait {
		wait.waiters--
		if wait.waiters == 0 {
			delete(c.diagWait, uri)
		}
	}
	c.diagsMu.Unlock()
	return nil, err
}

// DiagnosticSnapshots returns the latest received publication for each path
// at one cache observation. It never waits for a server update. Callers must
// treat the returned diagnostic slices as read-only.
func (c *Client) DiagnosticSnapshots(paths []string) [][]Diagnostic {
	uris := make([]string, len(paths))
	for i, path := range paths {
		uris[i] = pathToURI(path)
	}
	snapshots := make([][]Diagnostic, len(uris))
	c.diagsMu.Lock()
	for i, uri := range uris {
		snapshots[i] = c.diags[uri]
	}
	c.diagsMu.Unlock()
	return snapshots
}

func (c *Client) handleDiagnostics(params json.RawMessage) {
	var payload struct {
		URI         string `json:"uri"`
		Diagnostics []struct {
			Range struct {
				Start struct {
					Line int `json:"line"`
				} `json:"start"`
			} `json:"range"`
			Severity int    `json:"severity"`
			Message  string `json:"message"`
		} `json:"diagnostics"`
	}
	if err := json.Unmarshal(params, &payload); err != nil {
		logging.WorldWarn("LSP: bad publishDiagnostics payload: %v", err)
		return
	}
	key := mangle.CanonicalFileURI(payload.URI)
	if key == "" {
		return
	}
	out := make([]Diagnostic, 0, len(payload.Diagnostics))
	for _, d := range payload.Diagnostics {
		out = append(out, Diagnostic{
			URI: payload.URI,
			// LSP lines are 0-based; every world fact is 1-based, and mixing the
			// two silently points reviewers at the wrong line.
			Line:     d.Range.Start.Line + 1,
			Severity: d.Severity,
			Message:  d.Message,
		})
	}
	c.diagsMu.Lock()
	c.diags[key] = out
	if wait := c.diagWait[key]; wait != nil {
		delete(c.diagWait, key)
		close(wait.published)
	}
	c.diagsMu.Unlock()
}

// ---------------------------------------------------------------------------
// Fact projection
// ---------------------------------------------------------------------------

// SeverityWord names an LSP diagnostic severity worth reporting: an error or
// a warning. Information and hints report false. An omitted severity (0) is
// read as an error, which is how the protocol leaves it to the client.
func SeverityWord(sev int) (string, bool) {
	switch sev {
	case 0, 1:
		return "error", true
	case 2:
		return "warning", true
	default:
		return "", false
	}
}
