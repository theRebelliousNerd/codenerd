package shards

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"codenerd/internal/types"
)

type stubLimits struct {
	slots int
}

func (s stubLimits) CheckShardLimit(activeCount int) error { return nil }
func (s stubLimits) CheckMemory() error                    { return nil }
func (s stubLimits) GetAvailableShardSlots(activeCount int) int {
	return s.slots
}

func TestSpawnQueueStartStop(t *testing.T) {
	cfg := SpawnQueueConfig{
		WorkerCount:  1,
		DrainTimeout: 50 * time.Millisecond,
	}
	sq := NewSpawnQueue(nil, nil, cfg)
	if sq.IsRunning() {
		t.Fatalf("expected queue to be stopped initially")
	}
	if err := sq.Start(); err != nil {
		t.Fatalf("start failed: %v", err)
	}
	if !sq.IsRunning() {
		t.Fatalf("expected queue to be running")
	}
	if err := sq.Stop(); err != nil {
		t.Fatalf("stop failed: %v", err)
	}
	if sq.IsRunning() {
		t.Fatalf("expected queue to be stopped")
	}
}

func TestSpawnQueueSubmitWhenStopped(t *testing.T) {
	sq := NewSpawnQueue(nil, nil, SpawnQueueConfig{})
	_, err := sq.Submit(context.Background(), "coder", "task", nil, types.PriorityNormal, time.Time{}, false)
	if !errors.Is(err, ErrQueueStopped) {
		t.Fatalf("expected ErrQueueStopped, got %v", err)
	}
}

func TestSpawnQueueCanAccept(t *testing.T) {
	cfg := SpawnQueueConfig{
		MaxQueueSize:        2,
		MaxQueuePerPriority: 2,
		HighWaterMark:       0.5,
	}
	sq := NewSpawnQueue(nil, nil, cfg)

	sq.queues[types.PriorityNormal] <- &spawnRequestWrapper{ID: "a"}
	sq.queues[types.PriorityHigh] <- &spawnRequestWrapper{ID: "b"}

	ok, reason := sq.CanAccept(types.PriorityNormal)
	if ok || !strings.Contains(reason, "total queue capacity") {
		t.Fatalf("expected queue full rejection, got ok=%v reason=%q", ok, reason)
	}
}

func TestSpawnQueueBackpressureHighWaterMark(t *testing.T) {
	cfg := SpawnQueueConfig{
		MaxQueueSize:        4,
		MaxQueuePerPriority: 4,
		HighWaterMark:       0.5,
	}
	sq := NewSpawnQueue(nil, stubLimits{slots: 0}, cfg)

	for range 3 {
		sq.queues[types.PriorityNormal] <- &spawnRequestWrapper{ID: "req"}
	}

	status := sq.GetBackpressureStatus()
	if status.Accepting {
		t.Fatalf("expected backpressure to reject when slots are zero at high water mark")
	}
	if !strings.Contains(status.Reason, "no slots available") {
		t.Fatalf("expected backpressure reason, got %q", status.Reason)
	}
}

type delayedSpawnDeadline struct {
	context.Context
	entered chan struct{}
	release chan struct{}
}

func (ctx delayedSpawnDeadline) Deadline() (time.Time, bool) {
	close(ctx.entered)
	<-ctx.release
	return time.Time{}, false
}

func TestSpawnQueueSubmitRacingStopCannotLeaveOrphan(t *testing.T) {
	queue := NewSpawnQueue(nil, nil, SpawnQueueConfig{WorkerCount: 1})
	if err := queue.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := queue.Stop(); err != nil {
			t.Error(err)
		}
	})
	ctx := delayedSpawnDeadline{Context: t.Context(), entered: make(chan struct{}), release: make(chan struct{})}
	type admission struct {
		result <-chan SpawnResult
		err    error
	}
	submitted := make(chan admission, 1)
	go func() {
		ch, err := queue.Submit(ctx, "coder", "task", nil, types.PriorityNormal, time.Time{}, false)
		submitted <- admission{ch, err}
	}()
	select {
	case <-ctx.entered:
	case <-time.After(5 * time.Second):
		close(ctx.release)
		t.Fatal("submission never reached deadline preparation")
	}
	stopErr := queue.Stop()
	close(ctx.release)
	if stopErr != nil {
		t.Fatal(stopErr)
	}
	select {
	case got := <-submitted:
		if !errors.Is(got.err, ErrQueueStopped) || got.result != nil || queue.GetQueueDepth() != 0 {
			t.Fatalf("stopped queue admitted unserviceable request: channel=%v error=%v depth=%d",
				got.result, got.err, queue.GetQueueDepth())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("submission did not return after shutdown")
	}
}
