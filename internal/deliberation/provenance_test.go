package deliberation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

func TestConcurrentDeliberationsKeepTheirPolicyProofs(t *testing.T) {
	for _, test := range []struct {
		name    string
		cortex  bool
		enabled bool
		exit    string
	}{
		{name: "real_first_completes", exit: "success"},
		{name: "real_first_is_canceled", exit: "cancel"},
		{name: "cortex_first_role_fails", cortex: true, exit: "error"},
		{name: "cortex_operator_enabled", cortex: true, enabled: true, exit: "success"},
	} {
		t.Run(test.name, func(t *testing.T) {
			type inspectionKernel interface {
				types.Kernel
				EnableProvenance()
				IsProvenanceEnabled() bool
				ExplainEnvelope(string, core.ExplainOptions) (*core.ExplanationEnvelope, error)
			}
			var kernel inspectionKernel
			if test.cortex {
				cortex := core.NewCortexKernel("cortex")
				for _, domain := range []string{"cortex", "other"} {
					shard, err := core.NewKernelShard(core.KernelShardConfig{Domain: domain})
					require.NoError(t, err)
					require.NoError(t, cortex.RegisterShard(shard))
				}
				kernel = cortex
			} else {
				real, err := core.NewRealKernel()
				require.NoError(t, err)
				kernel = real
			}
			if test.enabled {
				kernel.EnableProvenance()
			}
			require.Equal(t, test.enabled, kernel.IsProvenanceEnabled())

			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			var workers sync.WaitGroup
			t.Cleanup(func() {
				cancel()
				workers.Wait()
			})
			firstCtx, cancelFirst := context.WithCancel(ctx)
			defer cancelFirst()
			firstEntered, secondEntered := make(chan struct{}), make(chan struct{})
			releaseFirst, releaseSecond := make(chan struct{}), make(chan struct{})
			roleFailure := errors.New("first proposer unavailable")
			round := validRound()
			workspace := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(workspace, "contract.txt"), []byte("fixture contract"), 0600))
			round.Proposal.Candidates[0].Evidence = []string{"contract.txt"}
			newService := func(entered, release chan struct{}, proposerErr error) *Service {
				return &Service{
					Workspace: workspace, Session: "shared", Kernel: kernel,
					RunShard: func(ctx context.Context, role string, frame Frame) (string, error) {
						var reply any = round.Challenge
						if role == Proposer {
							if frame.Phase != "divergent" {
								return "", errors.New("expected selected candidate in the first round")
							}
							close(entered)
							select {
							case <-ctx.Done():
								return "", ctx.Err()
							case <-release:
							}
							if proposerErr != nil {
								return "", proposerErr
							}
							reply = round.Proposal
						}
						b, err := json.Marshal(reply)
						return string(b), err
					},
				}
			}
			type result struct {
				out Outcome
				err error
			}
			start := func(ctx context.Context, s *Service, id string) <-chan result {
				done := make(chan result, 1)
				workers.Go(func() {
					out, err := s.Run(ctx, &Thread{ID: id, Request: "Review " + id, Mode: "propose", DesignOnly: true})
					done <- result{out, err}
				})
				return done
			}
			awaitEntry := func(entered <-chan struct{}, done <-chan result) {
				t.Helper()
				select {
				case <-entered:
				case premature := <-done:
					t.Fatalf("request exited before its proposer: %v", premature.err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			awaitResult := func(done <-chan result) result {
				t.Helper()
				select {
				case got := <-done:
					return got
				case <-ctx.Done():
					t.Fatal(ctx.Err())
					return result{}
				}
			}
			checkProof := func(s *Service, got result, id string) {
				t.Helper()
				require.NoError(t, got.err)
				require.Equal(t, "proceed", got.out.Action)
				require.Equal(t, "a", got.out.Candidate.ID)
				require.Contains(t, got.out.Note(), "Policy proof:")
				saved, err := s.Load(id)
				require.NoError(t, err)
				require.Equal(t, "ready", saved.Status)
				require.Len(t, saved.Rounds, 1)
				var proof struct {
					Goal, ProgramDigest string
					Generation          uint64
					Recorded            bool
					Proofs              []json.RawMessage
				}
				require.NoError(t, json.Unmarshal(saved.Rounds[0].Proof, &proof))
				require.Equal(t, `deliberation_disposition("`+id+`",1,/proceed,"a")`, proof.Goal)
				require.True(t, proof.Recorded)
				require.NotEmpty(t, proof.ProgramDigest)
				require.Positive(t, proof.Generation)
				require.NotEmpty(t, proof.Proofs)
			}

			var proposerErr error
			if test.exit == "error" {
				proposerErr = roleFailure
			}
			firstService := newService(firstEntered, releaseFirst, proposerErr)
			secondService := newService(secondEntered, releaseSecond, nil)
			first := start(firstCtx, firstService, "first")
			awaitEntry(firstEntered, first)
			second := start(ctx, secondService, "second")
			awaitEntry(secondEntered, second)

			if test.exit == "cancel" {
				cancelFirst()
			} else {
				close(releaseFirst)
			}
			firstResult := awaitResult(first)
			switch test.exit {
			case "success":
				checkProof(firstService, firstResult, "first")
			case "cancel", "error":
				want := proposerErr
				if test.exit == "cancel" {
					want = context.Canceled
				}
				require.ErrorIs(t, firstResult.err, want)
				saved, err := firstService.Load("first")
				require.NoError(t, err)
				require.Equal(t, "failed", saved.Status)
				require.Empty(t, saved.Rounds)
			}

			close(releaseSecond)
			checkProof(secondService, awaitResult(second), "second")
			require.Equal(t, test.enabled, kernel.IsProvenanceEnabled())
			for _, pred := range []string{"deliberation_mode", "deliberation_decision", "deliberation_disposition"} {
				rows, err := kernel.Query(pred)
				require.NoError(t, err)
				require.Empty(t, rows)
			}
			_, err := kernel.ExplainEnvelope(`deliberation_mode("second",/propose)`, core.ExplainOptions{})
			if test.enabled {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, core.ErrProvenanceDisabled)
			}
		})
	}
}
