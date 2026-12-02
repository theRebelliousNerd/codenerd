package system

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/codefamily"
	"codenerd/internal/core"
	"codenerd/internal/types"
)

// The boot check asserts a row for each declared member the workspace cannot
// resolve, and none for members it can.
func TestCheckCodeFamilyMembers_AssertsOnlyUnresolvedMembers(t *testing.T) {
	root := t.TempDir()
	for rel, body := range map[string]string{
		"go.mod":     "module fixture\n\ngo 1.22\n",
		"a/retry.go": "package a\n\nfunc Retry() {}\n",
		"b/retry.go": "package b\n\nfunc Retry() {}\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	k, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	families := []codefamily.Family{{
		ID:                 "retry",
		Members:            []string{"fn:a.Retry", "fn:b.Retry", "fn:b.Renamed"},
		SharedRequirements: []string{"honor cancellation"},
	}}
	checkCodeFamilyMembers(context.Background(), root, k, families)
	rows, err := k.Query("code_family_member_unresolved")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || types.ExtractString(rows[0].Args[1]) != "fn:b.Renamed" {
		t.Fatalf("unresolved rows = %v; want only fn:b.Renamed", rows)
	}
}

func TestCodeFamilyCheckUsesRuntimeIdentityAndReplacesOnlyCompleteObservations(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "init.go")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("package fixture\nfunc init() {}\nfunc init() {}\nfunc Another() {}\n")
	k, err := core.NewRealKernelWithWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	families := []codefamily.Family{{
		ID: "initializers", Members: []string{"fn:fixture.init", "fn:fixture.Another"},
		SharedRequirements: []string{"honor cancellation"},
	}}
	check := func(want int) {
		t.Helper()
		checkCodeFamilyMembers(t.Context(), root, k, families)
		got, err := k.Query("code_family_member_unresolved")
		if err != nil || len(got) != want {
			t.Fatalf("family diagnostics = %v, %v, want %d", got, err, want)
		}
		if want == 1 && types.ExtractString(got[0].Args[1]) != "fn:fixture.init" {
			t.Errorf("wrong unresolved member: %v", got)
		}
	}
	check(1)
	write("package fixture\nfunc broken(\n")
	check(1) // incomplete census cannot replace trustworthy prior diagnostics
	write("package fixture\nfunc init() {}\nfunc Another() {}\n")
	check(0)
}
