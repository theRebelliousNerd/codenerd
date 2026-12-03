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
	"strconv"
	"strings"
	"testing"
	"time"

	"codenerd/internal/mangle"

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

func TestMangleLSPCLIResolvesWorkspaceRootAliases(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	physical := filepath.Join(base, "disk root")
	if err := os.Mkdir(physical, 0o700); err != nil {
		t.Fatal(err)
	}
	logical := filepath.Join(base, "editor root")
	if err := os.Symlink(physical, logical); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("directory symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	const file = "workspace # 100% 雪.mg"
	if err := os.WriteFile(filepath.Join(physical, file), []byte("Decl witness(X).\nwitness(/ok).\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logicalURI := mangle.FileURI(filepath.Join(logical, file))
	physicalURI := mangle.FileURI(filepath.Join(physical, file))
	for _, selected := range []string{logical, physical} {
		t.Run(filepath.Base(selected), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMangleLSPCLIUsesEncodedWorkspaceFileURI$")
			child.Env = append(os.Environ(), "CODENERD_TEST_MANGLE_LSP_WORKSPACE="+selected)
			var frames strings.Builder
			send := func(message string) {
				fmt.Fprintf(&frames, "Content-Length: %d\r\n\r\n%s", len(message), message)
			}
			send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"rootUri":%q}}`, mangle.FileURI(logical)))
			for i, uri := range []string{logicalURI, physicalURI} {
				send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"textDocument/definition","params":{"textDocument":{"uri":%q},"position":{"line":1,"character":2}}}`, i+2, uri))
			}
			child.Stdin = strings.NewReader(frames.String())
			out, err := child.Output()
			if err != nil {
				t.Fatalf("mangle-lsp subprocess: %v (%s)", err, out)
			}
			wire := string(out)
			for id, want := range []string{"", logicalURI, physicalURI} {
				header, rest, ok := strings.Cut(wire, "\r\n\r\n")
				length, err := strconv.Atoi(strings.TrimPrefix(header, "Content-Length: "))
				if !ok || err != nil || length < 1 || length > len(rest) {
					t.Fatalf("invalid CLI frame: %q", wire)
				}
				body := rest[:length]
				wire = rest[length:]
				var response struct {
					ID     int                  `json:"id"`
					Result struct{ URI string } `json:"result"`
				}
				if err := json.Unmarshal([]byte(body), &response); err != nil || response.ID != id+1 ||
					(want != "" && response.Result.URI != want) {
					t.Fatalf("CLI response = %s; expected result URI %q: %v", body, want, err)
				}
			}
			if wire != "" {
				t.Fatalf("unexpected framed response tail %q", wire)
			}
		})
	}
}
