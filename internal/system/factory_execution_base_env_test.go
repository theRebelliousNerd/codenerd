package system

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/config"
)

func TestExecutionLayerConfigsPopulatesBaseEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name, module, ambient, wantGoFlags string
	}{
		{"tagged workspace", "codenerd", "", "-tags=sqlite_vec"},
		{"tagged workspace preserves ambient options", "codenerd", "-mod=readonly", "-mod=readonly -tags=sqlite_vec"},
		{"explicit tag wins", "codenerd", "-tags=custom", "-tags=custom"},
		{"ordinary workspace", "example.org/mycodenerdtools", "", ""},
		{"ordinary workspace preserves ambient options", "example.org/mycodenerdtools", "-mod=readonly", "-mod=readonly"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			headers := filepath.Join(workspace, "sqlite_headers")
			if err := os.Mkdir(headers, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(headers, "sqlite3.h"), []byte("/* fixture */"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(workspace, "go.mod"), []byte("module "+tc.module+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GOFLAGS", tc.ambient)

			appCfg := &config.UserConfig{Execution: &config.ExecutionConfig{
				AllowedBinaries: []string{"go"},
				AllowedEnvVars:  []string{"PATH"},
				DefaultTimeout:  "30s",
			}}
			executorCfg, _, err := executionLayerConfigs(appCfg, workspace)
			if err != nil {
				t.Fatal(err)
			}

			env := make(map[string]string)
			for _, entry := range executorCfg.BaseEnvironment {
				name, value, ok := strings.Cut(entry, "=")
				if ok {
					env[name] = value
				}
			}
			if got := env["CGO_CFLAGS"]; !strings.Contains(got, "-I"+headers) {
				t.Errorf("CGO_CFLAGS = %q, want include directory %q", got, headers)
			}
			if got := env["GOFLAGS"]; got != tc.wantGoFlags {
				t.Errorf("GOFLAGS = %q, want %q", got, tc.wantGoFlags)
			}
		})
	}
}
