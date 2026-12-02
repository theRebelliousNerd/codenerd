//go:build !cgo

package gates

import (
	"strings"
	"testing"
)

func TestCountTestsWithoutCGO(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"store/store_test.go": "package store\nfunc TestGet(t *testing.T) {}\n",
	})
	if n, err := CountTests(root); n != 1 || err != nil {
		t.Fatalf("Go-only census = %d, %v; want 1 test", n, err)
	}
	writeFiles(t, root, map[string]string{
		"web/app.test.ts": "test('runs', () => {})\n",
	})
	if n, err := CountTests(root); n != 0 || err == nil || !strings.Contains(err.Error(), "requires a CGO-enabled build") {
		t.Fatalf("mixed census = %d, %v; want an unavailable error", n, err)
	}
}
