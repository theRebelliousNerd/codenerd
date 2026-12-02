package sessionlog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type captureKey struct{}

// Capture collects the wire traffic of one in-flight model call. The broker
// installs one per call when exchange logging is active; the transport and the
// exec recorders write to it.
type Capture struct {
	mu   sync.Mutex
	wire []Wire
}

// WithCapture returns a context whose transports record into c.
func WithCapture(ctx context.Context, c *Capture) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, captureKey{}, c)
}

// CaptureFrom returns the capture on ctx, or nil.
func CaptureFrom(ctx context.Context) *Capture {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(captureKey{}).(*Capture)
	return c
}

func (c *Capture) add(w Wire) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Attempt = len(c.wire) + 1
	c.wire = append(c.wire, w)
}

// Wires returns the recorded round trips in order.
func (c *Capture) Wires() []Wire {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Wire(nil), c.wire...)
}

// WireTransport wraps base so that a request made under a context carrying a
// Capture is recorded: request and response exactly as they crossed the
// transport, credentials stripped. A request with no capture on its context
// passes straight through, so installing it everywhere costs one context
// lookup per request.
func WireTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &wireTransport{base: base}
}

// WrapClient returns a copy of hc whose transport is WireTransport over hc's
// own (http.DefaultTransport when it has none). hc is not modified.
func WrapClient(hc *http.Client) *http.Client {
	if hc == nil {
		return &http.Client{Transport: WireTransport(nil)}
	}
	if _, already := hc.Transport.(*wireTransport); already {
		return hc
	}
	out := *hc
	out.Transport = WireTransport(hc.Transport)
	return &out
}

type wireTransport struct{ base http.RoundTripper }

// UnderlyingTransport returns the transport beneath a WireTransport wrapper,
// or rt itself when it is not wrapped.
func UnderlyingTransport(rt http.RoundTripper) http.RoundTripper {
	if w, ok := rt.(*wireTransport); ok {
		return w.base
	}
	return rt
}

func (t *wireTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	capture := CaptureFrom(req.Context())
	if capture == nil {
		return t.base.RoundTrip(req)
	}
	started := time.Now()
	wire := Wire{Transport: "http", Started: started}
	wire.Request = describeRequest(req)
	var requestBody *teeBody
	var requestMu sync.Mutex
	requestType := req.Header.Get("Content-Type")
	requestSize := req.ContentLength
	if req.Body != nil && req.Body != http.NoBody {
		requestBody = &teeBody{src: req.Body, size: requestSize}
		transportReq := new(http.Request)
		*transportReq = *req
		transportReq.Body = requestBody
		if getBody := req.GetBody; getBody != nil {
			transportReq.GetBody = func() (io.ReadCloser, error) {
				body, err := getBody()
				if err != nil {
					return body, err
				}
				requestMu.Lock()
				defer requestMu.Unlock()
				if body == nil || body == http.NoBody {
					requestBody = nil
					return body, nil
				}
				requestBody = &teeBody{src: body, size: requestSize}
				return requestBody, nil
			}
		}
		req = transportReq
	}
	record := func() {
		requestMu.Lock()
		body := requestBody
		requestMu.Unlock()
		if body != nil {
			body.observe(func(data []byte, incomplete string) {
				captured := describeBody(requestType, data, incomplete)
				wire.Request.Body, wire.Request.LinesPaths = captured.value, captured.paths
				wire.Request.BodyNote, wire.Request.BodyBytes = captured.note, captured.size
				wire.Request.BodyIncomplete, wire.Request.BodySHA256 = captured.incomplete, captured.digest
			})
		}
		wire.DurationMS = time.Since(started).Milliseconds()
		capture.add(wire)
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil {
		wire.Error = err.Error()
		record()
		return resp, err
	}
	wr := &WireResponse{Status: resp.StatusCode, Headers: RedactHeaders(resp.Header)}
	wire.Response = wr
	responseType := resp.Header.Get("Content-Type")
	switch {
	case isEventStream(responseType):
		wr.BodyNote = "event stream: the stream is not kept as events; the assembled result is the exchange's response"
		record()
	case resp.StatusCode == http.StatusSwitchingProtocols:
		wr.BodyNote = "upgraded connection: the duplex stream is not recorded"
		record()
	case resp.Body == nil || resp.Body == http.NoBody:
		record()
	default:
		resp.Body = &teeBody{
			src: resp.Body, size: resp.ContentLength,
			done: func(body []byte, incomplete string) {
				captured := describeBody(responseType, body, incomplete)
				wr.Body, wr.LinesPaths = captured.value, captured.paths
				wr.BodyNote, wr.BodyBytes = captured.note, captured.size
				wr.BodyIncomplete, wr.BodySHA256 = captured.incomplete, captured.digest
				if problem, ok := strings.CutPrefix(incomplete, "reading body: "); ok {
					wire.Error = "reading response body: " + problem
				}
				record()
			},
		}
	}
	return resp, nil
}

func describeRequest(req *http.Request) WireRequest {
	wr := WireRequest{
		Method:  req.Method,
		URL:     RedactURL(req.URL.String()),
		Headers: RedactHeaders(req.Header),
	}
	if req.Host != "" {
		if wr.Headers == nil {
			wr.Headers = make(map[string][]string)
		}
		wr.Headers["Host"] = []string{req.Host}
	}
	return wr
}

type capturedBody struct {
	value      any
	paths      []string
	note       string
	size       int
	incomplete bool
	digest     string
}

func describeBody(contentType string, body []byte, incomplete string) capturedBody {
	value, paths, note := encodeBody(contentType, body)
	out := capturedBody{value: value, paths: paths, note: note, size: len(body)}
	if incomplete != "" {
		out.incomplete = true
		if note != "" {
			incomplete += " (" + note + ")"
		}
		out.note = incomplete
	} else if value != nil {
		out.digest = bodyDigest(body)
	}
	return out
}

const (
	wireTextNote     = "text body (not JSON); stored as lines"
	wireJSONTextNote = "JSON body with original formatting; stored as lines"
)

func bodyDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// encodeBody uses the ordered tree when its JSON representation keeps the
// exact bytes. Text lines preserve bodies that use other spacing or escapes.
func encodeBody(contentType string, body []byte) (any, []string, string) {
	if len(body) == 0 {
		return nil, nil, ""
	}
	if !utf8.Valid(body) {
		return nil, nil, "binary body of " + contentType + " not recorded"
	}
	if tree, err := DecodeOrdered(body); err == nil {
		if rendered, err := marshalPlain(tree); err == nil && bytes.Equal(rendered, body) {
			if tree == nil {
				return json.RawMessage("null"), nil, ""
			}
			split, paths := SplitLines(tree)
			return split, paths, ""
		}
		return Lines(string(body)), nil, wireJSONTextNote
	}
	return Lines(string(body)), nil, wireTextNote
}

func isEventStream(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return strings.Contains(strings.ToLower(contentType), "event-stream")
	}
	return mt == "text/event-stream"
}

// teeBody copies the reads visible at the transport boundary. Close may run
// concurrently with Read. A snapshot before EOF or the declared length
// records only the bytes observed up to that point.
type teeBody struct {
	src  io.ReadCloser
	size int64
	done func([]byte, string)

	mu     sync.Mutex
	buf    bytes.Buffer
	err    error
	closed bool
	once   sync.Once
}

func (b *teeBody) Read(p []byte) (int, error) {
	n, err := b.src.Read(p)
	b.mu.Lock()
	b.buf.Write(p[:n])
	if err != nil && b.err == nil {
		b.err = err
	}
	b.mu.Unlock()
	if err != nil {
		b.finish()
	}
	return n, err
}

func (b *teeBody) Close() error {
	err := b.src.Close()
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.finish()
	return err
}

func (b *teeBody) finish() {
	if b.done != nil {
		b.once.Do(func() { b.observe(b.done) })
	}
}

func (b *teeBody) observe(record func([]byte, string)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var incomplete string
	switch {
	case b.err != nil && b.err != io.EOF:
		incomplete = "reading body: " + b.err.Error()
	case b.size > 0 && int64(b.buf.Len()) != b.size:
		incomplete = fmt.Sprintf("incomplete body: read %d of %d bytes", b.buf.Len(), b.size)
	case b.err == io.EOF || b.size > 0:
	case b.closed:
		incomplete = "incomplete body: closed before EOF"
	default:
		incomplete = "incomplete body: transport returned before EOF"
	}
	record(b.buf.Bytes(), incomplete)
}

// ExecRun is one subprocess model call: the command line, what was piped in,
// what came out.
type ExecRun struct {
	Command  string
	Args     []string
	Stdin    string
	Stdout   string
	Stderr   string
	ExitCode int
	Err      error
	Started  time.Time
	Duration time.Duration
}

// RecordExec records a CLI-backed model call into the capture on ctx. It
// stores the argument vector and stdin as the request and stdout/stderr as the
// response; the environment (where CLI engines keep their credentials) is never
// recorded. A context with no capture records nothing.
func RecordExec(ctx context.Context, r ExecRun) {
	capture := CaptureFrom(ctx)
	if capture == nil {
		return
	}
	reqTree, _ := ToTree(map[string]any{"args": r.Args, "stdin": r.Stdin})
	split, paths := SplitLines(reqTree)
	wire := Wire{
		Transport:  "exec",
		Started:    r.Started,
		DurationMS: r.Duration.Milliseconds(),
		Request: WireRequest{
			Method:     "exec",
			URL:        r.Command,
			Body:       split,
			LinesPaths: paths,
			BodyNote:   "argument vector and stdin; environment not recorded",
		},
	}
	respTree, _ := ToTree(map[string]any{"stdout": r.Stdout, "stderr": r.Stderr})
	respSplit, respPaths := SplitLines(respTree)
	wire.Response = &WireResponse{Status: r.ExitCode, Body: respSplit, LinesPaths: respPaths, BodyNote: "status is the exit code"}
	if r.Err != nil {
		wire.Error = r.Err.Error()
	}
	capture.add(wire)
}

// ExitCode is the exit code of a finished command, or -1 when it never ran.
func ExitCode(cmd *exec.Cmd) int {
	if cmd == nil || cmd.ProcessState == nil {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}
