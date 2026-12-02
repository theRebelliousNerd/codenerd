package mangle

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The stdio entry point owns process-wide stdin/stdout. Keep these tests serial.
func lspStdioFiles(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	in, err := os.CreateTemp(t.TempDir(), "input")
	require.NoError(t, err)
	out, err := os.CreateTemp(t.TempDir(), "output")
	require.NoError(t, err)
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = in, out
	t.Cleanup(func() {
		os.Stdin, os.Stdout = oldIn, oldOut
		_ = in.Close()
		_ = out.Close()
	})
	return in, out
}

func TestLSPStdioAcceptsContentTypeAndCaseInsensitiveLength(t *testing.T) {
	in, out := lspStdioFiles(t)
	for i, headers := range []string{
		"Content-Length: %d\r\nContent-Type: application/vscode-jsonrpc; charset=utf-8",
		"Content-Type: application/vscode-jsonrpc; charset=utf-8\r\ncontent-length: %d",
	} {
		// Use IDs beyond float64's exact integer range: framing must preserve
		// the caller's identifier as well as the JSON payload.
		body := fmt.Sprintf(`{"jsonrpc":"2.0","method":"initialize","id":900719925474099%d}`, i+3)
		_, err := fmt.Fprintf(in, headers+"\r\n\r\n%s", len(body), body)
		require.NoError(t, err)
	}
	_, err := in.Seek(0, io.SeekStart)
	require.NoError(t, err)
	require.NoError(t, NewLSPServer(nil).ServeStdio(context.Background()))
	_, err = out.Seek(0, io.SeekStart)
	require.NoError(t, err)
	data, err := io.ReadAll(out)
	require.NoError(t, err)
	require.Contains(t, string(data), `"id":9007199254740993`)
	require.Contains(t, string(data), `"id":9007199254740994`)
	require.Equal(t, 2, strings.Count(string(data), "Content-Length:"))
}

func TestLSPStdioTruncatedFrameReturnsError(t *testing.T) {
	in, _ := lspStdioFiles(t)
	_, err := in.WriteString("Content-Length: 70\r\n\r\n{}")
	require.NoError(t, err)
	_, err = in.Seek(0, io.SeekStart)
	require.NoError(t, err)
	require.ErrorIs(t, NewLSPServer(nil).ServeStdio(context.Background()), io.ErrUnexpectedEOF)
}

func TestLSPStdioWriteFailureReturnsError(t *testing.T) {
	in, out := lspStdioFiles(t)
	body := `{"jsonrpc":"2.0","method":"initialize","id":1}`
	_, err := fmt.Fprintf(in, "Content-Length: %d\r\n\r\n%s", len(body), body)
	require.NoError(t, err)
	_, err = in.Seek(0, io.SeekStart)
	require.NoError(t, err)
	require.NoError(t, out.Close())
	require.Error(t, NewLSPServer(nil).ServeStdio(context.Background()))
}

func TestLSPStdioCancellationInterruptsIdlePipe(t *testing.T) {
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	defer reader.Close()
	defer writer.Close()
	oldIn := os.Stdin
	defer func() { os.Stdin = oldIn }()
	os.Stdin = reader
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- NewLSPServer(nil).ServeStdio(ctx) }()
	// Start a partial frame so an idle wait occurs in the body, not just in
	// the first scheduling turn before the server acquires stdin.
	_, err = writer.WriteString("Content-Length: 70\r\n\r\n{}")
	require.NoError(t, err)
	select {
	case err := <-done:
		t.Fatalf("ServeStdio returned before cancellation: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		_ = writer.Close()
		<-done
		t.Fatal("ServeStdio remained blocked on stdin after cancellation")
	}
}

func TestLSPIndexWorkspaceRejectsNonRegularMangleFile(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink("missing-target", filepath.Join(root, "dangling.mg")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	require.ErrorContains(t, NewLSPServer(nil).IndexWorkspace(context.Background(), root), "dangling.mg")
}

func TestLSPFrameRejectsInvalidHeaders(t *testing.T) {
	for _, tc := range []struct {
		name, frame, want string
	}{
		{"missing", "Content-Type: application/vscode-jsonrpc\r\n\r\n", "missing LSP Content-Length"},
		{"duplicate", "Content-Length: 2\r\ncontent-length: 2\r\n\r\n{}", "duplicate LSP Content-Length"},
		{"negative", "Content-Length: -1\r\n\r\n", "LSP Content-Length must be between"},
		{"oversize", fmt.Sprintf("Content-Length: %d\r\n\r\n", lspMaxMessageBytes+1), "LSP Content-Length must be between"},
		{"long header", "Content-Type: " + strings.Repeat("x", lspMaxHeaderBytes) + "\r\n\r\n", "LSP header exceeds"},
		{"partial header", "Content-Length: 2\r\nContent-T", "unexpected EOF"},
		{"missing body", "Content-Length: 2\r\n\r\n", "unexpected EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorContains(t, NewLSPServer(nil).serveFrames(context.Background(), strings.NewReader(tc.frame), io.Discard), tc.want)
		})
	}
}

func TestLSPFramesRecoverAfterMalformedJSON(t *testing.T) {
	var out strings.Builder
	input := "Content-Length: 1\r\n\r\n{"
	body := `{"jsonrpc":"2.0","id":2,"method":"shutdown"}`
	input += fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	require.NoError(t, NewLSPServer(nil).serveFrames(context.Background(), strings.NewReader(input), &out))
	require.Contains(t, out.String(), `"id":null,"error":{"code":-32700`)
	require.Contains(t, out.String(), `"id":2,"result":null`)
}
