//go:build windows

package browser

import (
	"strings"
	"testing"
	"time"

	"codenerd/internal/config"
)

var _ ProcessQuerier = (*windowsProcessQuerier)(nil)

func TestDecodeChromeProcesses(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		count       int
		bad         bool
	}{
		{"missing output", "", 0, true}, {"null", "null", 0, true}, {"empty snapshot", "[]", 0, false},
		{"single", `{"ProcessId":10,"ParentProcessId":9,"CommandLine":"chrome"}`, 1, false},
		{"array", `[{"ProcessId":10,"ParentProcessId":9,"CommandLine":"chrome"}]`, 1, false},
		{"malformed", `{`, 0, true}, {"missing PID", `{}`, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeChromeProcesses([]byte(tc.input))
			if (err != nil) != tc.bad || len(got) != tc.count {
				t.Fatalf("decode = %v, %v", got, err)
			}
		})
	}
}

func TestChromeProcessQueryErrorDetailBoundsDiagnostic(t *testing.T) {
	detail := chromeProcessQueryErrorDetail([]byte("\x1b\r\nCimJob_Broken\r\n" + strings.Repeat("x", 2048)))
	if !strings.HasPrefix(detail, "CimJob_Broken ") || strings.ContainsAny(detail, "\x1b\r\n") || len(detail) > 1024 {
		t.Fatalf("unexpected helper diagnostic %q (%d bytes)", detail, len(detail))
	}
}

func TestWindowsChromeProcessQueryUsesNativeHelper(t *testing.T) {
	policy := config.DefaultBrowserReaperConfig()
	q := newProcessQuerier(policy)
	started := time.Now()
	if _, err := q.QueryChromeProcesses(t.Context()); err != nil {
		t.Fatalf("Windows PowerShell failed to report the Chrome process snapshot after %s (budget %s): %v", time.Since(started), policy.Timeout(), err)
	}
	t.Logf("Windows Chrome process snapshot after %s (budget %s)", time.Since(started), policy.Timeout())
}
