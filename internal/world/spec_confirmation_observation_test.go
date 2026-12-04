package world

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/specs"
	"codenerd/internal/tools"
	"codenerd/internal/tools/codedom"
)

func TestRegisteredSpecConfirmationRequiresTheMeasuredSourcePair(t *testing.T) {
	const sourcePath = "src/Demo.java"
	const sectionPath = "Docs/guide.md"
	const source = "class Demo { static String message() { return \"original\"; } }\n"
	const section = "# Guide\n\n## Message\nRead `src/Demo.java:Demo.message` for the current message.\n"
	key := specs.LinkKey{Spec: sectionPath + ":Guide > Message", Code: sourcePath + ":Demo.message"}
	for _, mode := range []string{"unchanged", "inside workspace alias", "registered Java edit", "section edit", "removed section", "removed code", "malformed code", "alias to outside", "dirty during confirmation", "unrelated file"} {
		t.Run(mode, func(t *testing.T) {
			stamp := time.Now().Add(-time.Hour)
			root := specWorkspace(t, map[string]string{
				sourcePath: source, sectionPath: section,
				"src/Unrelated.java": "class Unrelated {}\n",
			}, stamp, stamp)
			if mode == "inside workspace alias" {
				target := filepath.Join(root, "src", "target.data")
				if err := os.WriteFile(target, []byte(source), 0o644); err != nil {
					t.Fatal(err)
				}
				alias := filepath.Join(root, sourcePath)
				if err := os.Remove(alias); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, alias); err != nil {
					t.Skipf("cannot set up admitted workspace alias: %v", err)
				}
			}
			ctx := tools.WithWorkspaceRoot(context.Background(), root)
			kernel, err := core.NewRealKernelWithWorkspace(root)
			if err != nil {
				t.Fatal(err)
			}
			scanner := NewScanner()
			scanner.specMeasure.now = func() int64 { return 100 }
			result, err := scanner.Refresh(ctx, root, nil, kernel, IncrementalOptions{})
			if err != nil || result == nil || !result.SpecMeasured {
				t.Fatalf("initial spec scan: %v, %v", result, err)
			}
			store := specs.OpenStore(root)
			before, err := store.Load()
			if err != nil || before[key].ConfirmedAt != 100 {
				t.Fatalf("initial link is missing: %v, %v", before, err)
			}
			rows := factRows(t, kernel, "spec_confirmed")
			registry := tools.NewRegistry()
			if err := codedom.RegisterAll(registry); err != nil {
				t.Fatal(err)
			}
			confirmer := NewSpecLinkConfirmer(kernel, root)
			confirmer.now = func() int64 { return 200 }
			codedom.RegisterSpecLinkConfirmer(confirmer)
			t.Cleanup(func() { codedom.RegisterSpecLinkConfirmer(nil) })
			switch mode {
			case "registered Java edit":
				opened, err := registry.Execute(ctx, "get_element", map[string]any{"path": sourcePath, "ref": key.Code})
				if err != nil {
					t.Fatal(err)
				}
				revision := regexp.MustCompile(`rev ([0-9a-f]{12})`).FindStringSubmatch(opened.Result)
				if len(revision) != 2 {
					t.Fatalf("get_element omitted the Java revision: %s", opened.Result)
				}
				if _, err = registry.Execute(ctx, "replace_element", map[string]any{
					"path": sourcePath, "ref": key.Code, "revision": revision[1], "body_only": true,
					"source": `{ return "modified"; }`,
				}); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(filepath.Join(root, sourcePath), stamp, stamp); err != nil {
					t.Fatal(err)
				}
			case "section edit":
				writeSpecFile(t, root, sectionPath, strings.Replace(section, "current", "original", 1), stamp, stamp)
			case "removed section":
				writeSpecFile(t, root, sectionPath, "# Guide\n\nNo Message section.\n", stamp, stamp)
			case "removed code":
				if err := os.Remove(filepath.Join(root, sourcePath)); err != nil {
					t.Fatal(err)
				}
			case "malformed code":
				writeSpecFile(t, root, sourcePath, strings.TrimSuffix(source, "}\n"), stamp, stamp)
			case "alias to outside":
				outside := filepath.Join(t.TempDir(), "Demo.java")
				if err := os.WriteFile(outside, []byte(source), 0o644); err != nil {
					t.Fatal(err)
				}
				original := filepath.Join(root, sourcePath)
				if err := os.Remove(original); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, original); err != nil {
					t.Skipf("cannot set up outside target alias: %v", err)
				}
			case "dirty during confirmation":
				confirmer.now = func() int64 {
					// This fires after the first measured observation. The
					// section fingerprint ignores this whitespace, but the
					// two admitted source observations must agree on bytes.
					writeSpecFile(t, root, sectionPath, strings.Replace(section, "current message", "current  message", 1), stamp, stamp)
					return 200
				}
			case "unrelated file":
				writeSpecFile(t, root, "src/Unrelated.java", "class Unrelated { int modified; }\n", stamp, stamp)
			}
			out, err := registry.Execute(ctx, "confirm_spec_link", map[string]any{"spec_ref": key.Spec, "code_ref": key.Code})
			after, loadErr := store.Load()
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if mode == "unchanged" || mode == "inside workspace alias" || mode == "unrelated file" {
				if err != nil || out == nil || !strings.Contains(out.Result, "Confirmed") || after[key].ConfirmedAt != 200 {
					t.Fatalf("legitimate confirmation failed: %+v, %v, %+v", out, err, after)
				}
			} else if err == nil || !strings.Contains(err.Error(), "refresh") || !after.Equal(before) ||
				!reflect.DeepEqual(rows, factRows(t, kernel, "spec_confirmed")) {
				t.Fatalf("stale review mutated confirmation or returned no refresh error: %+v, %v, before %+v, after %+v", out, err, before, after)
			}
		})
	}
}

func TestRegisteredSpecConfirmationRejectsNewDirectoryRefAmbiguity(t *testing.T) {
	const doc = "Docs/guide.md"
	const source = "src/message.go"
	const body = "package src\n\nfunc Message() {}\n"
	const guide = "# Guide\n\n## Message\nRead `src/message.go:Message`.\n"
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{source: body, doc: guide}, stamp, stamp)
	ctx := tools.WithWorkspaceRoot(context.Background(), root)
	kernel, err := core.NewRealKernelWithWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	scanner := NewScanner()
	scanner.specMeasure.now = func() int64 { return 100 }
	if res, err := scanner.Refresh(ctx, root, nil, kernel, IncrementalOptions{}); err != nil || res == nil || !res.SpecMeasured {
		t.Fatalf("initial scan: %v, %v", res, err)
	}
	store := specs.OpenStore(root)
	before, err := store.Load()
	key := specs.LinkKey{Spec: doc + ":Guide > Message", Code: "src.Message"}
	if err != nil || before[key].ConfirmedAt != 100 {
		t.Fatalf("initial directory ref is missing: %v, %v", before, err)
	}
	registry := tools.NewRegistry()
	if err := codedom.RegisterAll(registry); err != nil {
		t.Fatal(err)
	}
	codedom.RegisterSpecLinkConfirmer(NewSpecLinkConfirmer(kernel, root))
	t.Cleanup(func() { codedom.RegisterSpecLinkConfirmer(nil) })
	writeSpecFile(t, root, "src/another.go", body, stamp, stamp)
	_, err = registry.Execute(ctx, "confirm_spec_link", map[string]any{"spec_ref": key.Spec, "code_ref": key.Code})
	after, loadErr := store.Load()
	if err == nil || !strings.Contains(err.Error(), "refresh") || loadErr != nil || !after.Equal(before) {
		t.Fatalf("confirmation accepted an ambiguous directory ref: %v, %v, %+v", err, loadErr, after)
	}
}
