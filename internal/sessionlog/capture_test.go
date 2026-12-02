package sessionlog

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const secretKey = "sk-ant-SECRET-0123456789"

func TestWireCaptureRecordsTheExactRequestAndResponseWithoutCredentials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"model":"claude-x"`) {
			t.Errorf("the server must still receive the body, got %q", body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=topsecret")
		_, _ = w.Write([]byte(`{"id":"msg_1","content":[{"type":"text","text":"line a\nline b"}],"usage":{"input_tokens":3}}`))
	}))
	defer srv.Close()

	s, _ := installStore(t, "session-1", true)
	client := WrapClient(&http.Client{})
	ctx, call := Begin(WithChat(context.Background()), CallMeta{Purpose: "session", Provider: "anthropic"})

	reqBody := `{"model":"claude-x","system":[{"type":"text","text":"sys1\nsys2","cache_control":{"type":"ephemeral"}}],"max_tokens":16}`
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/messages?key="+secretKey+"&beta=1", strings.NewReader(reqBody))
	req.Header.Set("x-api-key", secretKey)
	req.Header.Set("Authorization", "Bearer "+secretKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(got), "line a") {
		t.Fatalf("the caller must still get the response, got %q", got)
	}
	call.End(Result{})

	var ex Exchange
	path := sessionPath(s, "session-1", "chat", "0001-session.json")
	readJSON(t, path, &ex)
	if len(ex.Wire) != 1 {
		t.Fatalf("wire = %d round trips, want 1", len(ex.Wire))
	}
	w := ex.Wire[0]
	if w.Attempt != 1 || w.Transport != "http" || w.Request.Method != "POST" {
		t.Fatalf("wire header: %+v", w)
	}
	if strings.Contains(w.Request.URL, secretKey) || !strings.Contains(w.Request.URL, "beta=1") {
		t.Fatalf("URL key must be redacted and the rest kept: %s", w.Request.URL)
	}
	if w.Request.Headers["X-Api-Key"][0] != Redacted || w.Request.Headers["Authorization"][0] != Redacted {
		t.Fatalf("credential headers must be redacted: %v", w.Request.Headers)
	}
	if w.Request.Headers["Anthropic-Version"][0] != "2023-06-01" {
		t.Fatalf("other headers must be kept: %v", w.Request.Headers)
	}
	if w.Response.Headers["Set-Cookie"][0] != Redacted {
		t.Fatalf("response cookies must be redacted: %v", w.Response.Headers)
	}
	raw := readFile(t, path)
	if strings.Contains(raw, secretKey) || strings.Contains(raw, "topsecret") {
		t.Fatalf("a credential reached the exchange file:\n%s", raw)
	}

	// The body round-trips to the bytes that were sent.
	tree, _ := DecodeOrdered([]byte(readJSONBody(t, raw, "request")))
	restored, err := RestoreTree(tree, w.Request.LinesPaths)
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := marshalPlain(restored); string(out) != reqBody {
		t.Fatalf("request body not restored exactly\n got: %s\nwant: %s", out, reqBody)
	}
	if w.Response.Status != 200 || w.Response.BodyBytes == 0 {
		t.Fatalf("response: %+v", w.Response)
	}
	respTree, _ := DecodeOrdered([]byte(readJSONBody(t, raw, "response")))
	respBack, err := RestoreTree(respTree, w.Response.LinesPaths)
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := marshalPlain(respBack); !strings.Contains(string(out), `"text":"line a\nline b"`) {
		t.Fatalf("response body not restored: %s", out)
	}
}

// readJSONBody extracts the "body" of wire[0].request or .response from file
// text, as JSON.
func readJSONBody(t *testing.T, file, which string) string {
	t.Helper()
	tree, err := DecodeOrdered([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	wire := tree.(*Object).Values["wire"].([]any)[0].(*Object)
	section := wire.Values[which].(*Object)
	out, err := marshalPlain(section.Values["body"])
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestWireCaptureRecordsEveryRetryAndTheTransportError(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	s, _ := installStore(t, "session-1", true)
	client := WrapClient(&http.Client{})
	ctx, call := Begin(WithChat(context.Background()), CallMeta{Purpose: "session"})
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader(`{"n":1}`))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	dead, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:1/", nil)
	_, _ = client.Do(dead)
	call.End(Result{})
	var ex Exchange
	readJSON(t, sessionPath(s, "session-1", "chat", "0001-session.json"), &ex)
	if len(ex.Wire) != 3 || ex.Wire[0].Response.Status != 429 || ex.Wire[1].Response.Status != 200 || ex.Wire[2].Error == "" {
		t.Fatalf("wire = %+v", ex.Wire)
	}
	for i, w := range ex.Wire {
		if w.Attempt != i+1 {
			t.Errorf("attempt %d numbered %d", i+1, w.Attempt)
		}
	}
	if ex.LogicalRequest != nil {
		t.Error("a call with wire capture must not also carry the logical request")
	}
}

func TestEventStreamBodyIsNamedNotSilentlyDropped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"delta\":\"hi\"}\n\n"))
	}))
	defer srv.Close()
	s, _ := installStore(t, "session-1", true)
	client := WrapClient(&http.Client{})
	ctx, call := Begin(WithChat(context.Background()), CallMeta{Purpose: "session"})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "hi") {
		t.Fatalf("the stream must reach the caller untouched, got %q", body)
	}
	call.End(Result{Response: &Response{Text: []string{"hi"}, Streamed: true}})
	var ex Exchange
	readJSON(t, sessionPath(s, "session-1", "chat", "0001-session.json"), &ex)
	if got := ex.Wire[0].Response; got.Body != nil || !strings.Contains(got.BodyNote, "event stream") {
		t.Fatalf("a streamed body must be named as omitted, got %+v", got)
	}
}

func TestBinaryBodyIsNamedNotSilentlyDropped(t *testing.T) {
	s, _ := installStore(t, "session-1", true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	client := WrapClient(&http.Client{})
	ctx, call := Begin(WithChat(context.Background()), CallMeta{Purpose: "upload"})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader("\xff\xfe\x00\x01"))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	call.End(Result{})
	var ex Exchange
	readJSON(t, sessionPath(s, "session-1", "chat", "0001-upload.json"), &ex)
	if r := ex.Wire[0].Request; r.Body != nil || !strings.Contains(r.BodyNote, "binary") || r.BodyBytes != 4 {
		t.Fatalf("binary body must be named with its size: %+v", r)
	}
}

func TestNoCapturePassesThroughUntouched(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	client := WrapClient(&http.Client{})
	resp, err := client.Post(srv.URL, "text/plain", strings.NewReader("echo"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); string(b) != "echo" {
		t.Fatalf("got %q", b)
	}
}

func TestWrapClientDoesNotMutateTheCallersClient(t *testing.T) {
	orig := &http.Client{Timeout: time.Second}
	wrapped := WrapClient(orig)
	if orig.Transport != nil {
		t.Fatal("WrapClient must not change the client it was given")
	}
	if wrapped.Timeout != time.Second {
		t.Fatal("WrapClient must keep the client's settings")
	}
	if WrapClient(wrapped) != wrapped {
		t.Fatal("wrapping twice must be a no-op")
	}
}

func TestExecRunRecordsArgvStdinAndOutputButNotTheEnvironment(t *testing.T) {
	s, _ := installStore(t, "session-1", true)
	ctx, call := Begin(WithChat(context.Background()), CallMeta{Purpose: "session", Provider: "claude-cli"})
	RecordExec(ctx, ExecRun{
		Command: "claude", Args: []string{"-p", "--system-prompt", "be brief\nand kind"},
		Stdin: "question\nline two", Stdout: `{"result":"ok"}`, Stderr: "warn", ExitCode: 0,
		Started: time.Now(), Duration: 5 * time.Millisecond,
	})
	RecordExec(ctx, ExecRun{Command: "claude", Err: errors.New("exit status 1"), ExitCode: 1})
	call.End(Result{})
	var ex Exchange
	path := sessionPath(s, "session-1", "chat", "0001-session.json")
	readJSON(t, path, &ex)
	if len(ex.Wire) != 2 || ex.Wire[0].Transport != "exec" || ex.Wire[0].Request.URL != "claude" {
		t.Fatalf("wire = %+v", ex.Wire)
	}
	raw := readFile(t, path)
	tree, _ := DecodeOrdered([]byte(readJSONBody(t, raw, "request")))
	restored, err := RestoreTree(tree, ex.Wire[0].Request.LinesPaths)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := marshalPlain(restored)
	if !strings.Contains(string(out), `"stdin":"question\nline two"`) || !strings.Contains(string(out), `"be brief\nand kind"`) {
		t.Fatalf("argv/stdin not restored: %s", out)
	}
	if ex.Wire[1].Error != "exit status 1" || ex.Wire[1].Response.Status != 1 {
		t.Fatalf("a failed run must carry its error and exit code: %+v", ex.Wire[1])
	}
	// No capture on ctx: nothing recorded, nothing panics.
	RecordExec(context.Background(), ExecRun{Command: "x"})
}

func TestExitCodeOfACommandThatNeverRan(t *testing.T) {
	if ExitCode(nil) != -1 || ExitCode(exec.Command("true")) != -1 {
		t.Fatal("a command that never ran has exit code -1")
	}
}

type captureTransportFunc func(*http.Request) (*http.Response, error)

func (f captureTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failingCaptureBody struct {
	err    error
	reads  int
	closes int
}

func (b *failingCaptureBody) Read(p []byte) (int, error) {
	b.reads++
	return copy(p, "{}"), b.err
}

func (b *failingCaptureBody) Close() error {
	b.closes++
	return nil
}

func TestWireCaptureLeavesStreamingRequestReadFailureWithTransport(t *testing.T) {
	capture := &Capture{}
	broken := errors.New("request source failed")
	body := &failingCaptureBody{err: broken}
	req, err := http.NewRequestWithContext(WithCapture(context.Background(), capture), http.MethodPost, "https://example.test/", body)
	if err != nil {
		t.Fatal(err)
	}
	rt := WireTransport(captureTransportFunc(func(r *http.Request) (*http.Response, error) {
		if body.reads != 0 || body.closes != 0 || r.GetBody != nil {
			t.Fatalf("capture touched request before transport: %+v", body)
		}
		prefix, err := io.ReadAll(r.Body)
		if !errors.Is(err, broken) || string(prefix) != "{}" {
			t.Fatalf("transport read %q, err %v", prefix, err)
		}
		return nil, errors.Join(err, r.Body.Close())
	}))
	if _, err := rt.RoundTrip(req); !errors.Is(err, broken) {
		t.Fatalf("RoundTrip err %v, want source failure", err)
	}
	if req.Body != body || body.closes != 1 {
		t.Fatalf("caller request changed or close count incorrect: body %T, closes %d", req.Body, body.closes)
	}
	wires := capture.Wires()
	if len(wires) != 1 || !wires[0].Request.BodyIncomplete || wires[0].Request.BodyBytes != 2 {
		t.Fatalf("wire did not record incomplete request evidence: %+v", wires)
	}
	data, err := MarshalFile(Exchange{Wire: wires})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WireBody(data, 0, false); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("replay accepted an incomplete request: %v", err)
	}
}

func TestWireCaptureRejectsValidLookingResponsePrefixes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  io.ReadCloser
		want  error
		close bool
	}{
		{"short close", io.NopCloser(strings.NewReader("{} trailing data")), nil, true},
		{"read failure", &failingCaptureBody{err: io.ErrUnexpectedEOF}, io.ErrUnexpectedEOF, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := &Capture{}
			req, err := http.NewRequestWithContext(WithCapture(context.Background(), capture), http.MethodGet, "https://example.test/", nil)
			if err != nil {
				t.Fatal(err)
			}
			rt := WireTransport(captureTransportFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: tc.body, ContentLength: -1}, nil
			}))
			resp, err := rt.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 2)
			n, err := resp.Body.Read(buf)
			if !errors.Is(err, tc.want) || string(buf[:n]) != "{}" {
				t.Fatalf("caller read %q, err %v", buf[:n], err)
			}
			if tc.close && len(capture.Wires()) != 0 {
				t.Fatal("response recorded before close")
			}
			if err := resp.Body.Close(); err != nil {
				t.Fatal(err)
			}
			wires := capture.Wires()
			if len(wires) != 1 || !wires[0].Response.BodyIncomplete || wires[0].Response.BodyBytes != 2 {
				t.Fatalf("wire did not record incomplete response evidence: %+v", wires)
			}
			data, err := MarshalFile(Exchange{Wire: wires})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := WireBody(data, 0, true); err == nil || !strings.Contains(err.Error(), "incomplete") {
				t.Fatalf("replay accepted an incomplete response: %v", err)
			}
		})
	}
}

func TestWireCaptureUsesTheBodyReadByTransportIncludingItsRetry(t *testing.T) {
	for _, retried := range []bool{false, true} {
		capture := &Capture{}
		req, err := http.NewRequestWithContext(WithCapture(context.Background(), capture), http.MethodPost, "https://example.test/", strings.NewReader("1111"))
		if err != nil {
			t.Fatal(err)
		}
		getCalls := 0
		req.GetBody = func() (io.ReadCloser, error) {
			getCalls++
			return io.NopCloser(strings.NewReader("2222")), nil
		}
		rt := WireTransport(captureTransportFunc(func(r *http.Request) (*http.Response, error) {
			if getCalls != 0 {
				t.Fatal("capture called GetBody before the transport did")
			}
			body := r.Body
			if retried {
				if err := body.Close(); err != nil {
					return nil, err
				}
				var err error
				body, err = r.GetBody()
				if err != nil {
					return nil, err
				}
			}
			if _, err := io.Copy(io.Discard, body); err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, body.Close()
		}))
		if _, err := rt.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
		data, err := MarshalFile(Exchange{Wire: capture.Wires()})
		if err != nil {
			t.Fatal(err)
		}
		want := "1111"
		if retried {
			want = "2222"
		}
		got, err := WireBody(data, 0, false)
		if err != nil || string(got) != want {
			t.Fatalf("retry=%v: replay returned %q, err %v, want %q", retried, got, err, want)
		}
	}
}
