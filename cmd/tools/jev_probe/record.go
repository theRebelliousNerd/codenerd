package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"codenerd/internal/atomicfile"
	"codenerd/internal/config"
	"codenerd/internal/typesafe"
)

type labelKey struct{}

// withLabel names the case a request belongs to, for its recorded file.
func withLabel(ctx context.Context, label string) context.Context {
	return context.WithValue(ctx, labelKey{}, label)
}

// newClient builds the client from the typesafe section; with a directory it
// keeps every exchange there. The key stays in the Authorization header, which
// the recorder never reads.
func newClient(sec *config.TypeSafeConfig, dir string) (*typesafe.Client, error) {
	r, err := sec.Resolve()
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fmt.Errorf("no typesafe section")
	}
	hc := &http.Client{}
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		runDir, err := os.MkdirTemp(dir, "jev-probe-")
		if err != nil {
			return nil, err
		}
		fmt.Printf("Recording exchanges in %s\n", runDir)
		hc.Transport = &recorder{dir: runDir, next: http.DefaultTransport}
	}
	return typesafe.NewClient(typesafe.Options{Model: r.Model, BaseURL: r.BaseURL, APIKey: r.APIKey, LongContext: r.LongContext, Timeout: r.Timeout, HTTPClient: hc})
}

type recorder struct {
	dir  string
	next http.RoundTripper
	seq  atomic.Int64
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost {
		return r.next.RoundTrip(req)
	}
	if req.Body == nil {
		return nil, fmt.Errorf("record request: missing POST body")
	}
	if req.GetBody == nil {
		_ = req.Body.Close()
		return nil, fmt.Errorf("record request: cannot replay POST body")
	}
	requestBody, err := req.GetBody()
	if err != nil {
		_ = req.Body.Close()
		return nil, fmt.Errorf("record request: %w", err)
	}
	body, err := readRecordBody(requestBody)
	if err != nil {
		_ = req.Body.Close()
		return nil, fmt.Errorf("record request: %w", err)
	}
	resp, err := r.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	reply, err := readRecordBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("record reply: %w", err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(reply))

	label, _ := req.Context().Value(labelKey{}).(string)
	label = strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			return c
		}
		return '_'
	}, label)
	name := fmt.Sprintf("%04d-%s.json", r.seq.Add(1), label)
	requestJSON, err := indent(body)
	if err != nil {
		return nil, fmt.Errorf("encode recorded request: %w", err)
	}
	replyJSON, err := indent(reply)
	if err != nil {
		return nil, fmt.Errorf("encode recorded reply: %w", err)
	}
	rec := fmt.Sprintf("{\n\"status\": %d,\n\"request\": %s,\n\"reply\": %s\n}\n", resp.StatusCode, requestJSON, replyJSON)
	if err := atomicfile.WriteFile(filepath.Join(r.dir, name), []byte(rec), 0o600); err != nil {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("record exchange: %w", err)
	}
	return resp, nil
}

// Match the TypeSafe HTTP body's upper bound so recording cannot turn a
// bounded probe into an unbounded buffer of provider data.
func readRecordBody(body io.ReadCloser) ([]byte, error) {
	const maxRecordBody = 32 << 20
	data, err := io.ReadAll(io.LimitReader(body, maxRecordBody+1))
	if err := errors.Join(err, body.Close()); err != nil {
		return nil, err
	}
	if len(data) > maxRecordBody {
		return nil, fmt.Errorf("body exceeds %d bytes", maxRecordBody)
	}
	return data, nil
}

func indent(b []byte) ([]byte, error) {
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", " "); err != nil {
		return json.Marshal(string(b))
	}
	return out.Bytes(), nil
}
