package campaign

import (
	"codenerd/internal/core"
	"codenerd/internal/logging"
	"codenerd/internal/types"
	"context"
	"fmt"
	"strings"
	"time"
)

// Run executes the campaign until completion, pause, or failure.
func (o *Orchestrator) Run(ctx context.Context) error {
	runTimer := logging.StartTimer(logging.CategoryCampaign, "Run")

	o.mu.Lock()
	if o.campaign == nil {
		o.mu.Unlock()
		logging.Get(logging.CategoryCampaign).Error("Run called with no campaign loaded")
		return fmt.Errorf("no campaign loaded")
	}
	if o.isRunning {
		o.mu.Unlock()
		logging.Get(logging.CategoryCampaign).Warn("Campaign already running: %s", o.campaign.ID)
		return fmt.Errorf("campaign already running")
	}
	if _, err := o.acceptanceEnvironmentLocked(); err != nil {
		o.mu.Unlock()
		return err
	}

	// Every threshold a campaign rule decides with must be in the kernel: a
	// rule over a missing one derives nothing, and for a cap that fails open.
	o.publishPolicyParams()
	if missing, err := o.missingPolicyParams(); err != nil || len(missing) > 0 {
		o.mu.Unlock()
		if err != nil {
			return fmt.Errorf("campaign policy check: %w", err)
		}
		return fmt.Errorf("campaign policy incomplete: the kernel holds no config_param for %s", strings.Join(missing, ", "))
	}

	logging.Campaign("=== Starting campaign execution: %s ===", o.campaign.ID)
	logging.Campaign("Campaign: %s (type=%s, phases=%d, tasks=%d)",
		o.campaign.Title, o.campaign.Type, o.campaign.TotalPhases, o.campaign.TotalTasks)

	// Deterministic risk scoring and gate enforcement (once per run). The kernel
	// grades the gate results; this only enforces what it derived, and the
	// returned error carries the whole evaluation so CLI and chat can render it
	// instead of leaving it buried in CategoryCampaign logs.
	if eval, err := o.runRiskPreflight(ctx); err != nil {
		logging.Get(logging.CategoryCampaign).Warn("Risk gate blocked campaign start: %v", err)
		// Terminal state: a refusal that leaves the campaign active with no
		// progress ever published strands every UI on a run that already
		// ended, and persists a runnable-looking campaign that can only be
		// refused again. Record it through the same choke point a mid-run
		// block uses so status, BlockReason, and the snapshot agree.
		reason := err.Error()
		if eval != nil && eval.BlockReason != "" {
			reason = fmt.Sprintf("risk gate %s: %s", eval.BlockedBy, eval.BlockReason)
		}
		o.failCampaign(reason)
		o.emitEvent(EventRiskGateBlocked, "", "", err.Error(), eval)
		o.mu.Unlock()
		return err
	} else if soft := eval.SoftFindings(); len(soft) > 0 {
		// Advisory findings do not stop the campaign, but silence is how they
		// stop mattering. Emit them on the event channel the UIs already read.
		for _, f := range soft {
			o.emitEvent(EventRiskGateAdvisory, "", "",
				fmt.Sprintf("Advisory: %s %s", f.Gate, strings.TrimPrefix(f.Reason, "/")), f)
		}
	}

	// Normalize any dangling in-progress tasks/phases (e.g., after restart)
	if err := o.resetInProgress(); err != nil {
		o.mu.Unlock()
		return fmt.Errorf("campaign restart normalization failed: %w", err)
	}

	// Set up cancellation
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	o.cancelFunc = cancel
	o.isRunning = true
	// Reset pause state at run-start: ensure pauseCh is closed (resumed).
	if o.isPaused {
		if o.pauseCh != nil {
			close(o.pauseCh)
		}
		o.isPaused = false
	} else if o.pauseCh == nil {
		// Defensive: ensure pauseCh exists and is closed (resumed).
		o.pauseCh = make(chan struct{})
		close(o.pauseCh)
	}
	o.updateCampaignStatus(StatusActive)
	pausePath, pausePathErr := pauseRequestPath(o.workspace, o.campaign.ID)
	o.mu.Unlock()

	// Record the repository root before any task runs. The completion sweep
	// compares against this, so a campaign can only ever move files it created
	// itself — never something that was already there.
	o.recordRootBaseline()

	// The owner has to observe a pending stop before dispatching work. The
	// poller alone cannot guarantee it runs before the first scheduler step.
	if pausePathErr != nil {
		cancel()
	} else {
		observePauseRequest(pausePath, cancel)
	}

	// Start heartbeat/autosave loop for long-running durability.
	heartbeatCtx, heartbeatCancel := context.WithCancel(ctx)
	heartbeatDone := make(chan struct{})
	go func() { defer close(heartbeatDone); o.runHeartbeatLoop(heartbeatCtx) }()
	pauseDone := make(chan struct{})
	if ctx.Err() == nil {
		go func() { defer close(pauseDone); watchPauseRequest(heartbeatCtx, pausePath, cancel) }()
	} else {
		close(pauseDone)
	}

	defer func() {
		heartbeatCancel()
		<-heartbeatDone
		<-pauseDone
		o.finalizeCancellation(ctx)
		o.mu.Lock()
		o.isRunning = false
		o.cancelFunc = nil
		o.mu.Unlock()
		runTimer.StopWithInfo()
	}()

	// Main execution loop
	loopCount := 0
	for {
		loopCount++
		logging.CampaignDebug("Execution loop iteration %d", loopCount)

		select {
		case <-ctx.Done():
			logging.Campaign("Campaign execution cancelled: %v", ctx.Err())
			return ctx.Err()
		default:
		}

		// Terminal-failure guard (F-STALL-1): once a phase hard-block marks the
		// campaign failed, stop immediately. Without this the loop falls through
		// to startNextPhase, which spins "no eligible phases" forever because the
		// campaign_blocked derivation is transient and no longer fires after the
		// blocking phase leaves current_phase.
		o.mu.RLock()
		terminalFailed := o.campaign != nil && o.campaign.Status == StatusFailed
		lastErr := o.lastError
		o.mu.RUnlock()
		if terminalFailed {
			logging.Campaign("Campaign in failed state; ending execution loop")
			if lastErr != nil {
				return lastErr
			}
			return fmt.Errorf("campaign failed")
		}

		// Check if paused — block on pauseCh instead of busy-waiting.
		o.mu.RLock()
		paused := o.isPaused
		pauseCh := o.pauseCh
		o.mu.RUnlock()
		if paused {
			logging.CampaignDebug("Campaign paused, waiting on pauseCh...")
			select {
			case <-ctx.Done():
				logging.Campaign("Campaign execution cancelled during pause")
				return ctx.Err()
			case <-pauseCh:
				// Resumed
			}
			continue
		}

		// 1. Query Mangle for current state
		currentPhase := o.getCurrentPhase()
		if currentPhase == nil {
			// Every phase done, as the kernel derives it
			if o.campaignPhasesDone() {
				observePauseRequest(pausePath, cancel)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				// Every phase is done. If the user declared an acceptance
				// command, the phases being done is not the campaign being
				// done: the witness has to pass first.
				switch outcome, err := o.settleAcceptance(ctx); {
				case outcome == acceptanceRemediating:
					continue
				case outcome == acceptanceBlocked:
					if ctx.Err() != nil {
						return ctx.Err()
					}
					reason := o.getCampaignBlockReason()
					if reason == "" {
						reason = "acceptance_error"
					}
					logging.Get(logging.CategoryCampaign).Error("Campaign blocked on acceptance: %s (%v)", reason, err)
					o.mu.Lock()
					o.failCampaign(reason)
					if err != nil {
						o.lastError = fmt.Errorf("campaign blocked: %s: %w", reason, err)
					}
					lastErr := o.lastError
					o.mu.Unlock()
					return lastErr
				}
				observePauseRequest(pausePath, cancel)
				if ctx.Err() != nil {
					return ctx.Err()
				}

				// Sweep scratch the campaign left in the user's repository root.
				//
				// Done here rather than per task on purpose. Blocking the write
				// is the wrong shape: WriteSet is INFERRED by the decomposer
				// from artifact paths and description text, tasks run
				// concurrently, and a wrong block kills legitimate work. Moving
				// files mid-campaign is also wrong, because a later phase may
				// legitimately read what an earlier one produced.
				//
				// At completion both objections are gone. No further task can
				// depend on the file, and moving it into the campaign's own
				// artifacts directory preserves the content while leaving the
				// repository as the user had it.
				o.sweepUndeclaredRootWrites()

				// The sweep may take time. Recheck the control file at the
				// terminal transition instead of waiting for another poll.
				o.mu.Lock()
				observePauseRequest(pausePath, cancel)
				if ctx.Err() != nil {
					o.mu.Unlock()
					return ctx.Err()
				}
				// Persist the terminal candidate before publishing live completion.
				// The owner retains its live task outcomes if storage fails.
				snapshot := *o.campaign
				snapshot.Status = StatusCompleted
				if err := o.persistCampaignSnapshot("campaign completion", &snapshot); err != nil {
					o.mu.Unlock()
					return fmt.Errorf("persist campaign completion: %w", err)
				}
				o.updateCampaignStatus(StatusCompleted)
				o.mu.Unlock()
				logging.Campaign("=== Campaign completed successfully: %s ===", o.campaign.ID)
				logging.Campaign("Final stats: phases=%d/%d, tasks=%d/%d",
					o.campaign.CompletedPhases, o.campaign.TotalPhases,
					o.campaign.CompletedTasks, o.campaign.TotalTasks)

				// Northstar final observation
				if o.northstarObserver != nil {
					summary := fmt.Sprintf("phases=%d/%d, tasks=%d/%d",
						o.campaign.CompletedPhases, o.campaign.TotalPhases,
						o.campaign.CompletedTasks, o.campaign.TotalTasks)
					_ = o.northstarObserver.EndCampaign(ctx, true, summary)
				}

				o.emitEvent(EventCampaignCompleted, "", "", "Campaign completed successfully", nil)
				return nil
			}

			// Check if blocked
			blockReason := o.getCampaignBlockReason()
			if blockReason != "" {
				logging.Get(logging.CategoryCampaign).Error("Campaign blocked: %s", blockReason)
				o.mu.Lock()
				o.failCampaign(blockReason)
				lastErr := o.lastError
				o.mu.Unlock()
				return lastErr
			}

			// No current phase but not complete - start next eligible phase
			logging.CampaignDebug("No current phase, starting next eligible phase")
			if err := o.startNextPhase(ctx); err != nil {
				logging.Get(logging.CategoryCampaign).Warn("Failed to start next phase: %v", err)
				o.lastError = err
				continue
			}
			continue
		}

		logging.CampaignDebug("Current phase: %s (%s)", currentPhase.Name, currentPhase.ID)

		// current_phase also names an eligible phase that nothing has started
		// yet (campaign_phases.mg's second rule). Running it here skipped the
		// phase start -- the northstar admission, the /in_progress fact and
		// the phase clock -- so a phase the observer would refuse ran anyway
		// (campaign-pending-phase-admission #1). A selected phase is started
		// first; the next pass runs it as admitted.
		if currentPhase.Status == PhasePending {
			if err := o.startNextPhase(ctx); err != nil {
				logging.Get(logging.CategoryCampaign).Warn("Failed to start selected phase %s: %v", currentPhase.ID, err)
				o.lastError = err
				if ctx.Err() != nil {
					return ctx.Err()
				}
			}
			continue
		}

		// 2. Page in context for current phase only on transition
		if o.contextPager != nil && currentPhase.ID != o.lastPhaseID {
			o.contextPager.ResetPhaseContext()
			if err := o.contextPager.ActivatePhase(ctx, currentPhase); err != nil {
				logging.Get(logging.CategoryCampaign).Warn("Context activation error: %v", err)
				o.emitEvent(EventContextError, currentPhase.ID, "", err.Error(), nil)
			}
			// Prefetch upcoming tasks for this phase
			var upcoming []Task
			for _, t := range currentPhase.Tasks {
				if t.Status == TaskPending {
					upcoming = append(upcoming, t)
				}
			}
			// How many tasks to prefetch is the policy's: it shrinks to nothing as
			// the pager's budget fills (campaign_prefetch_limit).
			if limit := o.prefetchLimit(); limit > 0 {
				_ = o.contextPager.PrefetchNextTasks(ctx, upcoming, limit)
			}
			o.lastPhaseID = currentPhase.ID
		}

		// 3. Execute the phase with parallelism + rolling checkpoints
		if err := o.runPhase(ctx, currentPhase); err != nil {
			o.lastError = err
			if ctx.Err() != nil {
				logging.Get(logging.CategoryCampaign).Info("Phase execution canceled: %v", err)
				return err
			}
			logging.Get(logging.CategoryCampaign).Error("Phase execution error: %v", err)
		}
	}
}

// finalizeCancellation persists a paused status when cancellation terminates
// execution before a terminal state is reached. It is idempotent and never
// overwrites completed or failed campaigns. It ensures the in-memory status
// and the on-disk campaign.json converge, fixing the timeout case where
// context expiration inside runPhase returned before the top-loop ctx.Done
// branch could persist the pause. It no-ops unless ctx.Err is non-nil so
// ordinary non-context errors and successful completions are not overwritten.
func (o *Orchestrator) finalizeCancellation(ctx context.Context) {
	if ctx.Err() == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.campaign == nil {
		return
	}
	if o.campaign.Status == StatusCompleted || o.campaign.Status == StatusFailed {
		return
	}
	if o.campaign.Status != StatusPaused {
		o.updateCampaignStatus(StatusPaused)
	}
	o.persistCampaign("pause")
}

// runHeartbeatLoop periodically emits progress, updates kernel heartbeat facts,
// and persists the campaign even when tasks are idle or blocked.
func (o *Orchestrator) runHeartbeatLoop(ctx context.Context) {
	heartbeatTicker := time.NewTicker(o.policy.HeartbeatEvery)
	autosaveTicker := time.NewTicker(o.policy.AutosaveEvery)
	defer heartbeatTicker.Stop()
	defer autosaveTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeatTicker.C:
			o.emitProgress()
			o.mu.RLock()
			campaignID := ""
			if o.campaign != nil {
				campaignID = o.campaign.ID
			}
			o.mu.RUnlock()
			if campaignID != "" && o.kernel != nil {
				// A dropped commit discards the WHOLE buffered batch, and this
				// batch is the retract-plus-assert that refreshes
				// campaign_heartbeat. Losing it silently leaves the kernel with
				// a stale timestamp — or, if the retract had already applied,
				// none at all — and the health rules read that as a campaign
				// that stopped breathing. The next tick retries, so this is a
				// Warn rather than a hard failure, but it must be sayable.
				if kt, ok := o.kernel.(types.KernelTransactor); ok {
					tx := kt.Transaction()
					tx.RetractFact(core.Fact{
						Predicate: "campaign_heartbeat",
						Args:      []any{campaignID},
					})
					tx.Assert(core.Fact{
						Predicate: "campaign_heartbeat",
						Args:      []any{campaignID, time.Now().Unix()},
					})
					if err := tx.Commit(); err != nil {
						logging.CampaignWarn("Heartbeat for campaign %s was not committed to the kernel (retrying next tick): %v",
							campaignID, err)
					}
				} else {
					_ = o.kernel.RetractFact(core.Fact{
						Predicate: "campaign_heartbeat",
						Args:      []any{campaignID},
					})
					if err := o.kernel.Assert(core.Fact{
						Predicate: "campaign_heartbeat",
						Args:      []any{campaignID, time.Now().Unix()},
					}); err != nil {
						logging.CampaignWarn("Heartbeat for campaign %s was not asserted (retrying next tick): %v",
							campaignID, err)
					}
				}
			}
		case <-autosaveTicker.C:
			o.mu.Lock()
			if o.campaign != nil {
				o.persistCampaign("autosave")
			}
			o.mu.Unlock()
		}
	}
}
