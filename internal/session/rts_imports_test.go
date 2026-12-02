package session

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/build"
)

func TestDecodeListedPackagesRejectsIncompleteStreams(t *testing.T) {
	const root = `{"ImportPath":"test/root","Dir":"/test/root","GoFiles":["root.go"],"Imports":["test/dep"]}`
	const dep = `{"ImportPath":"test/dep","Dir":"/test/dep","GoFiles":["dep.go"]}`
	for _, tc := range []struct{ name, stream, problem string }{
		{"empty", " \n", "no package records"},
		{"empty record", root + dep + "{}", "no import path"},
		{"null record", root + dep + "null", "no import path"},
		{"truncated", root + dep + "{", "invalid package record"},
		{"trailing delimiter", root + dep + "]", "invalid package record"},
		{"duplicate import path", root + dep + dep, "duplicate package record"},
		{"missing dependency record", root, "missing dependency"},
		{"missing source directory", root + `{"ImportPath":"test/dep"}`, "has no source directory"},
		{"dependency package failure", root + `{"ImportPath":"test/dep","Error":{"Err":"failed"}}`, "failed to load"},
		{"nested dependency failure", root + `{"ImportPath":"test/dep","DepsErrors":[{"Err":"failed"}]}`, "has dependency errors"},
		{"incomplete record", root + `{"ImportPath":"test/dep","Incomplete":true}`, "is incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if graph, err := decodeListedPackages([]byte(tc.stream)); graph != nil || err == nil || !strings.Contains(err.Error(), tc.problem) {
				t.Fatalf("incomplete list returned %v, err %v, want %q", graph, err, tc.problem)
			}
		})
	}
}

func TestImportEditsKeepLinkSetRequiresCompleteGoList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, dep, file, reason string }{
		{"complete redundant edge", "", "app.go", ""},
		{"downstream load error", `import _ "rtslinks/missing"`, "app.go", "go list -deps was incomplete"},
		{"excluded edited file", "", "hidden.go", "did not include"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := writeBaselineModule(t, map[string]string{
				"go.mod":        "module rtslinks\n\ngo 1.22\n",
				"app/app.go":    "package app\nimport _ \"rtslinks/middle\"\nimport _ \"rtslinks/target\"\n",
				"app/hidden.go": "//go:build rtslinks_excluded_fixture\n\npackage app\n",
				"middle/m.go":   "package middle\nimport _ \"rtslinks/target\"\n" + tc.dep + "\n",
				"target/t.go":   "package target\n",
			})
			edits := []importEdit{{
				File:   filepath.Join(ws, "app", tc.file),
				Before: []string{"rtslinks/middle"},
				After:  []string{"rtslinks/middle", "rtslinks/target"},
			}}
			got := importEditsKeepLinkSet(context.Background(), ws, build.GetBuildEnv(nil, ws), edits)
			if (tc.reason == "" && got != "") || !strings.Contains(got, tc.reason) {
				t.Fatalf("import proof returned %q, want %q", got, tc.reason)
			}
			t.Run("workspace alias", func(t *testing.T) {
				edits[0].File = filepath.Join(throughLink(t, ws), "app", tc.file)
				got := importEditsKeepLinkSet(t.Context(), ws, build.GetBuildEnv(nil, ws), edits)
				if (tc.reason == "" && got != "") || !strings.Contains(got, tc.reason) {
					t.Fatalf("import proof through an alias returned %q, want %q", got, tc.reason)
				}
			})
		})
	}
}
