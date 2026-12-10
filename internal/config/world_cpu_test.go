package config

import (
	"runtime"
	"testing"
)

func TestWorldWorkerDefaultsRespectRuntimeBudget(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)

	got := DefaultWorldConfig()
	if got.FastWorkers != 1 || got.DeepWorkers != 1 {
		t.Fatalf("one runtime CPU resolved to %d fast and %d deep workers", got.FastWorkers, got.DeepWorkers)
	}
}
