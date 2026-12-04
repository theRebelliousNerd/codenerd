package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type diagnosticWaitResult struct {
	diagnostics []Diagnostic
	err         error
}

func startDiagnosticWait(c *Client, ctx context.Context, path string) <-chan diagnosticWaitResult {
	done := make(chan diagnosticWaitResult, 1)
	go func() {
		diagnostics, err := c.WaitForDiagnostics(ctx, path)
		done <- diagnosticWaitResult{diagnostics, err}
	}()
	return done
}

func sendDiagnosticPublication(t *testing.T, conn net.Conn, path string, diagnostics []any) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics",
		"params": map[string]any{"uri": pathToURI(path), "diagnostics": diagnostics},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "Content-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		t.Fatal(err)
	}
}

func receiveDiagnosticWait(t *testing.T, done <-chan diagnosticWaitResult) diagnosticWaitResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	default:
		t.Fatal("diagnostic waiter remained blocked after its event")
		return diagnosticWaitResult{}
	}
}

func TestDiagnosticWaitBroadcastsWithoutPolling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clientSide, serverSide := net.Pipe()
		c := NewClient("/typescript", clientSide)
		defer c.Close()
		defer serverSide.Close()
		root := t.TempDir()
		target := filepath.Join(root, "target.mts")
		other := filepath.Join(root, "other.cjs")
		unpublished := filepath.Join(root, "unpublished.cjs")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		canceled, cancelOne := context.WithCancel(ctx)
		defer cancelOne()
		first, second := startDiagnosticWait(c, ctx, target), startDiagnosticWait(c, ctx, target)
		third := startDiagnosticWait(c, canceled, target)
		waiting := startDiagnosticWait(c, ctx, unpublished)
		synctest.Wait()

		cancelOne()
		synctest.Wait()
		if result := receiveDiagnosticWait(t, third); !errors.Is(result.err, context.Canceled) {
			t.Fatalf("canceled waiter = %+v", result)
		}
		sendDiagnosticPublication(t, serverSide, other, []any{})
		synctest.Wait()

		start := time.Now()
		sendDiagnosticPublication(t, serverSide, target, []any{
			map[string]any{
				"range":    map[string]any{"start": map[string]any{"line": 2}},
				"severity": 1, "message": "type error",
			},
		})
		synctest.Wait()
		for _, waiter := range []<-chan diagnosticWaitResult{first, second} {
			result := receiveDiagnosticWait(t, waiter)
			if result.err != nil || len(result.diagnostics) != 1 || result.diagnostics[0].Line != 3 {
				t.Fatalf("matching waiter = %+v", result)
			}
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("matching wait took fake time %s", elapsed)
		}
		select {
		case result := <-waiting:
			t.Fatalf("unrelated waiter returned %+v", result)
		default:
		}
		if result, err := c.WaitForDiagnostics(ctx, other); err != nil || len(result) != 0 {
			t.Fatalf("prepublished empty update = %+v, %v", result, err)
		}
		cancel()
		synctest.Wait()
		if result := receiveDiagnosticWait(t, waiting); !errors.Is(result.err, context.Canceled) {
			t.Fatalf("unpublished waiter = %+v", result)
		}
		c.diagsMu.Lock()
		pending := len(c.diagWait)
		c.diagsMu.Unlock()
		if pending != 0 {
			t.Fatalf("retained %d URI waits after publication and cancellation", pending)
		}
	})
}

func TestDiagnosticWaitWakesOnClose(t *testing.T) {
	for _, mode := range []string{"client", "transport"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clientSide, serverSide := net.Pipe()
				c := NewClient("/typescript", clientSide)
				defer c.Close()
				defer serverSide.Close()
				target := filepath.Join(t.TempDir(), "target.cjs")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				waiting := startDiagnosticWait(c, ctx, target)
				synctest.Wait()

				if mode == "client" {
					_ = c.Close()
				} else {
					_ = serverSide.Close()
				}
				synctest.Wait()
				if result := receiveDiagnosticWait(t, waiting); result.err == nil || !strings.Contains(result.err.Error(), "closed") {
					t.Fatalf("closed waiter = %+v", result)
				}
			})
		})
	}
}
