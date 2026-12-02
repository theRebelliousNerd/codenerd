package usage

import (
	"codenerd/internal/types"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func readUsageData(t *testing.T, path string) UsageData {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var ud UsageData
	if err := json.Unmarshal(raw, &ud); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return ud
}

func writeUsageData(t *testing.T, path string, ud UsageData) {
	t.Helper()
	payload, err := json.MarshalIndent(ud, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, payload, 0644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func seedAggregate(a *AggregatedStats) {
	cost, _ := EstimateCost("glm-4.6", 100, 50)
	a.TotalProject.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	tc := a.ByProvider["zai"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.ByProvider["zai"] = tc
	tc = a.ByModel["glm-4.6"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.ByModel["glm-4.6"] = tc
	tc = a.ByShardType["coder"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.ByShardType["coder"] = tc
	tc = a.ByShardName["coder-1"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.ByShardName["coder-1"] = tc
	tc = a.ByOperation["chat"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.ByOperation["chat"] = tc
	tc = a.BySession["sess-1"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.BySession["sess-1"] = tc
}

func addOtherWriterAggregate(a *AggregatedStats) {
	cost, _ := EstimateCost("claude-sonnet-4", 100, 50)
	a.TotalProject.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	tc := a.ByProvider["other-provider"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.ByProvider["other-provider"] = tc
	tc = a.ByModel["claude-sonnet-4"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.ByModel["claude-sonnet-4"] = tc
	tc = a.ByShardType["other-type"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.ByShardType["other-type"] = tc
	tc = a.ByShardName["other-shard"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.ByShardName["other-shard"] = tc
	tc = a.ByOperation["other-op"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.ByOperation["other-op"] = tc
	tc = a.BySession["other-session"]
	tc.AddUsage(types.UsageMetadata{InputTokens: 100, OutputTokens: 50}, cost)
	a.BySession["other-session"] = tc
}

func TestSave_WhenAnotherWriterAdvancedTheFile_ShouldMergeNotOverwrite(t *testing.T) {
	ws := t.TempDir()
	tr, err := NewTracker(ws)
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	defer tr.Close()

	ctx := WithShardContext(context.Background(), "shard-a", "type-a", "sess-a")
	tr.Record(ctx, Report{Model: "glm-4.6", Provider: "zai", Operation: "chat", Usage: types.UsageMetadata{InputTokens: 10, OutputTokens: 5}})
	if err := tr.Save(); err != nil {
		t.Fatalf("first Save: %v", err)
	}

	path := filepath.Join(ws, ".nerd", "usage.json")
	ud := readUsageData(t, path)
	addOtherWriterAggregate(&ud.Aggregate)
	writeUsageData(t, path, ud)

	tr.Record(ctx, Report{Model: "glm-4.6", Provider: "zai", Operation: "chat", Usage: types.UsageMetadata{InputTokens: 7, OutputTokens: 3}})
	if err := tr.Save(); err != nil {
		t.Fatalf("second Save: %v", err)
	}

	final := readUsageData(t, path)
	if final.Aggregate.TotalProject.Total != 175 {
		t.Fatalf("TotalProject.Total=%d, want 175", final.Aggregate.TotalProject.Total)
	}
	if final.Aggregate.TotalProject.Input != 117 {
		t.Fatalf("TotalProject.Input=%d, want 117", final.Aggregate.TotalProject.Input)
	}
	if got := final.Aggregate.ByProvider["zai"]; got.Total != 25 {
		t.Fatalf("ByProvider[zai]=%d, want 25", got.Total)
	}
	if got := final.Aggregate.ByProvider["other-provider"]; got.Total != 150 {
		t.Fatalf("ByProvider[other-provider]=%d, want 150", got.Total)
	}
	if got := final.Aggregate.ByModel["glm-4.6"]; got.Total != 25 {
		t.Fatalf("ByModel[glm-4.6]=%d, want 25", got.Total)
	}
	if got := final.Aggregate.ByModel["claude-sonnet-4"]; got.Total != 150 {
		t.Fatalf("ByModel[claude-sonnet-4]=%d, want 150", got.Total)
	}
}

func TestSave_RetryAfterSerializationFailureCountsPeerOnce(t *testing.T) {
	tr, path := newTestTracker(t, WithEventLog())
	ctx := WithShardContext(t.Context(), "coder", "coder", "retry")
	tr.Record(ctx, Report{Model: "glm-4.6", Usage: types.UsageMetadata{InputTokens: 11, OutputTokens: 4}})
	other := newUsageData()
	addOtherWriterAggregate(&other.Aggregate)
	writeUsageData(t, path, other)

	tr.mu.Lock()
	eventTime := tr.data.Events[0].Timestamp
	tr.data.Events[0].Timestamp = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	tr.mu.Unlock()
	err := tr.Flush()
	tr.mu.Lock()
	tr.data.Events[0].Timestamp = eventTime
	tr.mu.Unlock()
	if err == nil {
		t.Fatal("invalid event timestamp should block serialization")
	}
	if got := readUsageData(t, path).Aggregate.TotalProject.Total; got != 150 {
		t.Fatalf("the failed flush replaced the peer snapshot: total=%d", got)
	}
	if err := tr.Flush(); err != nil {
		t.Fatal(err)
	}
	durable := readUsageData(t, path).Aggregate
	if durable.TotalProject.Total != 165 || durable.ByProvider["other-provider"].Total != 150 {
		t.Fatalf("retry double-counted the peer: total=%d, peer=%d", durable.TotalProject.Total, durable.ByProvider["other-provider"].Total)
	}
}

func TestSave_BlockingLockPathLeavesPeerSnapshotUntouched(t *testing.T) {
	tr, path := newTestTracker(t)
	other := newUsageData()
	addOtherWriterAggregate(&other.Aggregate)
	writeUsageData(t, path, other)
	tr.Record(t.Context(), Report{Model: "glm-4.6", Usage: types.UsageMetadata{InputTokens: 10}})
	if err := os.Mkdir(path+".lock", 0700); err != nil {
		t.Fatal(err)
	}
	flushErr := tr.Flush()
	if err := os.Remove(path + ".lock"); err != nil {
		t.Fatal(err)
	}
	if flushErr == nil {
		t.Fatal("unavailable cross-process lock did not block replacement")
	}
	if got := readUsageData(t, path).Aggregate.TotalProject.Total; got != 150 {
		t.Fatalf("unlocked save replaced the peer snapshot: total=%d", got)
	}
	if err := tr.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := readUsageData(t, path).Aggregate.TotalProject.Total; got != 160 {
		t.Fatalf("retry did not merge both contributions: total=%d", got)
	}
}

func TestSave_SessionPruningAcrossWritersKeepsEveryCount(t *testing.T) {
	tr, path := newTestTracker(t)
	record := func(writer *Tracker, session string) {
		ctx := WithShardContext(t.Context(), "coder", "coder", session)
		writer.Record(ctx, Report{Model: "glm-4.6", Usage: types.UsageMetadata{
			InputTokens: 10, OutputTokens: 5, CachedContentTokens: 3, CacheWriteTokens: 2, ThinkingTokens: 1, Partial: true,
		}})
	}
	for i := range maxSessions {
		record(tr, fmt.Sprintf("sess-%04d", i))
	}
	if err := tr.Flush(); err != nil {
		t.Fatal(err)
	}
	peer, err := NewTracker(filepath.Dir(filepath.Dir(path)))
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	record(peer, "peer")
	if err := peer.Flush(); err != nil {
		t.Fatal(err)
	}
	record(tr, "local")
	if err := tr.Flush(); err != nil {
		t.Fatal(err)
	}
	aggregate := readUsageData(t, path).Aggregate
	if len(aggregate.BySession) > maxSessions {
		t.Errorf("merged session rows exceeded the retention cap: %d", len(aggregate.BySession))
	}
	var sum TokenCounts
	for _, row := range aggregate.BySession {
		addTokenCounts(&sum, row)
	}
	project := aggregate.TotalProject
	if project.Total != (maxSessions+2)*15 || math.Abs(project.Cost-sum.Cost) > 1e-9 {
		t.Fatalf("incorrect project or summed cost: project=%+v sum=%+v", project, sum)
	}
	project.Cost, sum.Cost = 0, 0
	if project != sum {
		t.Fatalf("session totals did not reconcile: project=%+v sum=%+v", project, sum)
	}
	if pruned := aggregate.BySession[prunedSessionKey]; pruned.Reasoning == 0 || pruned.PartialReports == 0 {
		t.Fatalf("pruning dropped report details: %+v", pruned)
	}
}

func TestSave_WhenFileIsUnparseable_ShouldStillWriteOwnData(t *testing.T) {
	ws := t.TempDir()
	tr, err := NewTracker(ws)
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	defer tr.Close()

	ctx := WithShardContext(context.Background(), "shard-a", "type-a", "sess-a")
	tr.Record(ctx, Report{Model: "glm-4.6", Provider: "zai", Operation: "chat", Usage: types.UsageMetadata{InputTokens: 10, OutputTokens: 5}})
	if err := tr.Save(); err != nil {
		t.Fatalf("initial Save: %v", err)
	}

	path := filepath.Join(ws, ".nerd", "usage.json")
	const malformed = "garbage { not json"
	if err := os.WriteFile(path, []byte(malformed), 0644); err != nil {
		t.Fatalf("write garbage: %v", err)
	}

	tr.Record(ctx, Report{Model: "glm-4.6", Provider: "zai", Operation: "chat", Usage: types.UsageMetadata{InputTokens: 2, OutputTokens: 3}})
	if err := tr.Save(); err != nil {
		t.Fatalf("Save with garbage should succeed: %v", err)
	}

	final := readUsageData(t, path)
	if final.Aggregate.TotalProject.Total != 20 {
		t.Fatalf("TotalProject.Total=%d, want 20", final.Aggregate.TotalProject.Total)
	}
	if got := final.Aggregate.ByProvider["zai"]; got.Total != 20 {
		t.Fatalf("ByProvider[zai]=%d, want 20", got.Total)
	}
	if backup, err := os.ReadFile(path + ".corrupt"); err != nil || string(backup) != malformed {
		t.Fatalf("recovery discarded the original data: %q, %v", backup, err)
	}
}

func TestSave_CorruptBackupConflictPreservesBothSnapshots(t *testing.T) {
	tr, path := newTestTracker(t)
	const prior = "{previous unparseable snapshot"
	const corrupt = "{current unparseable snapshot"
	if err := os.WriteFile(path+".corrupt", []byte(prior), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(corrupt), 0644); err != nil {
		t.Fatal(err)
	}
	tr.Record(t.Context(), Report{Model: "glm-4.6", Usage: types.UsageMetadata{InputTokens: 10}})
	if err := tr.Flush(); err == nil {
		t.Fatal("recovery replaced a corrupt snapshot without preserving it")
	}
	for suffix, want := range map[string]string{"": corrupt, ".corrupt": prior} {
		if got, err := os.ReadFile(path + suffix); err != nil || string(got) != want {
			t.Fatalf("snapshot %q changed: %q, %v", suffix, got, err)
		}
	}
	if err := os.Remove(path + ".corrupt"); err != nil {
		t.Fatal(err)
	}
	if err := tr.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := readUsageData(t, path).Aggregate.TotalProject.Total; got != 10 {
		t.Fatalf("retry lost or duplicated pending counts: %d", got)
	}
}

func seedFile(t *testing.T, path string) {
	t.Helper()
	seed := newUsageData()
	seedAggregate(&seed.Aggregate)
	writeUsageData(t, path, seed)
}

func TestLoad_ShouldSetBaselineSoASubsequentSaveDoesNotDoubleCount(t *testing.T) {
	ws := t.TempDir()
	nerdDir := filepath.Join(ws, ".nerd")
	if err := os.MkdirAll(nerdDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	path := filepath.Join(nerdDir, "usage.json")
	seedFile(t, path)

	tr, err := NewTracker(ws)
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	defer tr.Close()

	if err := tr.Save(); err != nil {
		t.Fatalf("Save after Load: %v", err)
	}

	final := readUsageData(t, path)
	if final.Aggregate.TotalProject.Total != 150 {
		t.Fatalf("TotalProject.Total=%d, want 150 (shallow would double to 300)", final.Aggregate.TotalProject.Total)
	}
	if got := final.Aggregate.ByProvider["zai"]; got.Total != 150 {
		t.Fatalf("ByProvider[zai]=%d, want 150", got.Total)
	}

	ctx := WithShardContext(context.Background(), "coder-1", "coder", "sess-1")
	tr2, err := NewTracker(ws)
	if err != nil {
		t.Fatalf("second NewTracker: %v", err)
	}
	defer tr2.Close()
	tr2.Record(ctx, Report{Model: "glm-4.6", Provider: "zai", Operation: "chat", Usage: types.UsageMetadata{InputTokens: 10, OutputTokens: 5}})
	if err := tr2.Save(); err != nil {
		t.Fatalf("second save: %v", err)
	}
	final2 := readUsageData(t, path)
	if final2.Aggregate.TotalProject.Total != 165 {
		t.Fatalf("after track, TotalProject.Total=%d, want 165", final2.Aggregate.TotalProject.Total)
	}
}
