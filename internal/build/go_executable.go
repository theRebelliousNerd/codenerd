package build

import (
	"bytes"
	"context"
	"fmt"
	"go/version"
	"os/exec"
	"strings"
	"time"

	"codenerd/internal/processutil"
)

// ProbeGoExecutable checks that the selected host executable identifies
// itself as a Go toolchain. It never selects or downloads another toolchain.
func ProbeGoExecutable(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.Env = append(cmd.Environ(), "GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off", "GOPROXY=off")
	var output goVersionOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	err := processutil.RunContext(ctx, cmd)
	text := strings.TrimSpace(output.buffer.String())
	if err != nil {
		return fmt.Errorf("go version: %s: %w", text, err)
	}
	fields := strings.Fields(text)
	if len(fields) >= 4 && fields[0] == "go" && fields[1] == "version" &&
		(version.IsValid(fields[2]) || fields[2] == "devel") {
		if os, arch, ok := strings.Cut(fields[len(fields)-1], "/"); ok && os != "" && arch != "" {
			return nil
		}
	}
	return fmt.Errorf("unexpected go version output %q", text)
}

type goVersionOutput struct{ buffer bytes.Buffer }

func (b *goVersionOutput) Write(data []byte) (int, error) {
	const maxBytes = 4096
	remaining := maxBytes - b.buffer.Len()
	if len(data) > remaining {
		n, _ := b.buffer.Write(data[:remaining])
		return n, fmt.Errorf("go version exceeded %d output bytes", maxBytes)
	}
	return b.buffer.Write(data)
}
