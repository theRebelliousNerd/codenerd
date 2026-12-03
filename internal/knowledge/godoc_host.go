package knowledge

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	"codenerd/internal/build"
)

// The production sources share one recent capability observation about the
// selected executable. A new PATH target or changed executable is rechecked.
var goDocCapabilities = struct {
	gate       chan struct{}
	path       string
	info       os.FileInfo
	err        error
	validUntil time.Time
}{gate: make(chan struct{}, 1)}

func goDocHostExecutable(ctx context.Context) (string, error) {
	path, err := exec.LookPath("go")
	if err != nil {
		return "", fmt.Errorf("%w: no go toolchain on PATH: %v", ErrUnavailable, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%w: inspect Go executable %q: %v", ErrUnavailable, path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: Go executable %q is not a regular file", ErrUnavailable, path)
	}

	// Bound both admission and a new probe. Other subjects commonly need this
	// same identification result, including a wrong executable or timeout.
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cache := &goDocCapabilities
	select {
	case cache.gate <- struct{}{}:
		defer func() { <-cache.gate }()
	case <-wait.Done():
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("%w: waiting for the Go executable probe: %v", ErrUnavailable, wait.Err())
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	now := time.Now()
	if cache.path == path && cache.info != nil && now.Before(cache.validUntil) &&
		os.SameFile(cache.info, info) && cache.info.Size() == info.Size() &&
		cache.info.Mode() == info.Mode() && cache.info.ModTime().Equal(info.ModTime()) {
		return path, cache.err
	}

	probeErr := build.ProbeGoExecutable(wait, path)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	err = nil
	if probeErr != nil {
		err = fmt.Errorf("%w: Go executable %q is unusable: %v", ErrUnavailable, path, probeErr)
	}
	cache.path, cache.info, cache.err = path, info, err
	cache.validUntil = time.Now().Add(time.Minute)
	return path, err
}
