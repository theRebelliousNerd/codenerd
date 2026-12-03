package problemlog

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func obstructLedgerParent(t *testing.T, path string) func() {
	t.Helper()
	dir := filepath.Dir(path)
	saved := dir + "-saved"
	if err := os.Rename(dir, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(saved, dir); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRepairLedger_FailedPublicationDoesNotChangeMemory(t *testing.T) {
	l, path := newLedger(t)
	now := time.Unix(120, 0)
	if err := l.Begin([]string{"control"}, LaneRepair, "job", nil, now); err != nil {
		t.Fatal(err)
	}
	if err := l.Fixing("job", now); err != nil {
		t.Fatal(err)
	}

	restore := obstructLedgerParent(t, path)
	if err := l.Begin([]string{"unpublished"}, LaneRepair, "other", nil, now); err == nil {
		t.Error("Begin succeeded against unavailable storage")
	}
	if n, err := l.Installed("fixture", now); err == nil || n != 0 {
		t.Errorf("Installed = %d, %v, want zero and error", n, err)
	}
	if err := l.OpenFixWindow("job", now); err == nil {
		t.Error("OpenFixWindow succeeded against unavailable storage")
	}
	restore()

	if a, _ := l.Get("control"); a.Status != RepairBeingFixed || a.Phase != PhaseFixing || a.Tries != 1 || a.Build != "" {
		t.Errorf("attempt after unpublished installation = %+v", a)
	}
	if _, exists := l.Get("unpublished"); exists || len(l.Facts()) != 1 || len(l.WindowFacts(now)) != 0 {
		t.Errorf("unpublished state escaped: attempts=%+v windows=%+v", l.Attempts(), l.FixWindows())
	}
	if n, err := l.Installed("fixture", now); err != nil || n != 1 {
		t.Errorf("explicit installation retry = %d, %v", n, err)
	}
	reopened, err := LoadRepairLedger(path, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := reopened.Get("control"); a.Status != RepairVerifying || a.Tries != 1 || a.Build != "fixture" {
		t.Errorf("adopted attempt = %+v", a)
	}
	if got := reopened.Attempts(); len(got) != 1 {
		t.Errorf("published attempts = %+v, want control only", got)
	}
}

func TestRepairLedger_StaleRequestsRefreshWithoutRestartAdoption(t *testing.T) {
	first, path := newLedger(t)
	now := time.Unix(120, 0)
	second, err := LoadRepairLedger(path, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Begin([]string{"control"}, LaneRepair, "job", nil, now); err != nil {
		t.Fatal(err)
	}
	if err := first.Fixing("job", now); err != nil {
		t.Fatal(err)
	}
	if n, err := first.Installed("fixture", now); err != nil || n != 1 {
		t.Fatalf("install fixture = %d, %v", n, err)
	}

	if err := second.Begin([]string{"conflicting"}, LaneRepair, "other", nil, now); !errors.Is(err, ErrRepairLedgerStale) {
		t.Errorf("stale Begin = %v, want ErrRepairLedgerStale", err)
	}
	if a, _ := second.Get("control"); a.Status != RepairPendingRestart || a.Build != "fixture" {
		t.Errorf("refresh = %+v, want cached pending restart", a)
	}
	if err := second.Begin([]string{"next"}, LaneRepair, "next-job", nil, now); err != nil {
		t.Fatalf("subsequent Begin from refreshed handle: %v", err)
	}
	reopened, err := LoadRepairLedger(path, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := reopened.Get("control"); a.Status != RepairVerifying || a.Tries != 1 {
		t.Errorf("restart adoption = %+v", a)
	}
	if _, ok := reopened.Get("conflicting"); ok || len(reopened.Attempts()) != 2 {
		t.Errorf("attempts = %+v, want durable control and subsequent explicit request only", reopened.Attempts())
	}
}

func TestRepairLedger_ConcurrentInstancesCannotOverwriteTheWinner(t *testing.T) {
	first, path := newLedger(t)
	now := time.Unix(120, 0)
	if err := first.Begin([]string{"common"}, LaneRepair, "common-job", nil, now); err != nil {
		t.Fatal(err)
	}
	second, err := LoadRepairLedger(path, now)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, l := range []*RepairLedger{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			target := []string{"first", "second"}[i]
			errs[i] = l.Begin([]string{target}, LaneRepair, target+"-job", nil, now)
		}()
	}
	close(start)
	wg.Wait()

	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("concurrent requests = %v, want one conflict", errs)
	}
	loser, winner := first, "second"
	if conflict := errors.Join(errs...); !errors.Is(conflict, ErrRepairLedgerStale) {
		t.Errorf("loser returned %v, want ErrRepairLedgerStale", conflict)
	}
	if errs[1] != nil {
		loser, winner = second, "first"
	}
	if _, ok := loser.Get(winner); !ok {
		t.Errorf("losing instance did not refresh the committed %s attempt", winner)
	}
	reopened, err := LoadRepairLedger(path, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.Get(winner); !ok || len(reopened.Attempts()) != 2 {
		t.Errorf("reopened attempts = %+v, want common and winner", reopened.Attempts())
	}
}

func TestRepairLedger_UnwritablePublicationLeavesTheLastVersion(t *testing.T) {
	l, path := newLedger(t)
	now := time.Unix(120, 0)
	if err := l.Begin([]string{"control"}, LaneRepair, "job", nil, now); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	restore := denyLedgerDirectoryCreate(t, dir)
	probe, err := os.CreateTemp(dir, "permission-control-*")
	if err == nil {
		probe.Close()
		os.Remove(probe.Name())
		if runtime.GOOS == "windows" {
			t.Fatal("Windows fixture ACL did not deny file creation")
		}
		t.Skip("fixture process can still create files in the directory")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("permission control = %v, want permission denial", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("native temporary-file creation denied: %v", err)
	if n, err := l.EndJob("job", RepairFailed, "fixture", now); !errors.Is(err, os.ErrPermission) ||
		n != 0 || !strings.Contains(err.Error(), "create temp file beside ") {
		t.Fatalf("unwritable EndJob = %d, %v, want zero and permission denial at staging create", n, err)
	} else {
		t.Logf("ledger staging creation denied: %v", err)
	}
	if a, _ := l.Get("control"); a.Status != RepairBeingFixed || a.Failures != 0 {
		t.Errorf("uncommitted failure visible: %+v", a)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("durable bytes changed after failed publication: %v", err)
	}
	if _, err := LoadRepairLedger(path, now); err != nil {
		t.Errorf("read-only load without startup work failed: %v", err)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if n, err := l.EndJob("job", RepairFailed, "fixture", now); err != nil || n != 1 {
		t.Fatalf("repeat after restoring write access = %d, %v", n, err)
	}
	reopened, err := LoadRepairLedger(path, now)
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := reopened.Get("control"); a.Status != RepairFailed || a.Failures != 1 {
		t.Errorf("reopened attempt after restoring writes = %+v, want one committed failure", a)
	}
	t.Log("explicit retry after restoring directory access committed exactly one failure")
}

func TestRepairLedger_BadDiskStateDoesNotReplaceCommittedMemory(t *testing.T) {
	l, path := newLedger(t)
	now := time.Unix(120, 0)
	if err := l.Begin([]string{"control"}, LaneRepair, "job", nil, now); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := l.Fixing("job", now); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing ledger mutation = %v, want ErrNotExist", err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.Fixing("job", now); err == nil {
		t.Error("corrupt ledger accepted a mutation")
	}
	if a, _ := l.Get("control"); a.Phase != PhaseDiagnosing {
		t.Errorf("disk failure changed cached attempt: %+v", a)
	}
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.Fixing("job", now); err != nil {
		t.Fatalf("restored original snapshot: %v", err)
	}
}
