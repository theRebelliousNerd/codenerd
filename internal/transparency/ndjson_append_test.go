package transparency

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An independent logger can write after any individual append is complete.
type betweenAppends struct {
	*os.File
	afterFirst func()
	writes     int
}

func (w *betweenAppends) Write(b []byte) (int, error) {
	n, err := w.File.Write(b)
	w.writes++
	if w.writes == 1 && err == nil {
		w.afterFirst()
	}
	return n, err
}

func TestNDJSONSink_AppendRecordsStayWholeAcrossIndependentBuses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.ndjson")
	t.Setenv(NDJSONEventEnvVar, "")
	first := NewGlassBoxEventBus()
	defer first.Close()
	first.Enable()

	t.Setenv(NDJSONEventEnvVar, path)
	second := NewGlassBoxEventBus()
	defer second.Close()
	second.Enable()

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 3, 1, 2, 3, 4, time.UTC)
	writer := &betweenAppends{File: f, afterFirst: func() {
		second.EmitImmediate(GlassBoxEvent{
			Timestamp: at, Category: CategoryKernel, Summary: "second stream", TurnID: 8,
		})
	}}
	first.AddSink(NewNDJSONSink(writer))
	details := strings.Repeat("log entry\nbar\t", 520)
	first.EmitImmediate(GlassBoxEvent{
		Timestamp: at, Category: CategoryRouting, Summary: "first stream", Details: details,
		TurnID: 7, Source: "fixture", Duration: 23 * time.Millisecond,
	})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := strings.CutSuffix(string(data), "\n")
	if !ok {
		t.Fatal("append file lacks a final newline")
	}
	lines := strings.Split(raw, "\n")
	got := make([]ndjsonEvent, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &got[i]); err != nil {
			t.Fatalf("line %d invalid NDJSON after %d underlying writes for the first event: %v", i, writer.writes, err)
		}
	}
	want := []ndjsonEvent{
		{ID: 1, Timestamp: at.Format(time.RFC3339Nano), Category: "routing", Summary: "first stream", Details: details, TurnID: 7, DurationMs: 23, Source: "fixture"},
		{ID: 1, Timestamp: at.Format(time.RFC3339Nano), Category: "kernel", Summary: "second stream", TurnID: 8},
	}
	if len(got) != len(want) {
		t.Fatalf("append file has %d lines, want %d", len(got), len(want))
	}
	for i, event := range got {
		if event != want[i] {
			t.Errorf("line %d got %q (details length %d), want %q (details length %d)", i, event.Summary, len(event.Details), want[i].Summary, len(want[i].Details))
		}
	}
	if writer.writes != 1 {
		t.Errorf("first event used %d underlying writes, want one", writer.writes)
	}
}

type shortAppendWriter struct {
	writes int
	closes int
	err    error
}

func (w *shortAppendWriter) Write(b []byte) (int, error) {
	w.writes++
	return len(b) / 2, w.err
}

func (w *shortAppendWriter) Close() error {
	w.closes++
	return nil
}

func TestNDJSONSink_StopsAfterIncompleteWriteAndStillCloses(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "short"},
		{name: "partial with error", err: os.ErrPermission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := &shortAppendWriter{err: tc.err}
			sink := NewNDJSONSink(writer)
			sink.Write(GlassBoxEvent{Summary: "first"})
			sink.Write(GlassBoxEvent{Summary: "never appended after partial first record"})
			if err := sink.Close(); err != nil {
				t.Fatal(err)
			}
			if err := sink.Close(); err != nil {
				t.Fatal(err)
			}
			if writer.writes != 1 || writer.closes != 1 {
				t.Errorf("underlying writes=%d closes=%d, want one of each", writer.writes, writer.closes)
			}
		})
	}
}
