package sessionlog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchReportsCorruptionAlongsideHealthyHits(t *testing.T) {
	ws := t.TempDir()
	root := filepath.Join(SessionsDir(ws), "session-a")
	if err := os.MkdirAll(filepath.Join(root, "coder-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, HistoryFile), []byte(`{"messages":[{"role":"user","content":"search witness"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(root, "coder-1", "broken.json")
	if err := os.WriteFile(corrupt, []byte(`{"content":`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := collectSearchHits(context.Background(), ws, "witness", SearchOptions{})
	if err == nil || !strings.Contains(err.Error(), "broken.json") || len(got) != 1 || got[0].Line != "search witness" {
		t.Fatalf("got = %+v, err = %v, want good hit and specific corruption error", got, err)
	}
	got, err = collectSearchHits(context.Background(), ws, "witness", SearchOptions{Agent: ChatFolder})
	if err != nil || len(got) != 1 {
		t.Fatalf("unselected corrupt agent affected search: %+v, %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err = collectSearchHits(ctx, ws, "witness", SearchOptions{})
	if !errors.Is(err, context.Canceled) || len(got) != 0 {
		t.Fatalf("pre-canceled search returned %+v, %v", got, err)
	}
}

func TestVisitSearchHitsStopsAfterCancellationAndWriterFailure(t *testing.T) {
	ws := t.TempDir()
	root := filepath.Join(SessionsDir(ws), "session-a")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, HistoryFile), []byte(`{"messages":[{"role":"user","content":"witness 1\nwitness 2"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	n := 0
	err := VisitSearchHits(ctx, ws, "witness", SearchOptions{}, func(hit Hit) error {
		n++
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatalf("canceled visit returned %v after %d matches", err, n)
	}
	writeFailure := errors.New("output writer failed")
	n = 0
	err = VisitSearchHits(context.Background(), ws, "witness", SearchOptions{}, func(hit Hit) error {
		n++
		return writeFailure
	})
	if !errors.Is(err, writeFailure) || n != 1 {
		t.Fatalf("failed visit returned %v after %d matches", err, n)
	}
}

func TestListShowsIDStartAgentsAndSize(t *testing.T) {
	ws := t.TempDir()
	makeSession(t, ws, "session-a", 0, HistoryFile, "chat/0001-session.json", "coder-1/transcript.json")
	makeSession(t, ws, "session-b", 0)
	infos, err := List(ws)
	if err != nil || len(infos) != 2 {
		t.Fatalf("List = %+v, %v", infos, err)
	}
	a := infos[0]
	if a.ID != "session-a" || a.Start.Year() != 2026 || a.Bytes == 0 || a.Files != 3 {
		t.Fatalf("session-a: %+v", a)
	}
	if strings.Join(a.Agents, ",") != "chat,coder-1" {
		t.Fatalf("agents = %v", a.Agents)
	}
	if empty, _ := List(t.TempDir()); len(empty) != 0 {
		t.Fatal("no sessions dir lists nothing")
	}
}

func TestSearchFindsLinesWithSessionAgentFileAndTurn(t *testing.T) {
	s, _ := installStore(t, "session-1", true)

	// session.json: two user turns.
	hist := `{"session_id":"session-1","messages":[
	  {"role":"user","content":"first question"},
	  {"role":"assistant","content":"first answer"},
	  {"role":"user","content":"please run go test\nthen report"},
	  {"role":"assistant","content":"ok"}]}`
	if err := os.MkdirAll(sessionPath(s, "session-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFileBytes(sessionPath(s, "session-1", HistoryFile), hist); err != nil {
		t.Fatal(err)
	}

	// A subagent transcript with the text on turn 4.
	ctx := WithTurn(WithAgent(context.Background(), "coder", "coder-9"), 4)
	tr := TranscriptFrom(ctx)
	tr.Input(ctx, "make it compile")
	tr.ToolResult(ctx, "run_build", "c1", "ok\nundefined: Frobnicate\nexit 2", true)

	// An exchange file of the chat.
	cctx, call := Begin(WithTurn(WithChat(context.Background()), 2), CallMeta{Purpose: "session"})
	_ = cctx
	call.End(Result{Response: &Response{Text: Lines("I ran go test myself\nall green")}})

	hits, err := collectSearchHits(context.Background(), s.workspace, "GO TEST", SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("hits = %+v", hits)
	}
	byFile := map[string]Hit{}
	for _, h := range hits {
		byFile[h.File] = h
	}
	h := byFile[HistoryFile]
	if h.Session != "session-1" || h.Agent != "chat" || h.Turn != 2 || h.Line != "please run go test" {
		t.Errorf("history hit: %+v", h)
	}
	h = byFile["0001-session.json"]
	if h.Agent != "chat" || h.Turn != 2 || h.Line != "I ran go test myself" {
		t.Errorf("exchange hit: %+v", h)
	}

	hits, _ = collectSearchHits(context.Background(), s.workspace, "undefined: frobnicate", SearchOptions{Agent: "coder"})
	if len(hits) != 1 || hits[0].Agent != "coder-9" || hits[0].File != TranscriptFile || hits[0].Turn != 4 || hits[0].Line != "undefined: Frobnicate" {
		t.Fatalf("transcript hit: %+v", hits)
	}
	if hits, _ = collectSearchHits(context.Background(), s.workspace, "undefined", SearchOptions{Agent: "chat"}); len(hits) != 0 {
		t.Fatalf("--agent chat must not see the coder's transcript: %+v", hits)
	}
	if hits, _ = collectSearchHits(context.Background(), s.workspace, "undefined", SearchOptions{Session: "session-other"}); len(hits) != 0 {
		t.Fatalf("--session filter: %+v", hits)
	}
	if hits, _ = collectSearchHits(context.Background(), s.workspace, "", SearchOptions{}); len(hits) != 0 {
		t.Fatal("an empty needle matches nothing")
	}
	// The schema/encoding boilerplate is not a match.
	if hits, _ = collectSearchHits(context.Background(), s.workspace, "join with", SearchOptions{}); len(hits) != 0 {
		t.Fatalf("file boilerplate matched: %+v", hits)
	}
	_ = filepath.Join
}

func collectSearchHits(ctx context.Context, workspace, query string, options SearchOptions) ([]Hit, error) {
	var hits []Hit
	err := VisitSearchHits(ctx, workspace, query, options, func(hit Hit) error {
		hits = append(hits, hit)
		return nil
	})
	return hits, err
}
