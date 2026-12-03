package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestMangleLSPUsesSelectedWorkspace(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.WriteFile(filepath.Join(root, "file.mg"), []byte("p(/a)."), 0600); err != nil {
		t.Fatal(err)
	}
	for _, selected := range []string{"absent", filepath.Join(root, "file.mg")} {
		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		cmd.Flags().String("workspace", selected, "")
		err := runMangleLSP(cmd, nil)
		if err == nil || !strings.Contains(err.Error(), filepath.Base(selected)) {
			t.Fatalf("workspace %q error = %v", selected, err)
		}
	}
}

func TestMangleLSPCLIUsesEncodedWorkspaceFileURI(t *testing.T) {
	const childWorkspace = "CODENERD_TEST_MANGLE_LSP_WORKSPACE"
	if root := os.Getenv(childWorkspace); root != "" {
		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		cmd.Flags().String("workspace", root, "")
		if err := runMangleLSP(cmd, nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	root := t.TempDir()
	filename := filepath.Join(root, "workspace # 100% 雪.mg")
	if err := os.WriteFile(filename, []byte("Decl witness(X).\nwitness(/ok).\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	uriPath := filepath.ToSlash(filename)
	if runtime.GOOS == "windows" {
		uriPath = "/" + uriPath
	}
	uri := (&url.URL{Scheme: "file", Path: uriPath}).String()
	request := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"textDocument/definition","params":{"textDocument":{"uri":%q},"position":{"line":1,"character":2}}}`, uri)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMangleLSPCLIUsesEncodedWorkspaceFileURI$")
	child.Env = append(os.Environ(), childWorkspace+"="+root)
	child.Stdin = strings.NewReader(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(request), request))
	out, err := child.Output()
	if err != nil {
		t.Fatalf("mangle-lsp subprocess: %v (%s)", err, out)
	}
	header, body, ok := strings.Cut(string(out), "\r\n\r\n")
	if !ok || header != fmt.Sprintf("Content-Length: %d", len(body)) {
		t.Fatalf("invalid CLI JSON-RPC framing: %q", out)
	}
	var response struct {
		ID     int `json:"id"`
		Result struct {
			URI string `json:"uri"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil || response.ID != 1 || response.Result.URI != uri {
		t.Fatalf("CLI definition = %s, expected canonical URI %q: %v", body, uri, err)
	}
}
