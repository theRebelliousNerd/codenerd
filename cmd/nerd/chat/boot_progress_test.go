package chat

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	nerdsystem "codenerd/internal/system"
	"codenerd/internal/world"
)

func TestBootProgressSeparatesStartupAndFileCounts(t *testing.T) {
	m := NewTestModel(WithBooting(true), WithSize(100, 32))
	m.bootProgress = new(atomic.Pointer[nerdsystem.BootProgress])
	m.setBootProgress(nerdsystem.BootProgress{
		Stage: "workspace indexing", Completed: 12, Total: 16,
		Work: world.ScanProgress{Phase: "Indexing planned files", Completed: 41, Total: 100},
	})

	for range 2 {
		rendered := m.renderBootScreen()
		for _, expected := range []string{"Indexing planned files", "75% (12/16 startup steps)", "41% (41/100 planned files)"} {
			if !strings.Contains(rendered, expected) {
				t.Errorf("boot screen is missing %q", expected)
			}
		}
	}
}

func TestBootProgressCompletesOnlyAfterSuccessfulStartupScan(t *testing.T) {
	for _, err := range []error{nil, errors.New("test scan failure")} {
		m := NewTestModel(WithBooting(true), WithSize(100, 32))
		m.bootStage = BootStageScanning
		m.bootProgress = new(atomic.Pointer[nerdsystem.BootProgress])
		m.setBootProgress(nerdsystem.BootProgress{Completed: 15, Total: 16})

		got, _, _ := m.handleScanCompleteMsg(scanCompleteMsg{err: err})
		want := 16
		if err != nil {
			want = 15
		}
		if actual := got.currentBootProgress().Completed; actual != want {
			t.Errorf("startup scan error %v: completion = %d, want %d", err, actual, want)
		}
	}
}
