package orient

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"codenerd/internal/config"
	"codenerd/internal/types"
)

func runGit(t *testing.T, root string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_AUTHOR_NAME=Orientation fixture", "GIT_AUTHOR_EMAIL=orientation@example.invalid", "GIT_COMMITTER_NAME=Orientation fixture", "GIT_COMMITTER_EMAIL=orientation@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestRefreshStalenessPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, head, digest string
		stale              bool
	}{
		{"unchanged", "old", "one", false}, {"new commit", "new", "one", true}, {"edited document", "old", "two", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultOrientConfig()
			e, err := NewEngine(&cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			if err := e.Assert([]types.Fact{
				{Predicate: "oriented_head", Args: []any{"old"}}, {Predicate: "current_repo_head", Args: []any{tc.head}},
				{Predicate: "oriented_document", Args: []any{"DESIGN.md", "one"}}, {Predicate: "current_document", Args: []any{"DESIGN.md", tc.digest}},
			}); err != nil {
				t.Fatal(err)
			}
			if err := e.Evaluate(context.Background()); err != nil {
				t.Fatal(err)
			}
			rows, err := e.Query("orient_stale")
			if err != nil {
				t.Fatal(err)
			}
			if (len(rows) > 0) != tc.stale {
				t.Fatalf("stale rows=%v want=%v", rows, tc.stale)
			}
		})
	}
}

// Boot constructs several workspace kernels in one process, and each used to
// re-run all of Refresh. The memo may serve the second unchanged call, but a
// document edit with restored metadata must invalidate it and reach the
// freshness rules again.
func TestRefreshUnchangedMemoizedAndEditInvalidates(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGit(t, root, "init")
	if err := os.WriteFile(filepath.Join(root, "DESIGN.md"), []byte("# Design\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "DESIGN.md")
	runGit(t, root, "commit", "-m", "origin")
	cfg := config.DefaultOrientConfig()
	s, err := Measure(ctx, root, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.Engine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if err := s.Save(root, e); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		out, err := Refresh(ctx, root, nil)
		if err != nil {
			t.Fatal(err)
		}
		if out.Refreshed || len(out.Stale) != 0 {
			t.Fatalf("unchanged refresh %d = %+v, want a no-stale result", i, out)
		}
	}
	path := filepath.Join(root, "DESIGN.md")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# Rework\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	out, err := Refresh(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Pending) != 1 {
		t.Fatalf("edited refresh pending = %v, want the changed document", out.Pending)
	}
}

// A tracked document deleted from the working tree, not yet committed, is a
// removed document, not a read error. Dogfooding, every boot showed "Scan
// failed: observe tracked document .agents/skills/corpus-build/AGENTS.md: no
// such file or directory" while that deletion sat uncommitted.
func TestRefreshUncommittedDeletionIsARemovedDocument(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGit(t, root, "init")
	for _, name := range []string{"DESIGN.md", "AGENTS.md"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "origin")
	s, err := Measure(ctx, root, config.DefaultOrientConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.Engine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if err := s.Save(root, e); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	out, err := Refresh(ctx, root, nil)
	if err != nil {
		t.Fatalf("refresh after an uncommitted deletion: %v", err)
	}
	if len(out.Stale) == 0 {
		t.Fatalf("refresh = %+v, want the deleted document to make the orientation stale", out)
	}
}

func TestRefreshHistoryDeltaPreservesDays(t *testing.T) {
	base, _, err := parseHistoryFixture(commitMarker+"aaaa|1767225600\nA\tDESIGN.md\n", false)
	if err != nil {
		t.Fatal(err)
	}
	delta, _, err := parseHistoryFixture(commitMarker+"bbbb|1767225601\nM\tDESIGN.md\nA\tnew.go\n", false)
	if err != nil {
		t.Fatal(err)
	}
	rows := mergeHistory(base, delta)
	for _, row := range rows {
		if row.Predicate == "repo_file_history" && row.Args[0] == "DESIGN.md" {
			if number(row.Args[3]) != 2 || number(row.Args[4]) != 1 {
				t.Fatalf("history row=%v", row)
			}
			return
		}
	}
	t.Fatal("merged history lost the document")
}

func TestRefreshNewCommitAnswersSurvive(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGit(t, root, "init")
	if err := os.WriteFile(filepath.Join(root, "DESIGN.md"), []byte("# Design\nKeep the origin.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "DESIGN.md")
	runGit(t, root, "commit", "-m", "origin")
	cfg := config.DefaultOrientConfig()
	s, err := Measure(ctx, root, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Facts = append(s.Facts, types.Fact{Predicate: "doc_role_claim", Args: []any{"DESIGN.md", types.MangleAtom("/vision"), int64(90)}})
	e, err := s.Engine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if err := s.Save(root, e); err != nil {
		t.Fatal(err)
	}
	answers := []byte("{\n  \"keep\": \"operator decision\"\n}\n")
	answersPath := filepath.Join(root, ".nerd", "orientation", "answers.json")
	if err := os.WriteFile(answersPath, answers, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new.go"), []byte("package fixture\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "new.go")
	runGit(t, root, "commit", "-m", "extend")
	out, err := Refresh(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Refreshed || len(out.Stale) == 0 {
		t.Fatalf("refresh result=%+v", out)
	}
	addedHistory, removedHead := false, false
	for _, row := range out.Added {
		if row.Predicate == "repo_file_history" && row.Args[0] == "new.go" {
			addedHistory = true
		}
	}
	for _, row := range out.Removed {
		if row.Predicate == "oriented_head" {
			removedHead = true
		}
	}
	if !addedHistory || !removedHead {
		t.Fatalf("incremental publication omitted history/head changes: %+v", out)
	}
	fresh, err := LoadSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	found, claim := false, false
	for _, row := range fresh.Facts {
		if row.Predicate == "repo_file_history" && row.Args[0] == "new.go" {
			found = true
		}
		if row.Predicate == "doc_role_claim" {
			claim = true
		}
	}
	if !found || !claim {
		t.Fatalf("new history=%v unchanged role=%v", found, claim)
	}
	after, err := os.ReadFile(answersPath)
	if err != nil || !bytes.Equal(after, answers) {
		t.Fatalf("answers changed: %s err=%v", after, err)
	}
	if err := os.WriteFile(filepath.Join(root, "DESIGN.md"), []byte("# Changed\nA different intent.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = Refresh(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Pending) != 1 {
		t.Fatalf("pending=%v", out.Pending)
	}
	fresh, err = LoadSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	digests := 0
	for _, row := range fresh.Facts {
		if row.Predicate == "doc_role_claim" {
			t.Fatalf("changed document kept stale role: %v", row)
		}
		if row.Predicate == "doc_body_digest" && row.Args[0] == "DESIGN.md" {
			digests++
			if types.ExtractString(row.Args[1]) != documentDigest("# Changed\nA different intent.") {
				t.Fatalf("changed document kept stale body measurement: %v", row)
			}
		}
	}
	if digests != 1 {
		t.Fatalf("body digest census=%d want=1", digests)
	}
}

func TestRefreshHistoryRangeDetectsRenameHiddenByEndpoints(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGit(t, root, "init")
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("initial.go", "package fixture\nfunc FromOldIdentity() {}\n")
	write("DESIGN.md", "# Design\nAn orientation fixture.\n")
	runGit(t, root, "add", "--all")
	runGit(t, root, "commit", "-m", "initial")
	baseline, err := Measure(ctx, root, config.DefaultOrientConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := baseline.Engine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := baseline.Save(root, engine); err != nil {
		t.Fatal(err)
	}

	runGit(t, root, "mv", "initial.go", "renamed.go")
	runGit(t, root, "commit", "-m", "rename")
	write("initial.go", "package fixture\nconst NewIdentity = 1\n")
	runGit(t, root, "add", "--", "initial.go")
	runGit(t, root, "commit", "-m", "reuse the previous name")

	out, err := Refresh(ctx, root, nil)
	if err != nil || !out.Refreshed {
		t.Fatalf("refresh = %+v, %v", out, err)
	}
	refreshed, err := LoadSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	full, err := scanTestHistory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	got, want := indexHist(refreshed.Facts), indexHist(full.Facts)
	if got["initial.go"] != want["initial.go"] || got["renamed.go"] != want["renamed.go"] ||
		want["initial.go"].commits != 1 || want["renamed.go"].commits != 2 {
		t.Fatalf("delta diverged from whole history: got %v, want %v", got, want)
	}
}

func TestRefreshHistoryDeepensWithoutHeadChange(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	runGit(t, source, "init")
	for _, name := range []string{"old.go", "middle.go", "recent.go"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte("package fixture\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, source, "add", name)
		runGit(t, source, "commit", "-m", name)
	}
	remotePath := filepath.ToSlash(source)
	if filepath.VolumeName(source) != "" {
		remotePath = "/" + remotePath
	}
	remote := (&url.URL{Scheme: "file", Path: remotePath}).String()
	parent := t.TempDir()
	root := filepath.Join(parent, "shallow")
	runGit(t, parent, "clone", "--depth=1", remote, root)
	baseline, err := Measure(ctx, root, config.DefaultOrientConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := baseline.Engine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := baseline.Save(root, engine); err != nil {
		t.Fatal(err)
	}
	if out, err := Refresh(ctx, root, nil); err != nil || out.Refreshed {
		t.Fatalf("unchanged shallow orientation = %+v, %v", out, err)
	}
	runGit(t, root, "fetch", "--deepen=1", "origin")

	out, err := Refresh(ctx, root, nil)
	if err != nil || !out.Refreshed || len(out.Stale) != 1 || types.ExtractString(out.Stale[0].Args[0]) != "/history_boundary_changed" {
		t.Fatalf("same-head deepening refresh = %+v, %v", out, err)
	}
	got, err := LoadSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != baseline.Head || indexHist(got.Facts)["middle.go"].commits != 1 ||
		findArg(got.Facts, "repo_span", 2) != "2" || findArg(got.Facts, "repo_span", 3) != "/yes" {
		t.Fatalf("snapshot missed newly reachable history at %s: %v", got.Head, indexHist(got.Facts))
	}
}
