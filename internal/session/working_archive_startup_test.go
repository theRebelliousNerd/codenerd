package session

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"codenerd/internal/perception"
	"codenerd/internal/types"

	"github.com/mattn/go-sqlite3"
)

func newWorkingArchiveExecutor(root string, client *MockLLMClient) *Executor {
	e := NewExecutor(&MockKernel{}, &MockVirtualStore{}, client, &MockJITCompiler{}, &MockConfigFactory{}, &MockTransducer{})
	cfg := DefaultExecutorConfig()
	cfg.WorkspaceRoot = root
	e.SetConfig(cfg)
	e.SetSessionID("archive-session")
	e.workingScope = "shared-test-scope"
	return e
}

func TestExecutor_IndependentTurnsOpenTheSameWorkingArchive(t *testing.T) {
	root := t.TempDir()
	first := newWorkingArchiveExecutor(root, &MockLLMClient{})
	second := newWorkingArchiveExecutor(root, &MockLLMClient{})
	var turns sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, 10)
	for i := range 10 {
		e := first
		if i%2 == 1 {
			e = second
		}
		turns.Go(func() {
			<-start
			_, err := e.ProcessWithIntent(t.Context(), fmt.Sprintf("Explain observation %d", i), &perception.Intent{Verb: "/explain", Category: "/query"})
			errs <- err
		})
	}
	close(start)
	turns.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	for _, e := range []*Executor{first, second} {
		if got := len(e.GetHistory()); got != 10 {
			t.Errorf("independent executor recorded %d history items, want five complete pairs", got)
		}
	}
	archives, err := filepath.Glob(filepath.Join(root, ".nerd", "context", "*.db"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("want one SQLite archive shared by both executors, got %v, %v", archives, err)
	}
}

func TestExecutor_SeparatesWorkingArchiveAndProviderFailures(t *testing.T) {
	providerErr := errors.New("provider response failed")
	for _, brokenArchive := range []bool{true, false} {
		name := "provider"
		if brokenArchive {
			name = "working archive"
		}
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			client := &MockLLMClient{
				CompleteWithToolsFunc: func(context.Context, string, string, []types.ToolDefinition) (*types.LLMToolResponse, error) {
					calls.Add(1)
					return nil, providerErr
				},
				CompleteWithSystemFunc: func(context.Context, string, string) (string, error) {
					calls.Add(1)
					return "", providerErr
				},
			}
			root := t.TempDir()
			e := newWorkingArchiveExecutor(root, client)
			intent := perception.Intent{Verb: "/explain", Category: "/query"}
			if brokenArchive {
				cc, _ := e.turnCompilationContext(t.Context(), intent)
				scope := strings.Join([]string{e.sessionID, cc.ShardID, e.workingScope}, "/")
				archive := fmt.Sprintf("%x.db", sha256.Sum256([]byte(scope)))
				if err := os.MkdirAll(filepath.Join(root, ".nerd", "context", archive), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			_, err := e.ProcessWithIntent(t.Context(), "Explain what happened", &intent)
			if brokenArchive {
				var sqlErr sqlite3.Error
				if !errors.Is(err, errWorkingContextSetup) || !errors.As(err, &sqlErr) || sqlErr.Code != sqlite3.ErrCantOpen {
					t.Fatalf("want a working context setup error retaining SQLITE_CANTOPEN, got %v", err)
				}
				if calls.Load() != 0 || strings.Contains(err.Error(), "LLM generation failed") {
					t.Fatalf("archive setup failure reached the model or its error label: calls=%d err=%v", calls.Load(), err)
				}
			} else if !errors.Is(err, providerErr) || calls.Load() == 0 || !strings.Contains(err.Error(), "LLM generation failed") {
				t.Fatalf("want the original error labeled as a provider failure: calls=%d err=%v", calls.Load(), err)
			}
			if got := len(e.GetHistory()); got != 0 {
				t.Fatalf("failed turn recorded %d history items, want none", got)
			}
		})
	}
}
