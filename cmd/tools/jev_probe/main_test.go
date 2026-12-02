package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func TestRunRejectsEmptyProbeWithoutUsingCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(path, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run("unused", path, "", "", "", 1); err == nil || !strings.Contains(err.Error(), "no probe cases") {
		t.Fatalf("got %v, want empty-probe error", err)
	}
	if err := run("unused", path, "", "", "", 0); err == nil || !strings.Contains(err.Error(), "-runs") {
		t.Fatalf("got %v, want invalid run count", err)
	}
}

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRecorderReportsTruncatedRepliesAndWriteFailure(t *testing.T) {
	for _, mode := range []string{"valid", "truncated", "unwritable"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			recordDir := dir
			if mode == "unwritable" {
				recordDir = filepath.Join(dir, "missing")
			}
			reader := io.Reader(strings.NewReader(`{"result":"ok"}`))
			if mode == "truncated" {
				reader = io.MultiReader(strings.NewReader("{"), iotest.ErrReader(io.ErrUnexpectedEOF))
			}
			probe := &recorder{dir: recordDir, next: fixtureTransport(func(req *http.Request) (*http.Response, error) {
				_ = req.Body.Close()
				return &http.Response{StatusCode: 200, Body: io.NopCloser(reader)}, nil
			})}
			req, err := http.NewRequestWithContext(withLabel(t.Context(), "test"), http.MethodPost, "https://fixture.invalid", strings.NewReader(`{"state":"fixture"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer never-record-this")
			resp, err := probe.RoundTrip(req)
			if mode == "truncated" && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("lost reply error: %v", err)
			}
			if mode != "valid" {
				if err == nil || resp != nil {
					t.Fatalf("recording failed but returned success: %v, %v", resp, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			data, err := os.ReadFile(filepath.Join(dir, "0001-test.json"))
			if err != nil || !json.Valid(data) || strings.Contains(string(data), "never-record-this") {
				t.Fatalf("invalid record or header leaked: %q, %v", data, err)
			}
		})
	}
}
