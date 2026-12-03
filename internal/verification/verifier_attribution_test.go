package verification

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"codenerd/internal/observation"
	"codenerd/internal/session"
	"codenerd/internal/types"
)

type attributionExecutor struct {
	stubTaskExecutor
	retrying chan struct{}
	resume   chan struct{}
}

func (e *attributionExecutor) ExecuteObservedWithContext(ctx context.Context, req session.TaskRequest, _ *types.SessionContext, _ types.SpawnPriority) (observation.Return, error) {
	if !strings.HasPrefix(req.Task, "repair greeting\n") {
		return observation.Return{Output: req.Task, Outcome: "/unverified", Missing: []string{"/tests_not_written"}}, nil
	}

	close(e.retrying)
	select {
	case <-e.resume:
		return observation.Return{Output: "greeting ready", Outcome: "/done", Workspace: e.workspace}, nil
	case <-ctx.Done():
		return observation.Return{}, ctx.Err()
	}
}

func TestVerifyWithRetry_PersistsEachAttemptsDelegationIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db := newFailClosedTestStore(t)
	client, _ := judgeClient(judgeSays)
	v := newDelegationVerifier(t, client, db, &stubTaskExecutor{})
	exec := &attributionExecutor{retrying: make(chan struct{}), resume: make(chan struct{})}
	exec.workspace = t.TempDir()
	v.SetTaskExecutor(exec)

	first := delegation("repair greeting", 2)
	second := delegation("repair farewell", 1)
	first.SessionID, first.TurnNumber = "morning", 17
	firstErr := make(chan error, 1)
	go func() {
		output, result, err := v.VerifyWithRetry(ctx, first)
		if err == nil && (output != "greeting ready" || result == nil || !result.Accepted || result.Judgment == nil || result.Judgment.Confidence != 0.95) {
			err = errors.New("first delegation did not return the expected worker output and judge pass")
		}
		firstErr <- err
	}()

	select {
	case <-exec.retrying:
	case err := <-firstErr:
		t.Fatalf("first delegation finished before retry: %v", err)
	case <-ctx.Done():
		t.Fatal("first delegation never reached retry")
	}

	second.SessionID, second.TurnNumber = "evening", 23
	_, result, err := v.VerifyWithRetry(ctx, second)
	close(exec.resume)
	if firstErr := <-firstErr; firstErr != nil {
		t.Fatalf("first delegation: %v", firstErr)
	}
	if !errors.Is(err, ErrMaxRetriesExceeded) || result == nil || result.Accepted {
		t.Fatalf("second delegation = %+v, %v, want exhausted failure", result, err)
	}

	a := storedVerifications(t, db, "morning")
	b := storedVerifications(t, db, "evening")
	if len(a) != 2 || len(b) != 1 {
		t.Fatalf("history rows: morning=%+v evening=%+v, want two morning attempts and one evening attempt", a, b)
	}
	if a[0].AttemptNumber == a[1].AttemptNumber {
		t.Fatalf("morning history repeated attempt %d", a[0].AttemptNumber)
	}
	for _, rec := range a {
		if rec.SessionID != "morning" || rec.Task != first.Task || rec.TurnNumber != 17 || rec.AttemptNumber < 0 || rec.AttemptNumber > 1 ||
			rec.Success != (rec.AttemptNumber == 1) {
			t.Errorf("morning record = %+v, want first delegation and accepted retry", rec)
		}
	}
	if rec := b[0]; rec.SessionID != "evening" || rec.Task != second.Task || rec.TurnNumber != 23 || rec.AttemptNumber != 0 || rec.Success {
		t.Errorf("evening record = %+v, want second delegation's failed attempt", rec)
	}
}
