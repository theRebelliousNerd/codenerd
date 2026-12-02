package campaign

import (
	"codenerd/internal/sessionlog"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"codenerd/internal/build"
	"codenerd/internal/core"
	"codenerd/internal/evidence"
	"codenerd/internal/gates"
	"codenerd/internal/logging"
	"codenerd/internal/observation"
	"codenerd/internal/session"
	"codenerd/internal/tactile"
	"codenerd/internal/testoutput"
	"codenerd/internal/tools"
	"codenerd/internal/types"
	internaltypes "codenerd/internal/types"
	"crypto/sha256"
)

// spawnTask is the unified entry point for task execution.
func (o *Orchestrator) spawnTask(ctx context.Context, task *Task, intent, input string) (string, error) {
	o.mu.RLock()
	te := o.taskExecutor
	var mission *MissionReceipt
	phase := ""
	if o.campaign != nil {
		phase = o.campaign.PromptPhase
		mission = o.campaign.Mission
	}
	_, contractErr := o.acceptanceEnvironmentLocked()
	o.mu.RUnlock()
	if contractErr != nil {
		return "", contractErr
	}
	if te == nil {
		return "", fmt.Errorf("taskExecutor not initialized")
	}
	observed, ok := te.(session.ObservedTaskExecutor)
	if !ok {
		return "", fmt.Errorf("task executor %T returns no observed result; a campaign reads each task's verdict", te)
	}
	if mission != nil {
		// Carry the admitted design through every refinement and remediation.
		body, err := json.Marshal(mission)
		if err != nil {
			return "", err
		}
		input += "\n\nMission receipt:\n" + string(body)
	}
	logging.CampaignDebug("spawnTask: using TaskExecutor for intent=%s", intent)
	req := session.TaskRequest{
		IntentVerb: intent,
		Task:       o.withPreviousAttempt(task, input),
	}
	if task != nil {
		ctx = session.WithWriteGuard(ctx, o.writeGuard(task))
		// The input is the brief plus the evidence the task is handed; memory
		// is recalled by the brief.
		ctx = session.WithRecallQuery(ctx, task.Description)
		// The campaign's acceptance command rides the turn's context to the
		// run_check tool, so the turn can run the judge the campaign will
		// run after it instead of paying a whole acceptance round per try.
		check, ok, err := o.campaignCheck(task)
		if err != nil {
			return "", err
		}
		if ok {
			ctx = tools.WithCampaignCheck(ctx, check)
		}
		// The shard agents the task's file needs (orchestrator_experts.go):
		// the turn aims at the task's primary file, so the executor derives
		// them, carries their knowledge and runs their consultations; the
		// campaign records the same selection.
		if targets := o.taskTargets(task); len(targets) > 0 {
			req.Target = targets[0]
			o.recordTaskExperts(task, intent, req.Target)
		}
	}
	// PromptPhase selects the JIT instruction atom for this campaign's
	// turns (recurse fix vs improve). Empty on every other campaign, and
	// withPromptPhase then leaves the context alone.
	ctx = withPromptPhase(ctx, phase)
	// A turn that does not end /done goes out again inside the attempt, with
	// what it left missing, until it is verified, names an obstacle, or makes
	// no progress (session.RunUntilVerified, policy/task_verdict.mg). Failing
	// the attempt at the first /unverified turn threw its work away -- the
	// attempt's writes are undone with the snapshot -- and the next attempt
	// started over from the failure text.
	ret, err := session.RunUntilVerified(ctx, o.kernel, func(ctx context.Context, req session.TaskRequest) (observation.Return, error) {
		return observed.ExecuteObserved(ctx, req)
	}, req)
	o.recordAttemptWrites(task, ret.Writes)
	var notVerified *session.NotVerifiedError
	if errors.As(err, &notVerified) {
		return ret.Output, turnNotDoneError(intent, ret, notVerified)
	}
	if err != nil {
		// A turn that errored may still have been judged; its verdict is
		// part of why the attempt failed.
		return ret.Output, withSignals(err, returnSignals(ret)...)
	}
	if task != nil {
		// These identities came from the executor, never the model's prose.
		task.observedAlignmentPaths = append(task.observedAlignmentPaths, ret.Changed...)
		for _, w := range ret.Writes {
			task.observedAlignmentPaths = append(task.observedAlignmentPaths, w.Path)
		}
	}
	return ret.Output, nil
}

// campaignCheck returns the acceptance command the task's turn may run
// itself through the run_check tool, when the campaign declares one. The
// guard is the same one settleAcceptance uses: no declared command, no check
// on the context, and the tool fails closed.
func (o *Orchestrator) campaignCheck(task *Task) (tools.CampaignCheck, bool, error) {
	if task == nil {
		return tools.CampaignCheck{}, false, nil
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	env, err := o.acceptanceEnvironmentLocked()
	if err != nil {
		return tools.CampaignCheck{}, false, err
	}
	if o.campaign == nil || o.campaign.Acceptance == nil || len(o.campaign.Acceptance.Command) == 0 {
		return tools.CampaignCheck{}, false, nil
	}
	workspace := o.workspace
	gateID := o.campaign.Acceptance.GateID
	gateKind := o.campaign.Acceptance.GateKind
	findingID := o.campaign.Acceptance.FindingID
	nodePaths := append([]string(nil), o.campaign.Acceptance.NodePaths...)
	okExits := append([]int(nil), o.campaign.Acceptance.OKExitCodes...)
	argv := append([]string(nil), o.campaign.Acceptance.Command...)
	return tools.CampaignCheck{
		Environment: env,
		Workspace:   workspace,
		GateID:      gateID,
		GateKind:    string(gateKind),
		FindingID:   findingID,
		NodePaths:   nodePaths,
		ResolveOutput: func(exitCode int, output string) (bool, string) {
			gate := gates.Gate{ID: gateID, Kind: gateKind, OKExitCodes: okExits}
			resolved := !gate.Passed(exitCode) && gates.ScopedFindingResolved(workspace, gates.Result{
				Gate:     gate,
				Argv:     argv,
				ExitCode: exitCode,
				Passed:   false,
				Output:   output,
			}, findingID, nodePaths)
			scoped := output
			if len(nodePaths) > 0 {
				scoped = gates.ScopeFindingOutput(workspace, output, nodePaths, 0)
			}
			return resolved, scoped
		},
		OKExitCodes: okExits,
		CampaignID:  o.campaign.ID,
		TaskID:      task.ID,
		Argv:        argv,
	}, true, nil
}

// ErrTaskNotDone marks an attempt whose turn ran without an error but whose
// kernel verdict was not /done.
var ErrTaskNotDone = errors.New("the task's turn did not end done")

// turnNotDoneError names what the turn left unmet, from the kernel's own
// turn_missing_evidence, so the failure -- and the retry that reads it -- says
// why rather than only that. stop is where the verdict loop ended (nil for a
// bare return): why the task was not sent again, which rides as a signal too
// (/blocked, /stalled, /unjudged).
// The verdict and the missing evidence ride on the error as typed signals, so
// the next move is derived from them rather than read back out of this text.
func turnNotDoneError(intent string, ret observation.Return, stop *session.NotVerifiedError) error {
	msg := fmt.Sprintf("the %s turn returned no verdict", intent)
	if ret.Outcome != "" {
		msg = fmt.Sprintf("the %s turn ended %s", intent, ret.Outcome)
		if why := session.DescribeMissingEvidence(ret.Missing); why != "" {
			msg += ": " + why
		}
	}
	signals := returnSignals(ret)
	if stop != nil {
		msg += "; " + stop.Reason()
		signals = append(signals, stop.Verdict)
	}
	return withSignals(fmt.Errorf("%w: %s", ErrTaskNotDone, msg), signals...)
}

// stoppedAtObstacle reports an attempt whose turn ended at an obstacle its own
// report named (the verdict loop's /blocked): a permission, a credential, an
// input or a choice only the person can make. Generating the deliverable
// directly would answer the task without the thing the turn was stopped on.
func stoppedAtObstacle(err error) bool {
	return slices.Contains(failureSignals(err), "/blocked")
}

// withPreviousAttempt carries why the task's last attempt failed into the next
// attempt's input. A retry used to re-spawn the same request without the
// failure that stopped it, and repeated it (ladder C3: a create task retried
// with no word of its failure, and the create-only fallback then refused
// because the first attempt had left the file behind). The attempt is read
// from the live campaign by ID: a replan can orphan the caller's pointer.
func (o *Orchestrator) withPreviousAttempt(task *Task, input string) string {
	if task == nil {
		return input
	}
	var last string
	o.mu.RLock()
	if o.campaign != nil {
	search:
		for i := range o.campaign.Phases {
			for j := range o.campaign.Phases[i].Tasks {
				live := &o.campaign.Phases[i].Tasks[j]
				if live.ID != task.ID {
					continue
				}
				for k := len(live.Attempts) - 1; k >= 0; k-- {
					if a := live.Attempts[k]; a.Outcome == "/failure" && strings.TrimSpace(a.Error) != "" {
						last = a.Error
						break
					}
				}
				break search
			}
		}
	}
	o.mu.RUnlock()
	if last == "" {
		return input
	}
	return input + "\n\n=== THE PREVIOUS ATTEMPT AT THIS TASK FAILED ===\n" + last +
		"\n\nThat attempt's work may still be in the workspace: read what is there before writing, and fix the failure above rather than repeating the attempt."
}

// executeTask executes a single task.
func (o *Orchestrator) executeTask(ctx context.Context, task *Task) (any, error) {
	if task == nil {
		return nil, fmt.Errorf("task cannot be nil")
	}
	if err := validateTaskEffect(task); err != nil {
		return nil, err
	}
	ctx = sessionlog.WithTask(ctx, task.ID)
	logging.CampaignDebug("Executing task %s with type %s, shard=%s", task.ID, task.Type, task.Shard)

	// Update task status
	o.updateTaskStatus(task, TaskInProgress)

	if task.Type == TaskTypeTestRun {
		return o.executeTestRunTask(ctx, task)
	}

	// If task has explicit shard specified, use generic shard routing with context injection
	if task.Shard != "" {
		logging.CampaignDebug("Using explicit shard routing: %s", task.Shard)
		return o.executeWithExplicitShard(ctx, task)
	}

	// Fallback to type-based routing for backward compatibility
	switch task.Type {
	case TaskTypeAssaultDiscover:
		logging.CampaignDebug("Delegating to assault discover handler")
		return o.executeAssaultDiscoverTask(ctx, task)
	case TaskTypeAssaultBatch:
		logging.CampaignDebug("Delegating to assault batch handler")
		return o.executeAssaultBatchTask(ctx, task)
	case TaskTypeAssaultTriage:
		logging.CampaignDebug("Delegating to assault triage handler")
		return o.executeAssaultTriageTask(ctx, task)
	case TaskTypeResearch:
		logging.CampaignDebug("Delegating to research task handler")
		return o.executeResearchTask(ctx, task)
	case TaskTypeFileCreate, TaskTypeFileModify:
		logging.CampaignDebug("Delegating to file task handler")
		return o.executeFileTask(ctx, task)
	case TaskTypeTestWrite:
		logging.CampaignDebug("Delegating to test write handler")
		return o.executeTestWriteTask(ctx, task)
	case TaskTypeTestRun:
		logging.CampaignDebug("Delegating to test run handler")
		return o.executeTestRunTask(ctx, task)
	case TaskTypeVerify:
		logging.CampaignDebug("Delegating to verify handler")
		return o.executeVerifyTask(ctx, task)
	case TaskTypeShardSpawn:
		logging.CampaignDebug("Delegating to shard spawn handler")
		return o.executeShardSpawnTask(ctx, task)
	case TaskTypeRefactor:
		logging.CampaignDebug("Delegating to refactor handler")
		return o.executeRefactorTask(ctx, task)
	case TaskTypeIntegrate:
		logging.CampaignDebug("Delegating to integrate handler")
		return o.executeIntegrateTask(ctx, task)
	case TaskTypeDocument:
		logging.CampaignDebug("Delegating to document handler")
		return o.executeDocumentTask(ctx, task)
	case TaskTypeToolCreate:
		logging.CampaignDebug("Delegating to tool create handler (Ouroboros)")
		return o.executeToolCreateTask(ctx, task)
	case TaskTypeCampaignRef:
		logging.CampaignDebug("Delegating to sub-campaign handler")
		return o.executeCampaignRefTask(ctx, task)
	default:
		logging.CampaignDebug("Using generic task handler for type: %s", task.Type)
		return o.executeGenericTask(ctx, task)
	}
}

// executeWithExplicitShard handles tasks with explicitly specified shard routing.
// This enables the campaign system to call ANY shard at will with context injection.
func (o *Orchestrator) executeWithExplicitShard(ctx context.Context, task *Task) (any, error) {
	shardType := task.Shard
	logging.Campaign("Executing task %s with explicit shard: %s", task.ID, shardType)

	// Build input with context injection from dependent tasks AND specialist knowledge
	input, err := o.buildTaskInputWithSpecialistKnowledge(ctx, task, shardType)
	if err != nil {
		return nil, err
	}
	logging.CampaignDebug("Built shard input (%d bytes) for task %s", len(input), task.ID)
	if task.Type == TaskTypeFileModify {
		input += o.writeSetBriefing(task)
	}
	spawnIntent := shardType
	if isFileProducingType(task.Type) {
		if verb, vErr := o.taskVerb(task); vErr == nil && verb != "" {
			spawnIntent = verb
		}
	}

	// Spawn the shard via unified spawnTask
	result, err := o.spawnTask(ctx, task, spawnIntent, input)
	if err != nil {
		// F-DOC-1: /document tasks are the campaign's deliverables (reports,
		// rubrics). The decomposer often routes them to the coder shard, which
		// explores without ever writing (tripping the hollow-success guard) and
		// permanently fails the task — deadlocking the phase. Fall back to direct
		// document generation so the deliverable is still produced and the phase
		// can complete. Non-document tasks keep the hard failure.
		if task.Type == TaskTypeDocument && !stoppedAtObstacle(err) {
			logging.Get(logging.CategoryCampaign).Warn("Shard %s failed for document task %s: %v; falling back to direct document generation", shardType, task.ID, err)
			var targetPath string
			if len(task.Artifacts) > 0 {
				targetPath = task.Artifacts[0].Path
			}
			return o.executeFileTaskFallback(ctx, task, targetPath, fmt.Errorf("shard %s failed: %w", shardType, err))
		}
		logging.Get(logging.CategoryCampaign).Error("Shard %s failed for task %s: %v", shardType, task.ID, err)
		return nil, fmt.Errorf("shard %s failed: %w", shardType, err)
	}

	logging.CampaignDebug("Shard %s completed for task %s, result_len=%d", shardType, task.ID, len(result))

	if !isFileProducingType(task.Type) {
		result = o.runMultiBatchAnalysis(ctx, task, shardType, input, result)
	}

	// F-DURABLE-1: an explicit-shard task that produces analysis (research,
	// audit, review, discovery) rather than a file returns its result only in
	// memory. Persist it as a durable artifact so the findings survive and the
	// phase-checkpoint reviewer can verify a real output. No-op for file/test/
	// tool tasks and when a durable output already exists (see helper).
	o.persistTaskOutputArtifact(task, result)

	// F-HOLLOW-2 (run 14 phase 1: shard=reviewer returned "result":"" for an
	// audit): an analysis task delivered when an output it declares is on
	// disk with content, and nothing else. A done turn that left none fails
	// the attempt, and the campaign's retry carries why. Until 2026-09-23 the
	// answer's shape decided instead -- under 40 runes, or opening "I'll" or
	// "let me" -- and triggered an inline re-spawn with a Go-written prompt,
	// so a terse real finding was redone (sweep finding F12). File, test and
	// tool tasks write their own output and are judged by their write gates.
	if !isFileProducingType(task.Type) && !o.hasDeliverableOnDisk(task) {
		o.emitEvent(EventShardResultEmpty, task.PhaseID, task.ID, fmt.Sprintf("shard %s ended done with nothing to persist", shardType), nil)
		return nil, fmt.Errorf("%w: shard %s ended done for %s with nothing to persist", ErrNoDeliverable, shardType, task.ID)
	}

	return map[string]any{
		"shard":  shardType,
		"result": result,
		"task":   task.ID,
	}, nil
}

// ErrNoDeliverable marks an analysis attempt whose turn ended done but left no
// durable output: no declared output on disk with content, and no answer to
// persist in its place.
var ErrNoDeliverable = errors.New("the task's turn delivered nothing")

// isFileProducingType reports whether a task type writes its own durable output
// (a file, test, or generated tool). Such tasks legitimately return only a short
// confirmation string, so they are exempt from the empty-result retry and from
// analysis-artifact persistence.
func isFileProducingType(t TaskType) bool {
	switch t {
	case TaskTypeFileCreate, TaskTypeFileModify, TaskTypeTestWrite,
		TaskTypeTestRun, TaskTypeToolCreate, TaskTypeRefactor:
		return true
	}
	return false
}

// isOutputArtifactType reports whether an artifact type is a task's output.
// Input artifacts (/source_file, /knowledge_base) are the material a task
// works on, not what it delivers.
func isOutputArtifactType(t string) bool {
	switch t {
	case "/doc", "/test_file", "/config", "/file":
		return true
	}
	return false
}

// hasDeliverableOnDisk reports whether an output artifact the task holds is on
// disk with content: the evidence an analysis task delivered.
func (o *Orchestrator) hasDeliverableOnDisk(task *Task) bool {
	for _, a := range task.Artifacts {
		if !isOutputArtifactType(a.Type) || a.Path == "" {
			continue
		}
		if fi, err := os.Stat(filepath.Join(o.workspace, a.Path)); err == nil && fi.Size() > 0 {
			return true
		}
	}
	return false
}

// executeResearchTask spawns a researcher shard.
func (o *Orchestrator) executeResearchTask(ctx context.Context, task *Task) (any, error) {
	verb, err := o.taskVerb(task)
	if err != nil {
		return nil, err
	}
	logging.CampaignDebug("Spawning %s for task %s", verb, task.ID)
	input, err := o.buildTaskInput(ctx, task)
	if err != nil {
		return nil, err
	}
	result, err := o.spawnTask(ctx, task, verb, input)
	if err != nil {
		logging.Get(logging.CategoryCampaign).Error("Researcher shard failed for task %s: %v", task.ID, err)
		return nil, err
	}
	logging.CampaignDebug("Researcher shard completed for task %s", task.ID)

	result = o.runMultiBatchAnalysis(ctx, task, verb, input, result)

	// F-DURABLE-1: research/audit tasks previously returned their findings only
	// in memory, leaving nothing on disk. The phase-checkpoint reviewer then
	// correctly reported "no durable discovery outputs" and failed the phase even
	// though the work was done (observed live, run 12 phases 0/1). Persist the
	// findings so they survive the campaign and the reviewer has a real output.
	o.persistTaskOutputArtifact(task, result)

	// F-HOLLOW-1 (run 13 task 0_2: an empty final response marked completed):
	// the task delivered when its findings are on disk. A done turn with
	// nothing to persist fails the attempt, and the campaign's retry carries
	// why; the answer's shape is not evidence either way (sweep finding F12).
	// Whether findings are substantive is the phase checkpoint's judgement.
	if !o.hasDeliverableOnDisk(task) {
		o.emitEvent(EventResearchEmpty, task.PhaseID, task.ID, "research turn ended done with no findings to persist", nil)
		return nil, fmt.Errorf("%w: the research turn for %s ended done with no findings to persist", ErrNoDeliverable, task.ID)
	}
	return map[string]any{"research_result": result}, nil
}

var partialBatchReportPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bpartial\s+result\b`),
	regexp.MustCompile(`(?i)\bthis\s+is\s+partial\b`),
	regexp.MustCompile(`(?i)\b(?:review|triage|inventory|result|analysis|audit)\s+is\s+partial\b`),
	regexp.MustCompile(`(?i)\bstatus\s*:\s*\*{0,2}partial\b`),
	regexp.MustCompile(`(?i)\bcontinue\s+in\s+batches\b`),
	regexp.MustCompile(`(?i)\bin\s+batches\b`),
	regexp.MustCompile(`(?i)\bleft\s+for\s+the\s+next\s+batch\b`),
	regexp.MustCompile(`(?i)\bremaining\s+(?:work|audits|documents|items)\s*:`),
	regexp.MustCompile(`(?i)\bbatch\s+\d+\s+of\s+\d+\b`),
	regexp.MustCompile(`(?i)##+\s*(?:what\s+i\s+need\s+to\s+finish|not\s+dispositioned|next\s+steps?)\b`),
	regexp.MustCompile(`(?i)\b(?:other|remaining)\s+~?\d+\s+(?:docs?|documents?|items?|audits?|rows?)\b.*\bunverified\b`),
	regexp.MustCompile(`(?i)\bread\s+only\s+the\s+status\s+and\s+title\s+lines\b`),
	regexp.MustCompile(`(?i)\bcould\s+not\s+verify\s+any\s+row\b`),
}

func reportAdmitsPartialBatch(report string) bool {
	trimmed := strings.TrimSpace(report)
	if trimmed == "" {
		return false
	}
	for _, re := range partialBatchReportPatterns {
		if re.MatchString(trimmed) {
			return true
		}
	}
	return false
}

func extractBatchOutline(batches []string) string {
	var lines []string
	seen := make(map[string]bool)
	for _, b := range batches {
		for _, raw := range strings.Split(b, "\n") {
			line := strings.TrimSpace(raw)
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "#") || strings.Contains(line, ".md") || strings.HasPrefix(line, "| `") || strings.HasPrefix(line, "- `") || strings.HasPrefix(line, "* `") {
				if !seen[line] {
					seen[line] = true
					lines = append(lines, line)
				}
			}
		}
	}
	joined := strings.Join(lines, "\n")
	maxOutline := 6000
	return types.ClampText(joined, maxOutline, "covered batch outline")
}

// runMultiBatchAnalysis continues a non-file-producing analysis/research task
// across fresh turns when its report explicitly states that it completed a
// partial batch and has remaining items left to verify. Each batch is written
// immediately to the task's durable artifact so progress is preserved on disk.
func (o *Orchestrator) runMultiBatchAnalysis(ctx context.Context, task *Task, verb, baseInput, firstBatch string) string {
	if task == nil || !reportAdmitsPartialBatch(firstBatch) {
		return firstBatch
	}
	batches := []string{strings.TrimSpace(firstBatch)}
	combined := batches[0]
	o.writeTaskOutputArtifact(task, combined)

	maxBatches := 24
	tailChars := 2500
	for batch := 2; batch <= maxBatches; batch++ {
		if ctx.Err() != nil {
			break
		}
		lastBatch := batches[len(batches)-1]
		tail := lastBatch
		if len(tail) > tailChars {
			tail = tail[len(tail)-tailChars:]
		}
		outline := extractBatchOutline(batches)
		artifactPath := o.defaultTaskArtifactPath(task)
		contInput := fmt.Sprintf(
			"%s\n\n=== MULTI-BATCH CONTINUATION (BATCH %d) ===\n"+
				"Earlier batches of this task have already been persisted to %s.\n"+
				"Items/headings already covered in previous batches (DO NOT repeat these):\n%s\n\n"+
				"Closing section of the previous batch:\n%s\n\n"+
				"Now execute Batch %d: verify the next batch of remaining items with concrete file:line citations. "+
				"Do NOT re-verify items already covered above. "+
				"If items still remain after this batch, list the remaining items at the end and mark 'Partial result'; "+
				"once all remaining items for this task are covered, do NOT mark the output as partial.",
			baseInput, batch, artifactPath, outline, tail, batch,
		)
		logging.Campaign("Task %s reported partial batch; dispatching continuation batch %d", task.ID, batch)
		nextBatch, err := o.spawnTask(ctx, task, verb, contInput)
		if err != nil {
			logging.Get(logging.CategoryCampaign).Warn("Multi-batch continuation %d for task %s stopped: %v", batch, task.ID, err)
			break
		}
		trimmedNext := strings.TrimSpace(nextBatch)
		if trimmedNext == "" || trimmedNext == lastBatch {
			break
		}
		batches = append(batches, trimmedNext)
		combined = combined + fmt.Sprintf("\n\n---\n\n## Continuation Batch %d\n\n%s", batch, trimmedNext)
		o.writeTaskOutputArtifact(task, combined)
		if !reportAdmitsPartialBatch(trimmedNext) {
			logging.Campaign("Task %s completed multi-batch analysis after %d batches (%d bytes)", task.ID, batch, len(combined))
			break
		}
	}
	return combined
}

// writeTaskOutputArtifact writes or updates the task's durable .doc artifact
// inside the campaign artifacts directory.
func (o *Orchestrator) writeTaskOutputArtifact(task *Task, result string) bool {
	if task == nil {
		return false
	}
	trimmed := strings.TrimSpace(result)
	if trimmed == "" || isFileProducingType(task.Type) {
		return false
	}
	relPath := o.defaultTaskArtifactPath(task)
	fullPath := filepath.Join(o.workspace, relPath)
	if !o.insideCampaignArtifacts(fullPath) {
		logging.Get(logging.CategoryCampaign).Warn("Refusing durable-output write outside the campaign artifacts dir: %s", fullPath)
		return false
	}
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		logging.Get(logging.CategoryCampaign).Warn("Failed to create artifact dir for task %s: %v", task.ID, err)
		return false
	}
	header := fmt.Sprintf("# %s\n\n_Durable output for task %s (%s)._\n\n", task.Description, task.ID, task.Type)
	if err := os.WriteFile(fullPath, []byte(header+trimmed+"\n"), 0o644); err != nil {
		logging.Get(logging.CategoryCampaign).Warn("Failed to persist output artifact for task %s: %v", task.ID, err)
		return false
	}
	hasArtifact := false
	for _, a := range task.Artifacts {
		if a.Path == relPath {
			hasArtifact = true
			break
		}
	}
	if !hasArtifact {
		task.Artifacts = append(task.Artifacts, TaskArtifact{Type: "/doc", Path: relPath})
	}
	logging.Campaign("Persisted durable output artifact for task %s: %s (%d bytes)", task.ID, relPath, len(trimmed))
	o.emitEvent(EventArtifactPersisted, task.PhaseID, task.ID, relPath, nil)
	return true
}

// persistTaskOutputArtifact writes an analysis/research/audit task's textual
// result to a durable campaign artifact and registers it on the task. Such tasks
// return their findings only as an in-memory map, so without this the work leaves
// no durable trace: an audit campaign's findings evaporate when the run ends, and
// the phase-checkpoint reviewer reports "no durable discovery outputs" and fails
// the phase on merit. Persisting the result as a /doc artifact makes the findings
// durable and gives the reviewer something real to verify.
//
// It is a no-op for tasks that produce their own durable output (file/test/tool)
// and for tasks that already carry a durable output artifact on disk. Input
// artifacts (/source_file, /knowledge_base) are the material being audited, not
// outputs, so their presence does not suppress persistence.
func (o *Orchestrator) persistTaskOutputArtifact(task *Task, result string) {
	if task == nil {
		return
	}
	trimmed := strings.TrimSpace(result)
	if trimmed == "" {
		return // nothing to persist
	}
	if isFileProducingType(task.Type) {
		return // these produce their own durable file/test/tool output
	}
	for _, a := range task.Artifacts {
		if isOutputArtifactType(a.Type) && a.Path != "" {
			if _, err := os.Stat(filepath.Join(o.workspace, a.Path)); err == nil {
				return // a durable output already exists; don't duplicate it
			}
		}
	}
	o.writeTaskOutputArtifact(task, trimmed)
}

// resolveFileTaskTargetPath resolves the file-task target path from the task's
// declared outputs: Artifacts[0].Path, else the first exact (non-glob)
// WriteSet entry, else a path extracted from the description. WriteSet entries
// are stored absolute (see normalizeWriteSetPaths); relativize them against the
// orchestrator workspace so the result stays suitable for filepath.Join and for
// the "file:<path>" shard string.
func (o *Orchestrator) resolveFileTaskTargetPath(task *Task) string {
	if task == nil {
		return ""
	}
	if len(task.Artifacts) > 0 {
		if p := strings.TrimSpace(task.Artifacts[0].Path); p != "" && !containsGlobMeta(p) {
			return p
		}
	}
	for _, raw := range task.WriteSet {
		p := strings.TrimSpace(raw)
		if p == "" || containsGlobMeta(p) {
			continue
		}
		if rel := o.relativizeTargetPath(p); rel != "" {
			return rel
		}
	}
	if task.Description != "" {
		if inferred := extractPathFromDescription(task.Description); inferred != "" && !containsGlobMeta(inferred) {
			return inferred
		}
	}
	for _, a := range task.Artifacts {
		if dir := globDirectoryPrefix(a.Path); dir != "" {
			if rel := o.relativizeTargetPath(dir); rel != "" {
				return rel
			}
		}
	}
	for _, raw := range task.WriteSet {
		if dir := globDirectoryPrefix(raw); dir != "" {
			if rel := o.relativizeTargetPath(dir); rel != "" {
				return rel
			}
		}
	}
	return ""
}

func (o *Orchestrator) relativizeTargetPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(filepath.FromSlash(p)) {
		ws := ""
		if o != nil {
			ws = o.workspace
		}
		if ws != "" {
			rel, err := filepath.Rel(ws, filepath.FromSlash(p))
			if err != nil {
				return ""
			}
			rel = filepath.ToSlash(filepath.Clean(rel))
			if rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
				return ""
			}
			return rel
		}
	}
	return filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
}

func globDirectoryPrefix(raw string) string {
	p := filepath.ToSlash(strings.TrimSpace(raw))
	if p == "" || !containsGlobMeta(p) {
		return ""
	}
	parts := strings.Split(p, "/")
	var keep []string
	for _, part := range parts {
		if containsGlobMeta(part) {
			break
		}
		keep = append(keep, part)
	}
	if len(keep) == 0 {
		return ""
	}
	prefix := strings.Join(keep, "/")
	if prefix == "" || prefix == "." {
		return ""
	}
	return prefix
}

// executeFileTask creates or modifies a file using the Coder shard.
func (o *Orchestrator) executeFileTask(ctx context.Context, task *Task) (any, error) {
	targetPath := o.resolveFileTaskTargetPath(task)
	if targetPath == "" {
		taskID := ""
		if task != nil {
			taskID = task.ID
		}
		return nil, fmt.Errorf("file task %s has no target path (no artifact, no write set, none in description)", taskID)
	}
	logging.CampaignDebug("Executing file task %s: path=%s", task.ID, targetPath)

	// F-CAMP-1: resolve the target exactly as the success path verifies it and
	// record whether it is an existing directory. Recurse tasks carry a
	// DIRECTORY as their target (subsystem Paths, e.g. "internal/mangle"), and
	// the fallback below is a creator that writes one file: for a directory
	// target or a modify task its refusal must surface as the task's real
	// error, not a misleading kernel write refusal over a directory.
	fullPath := ""
	if filepath.IsAbs(targetPath) {
		fullPath = filepath.Clean(targetPath)
	} else {
		fullPath = filepath.Join(o.workspace, targetPath)
	}
	isDirectoryTarget := false
	targetExisted := false
	if info, statErr := os.Stat(fullPath); statErr == nil {
		targetExisted = true
		isDirectoryTarget = info.IsDir()
	}
	// For a directory target, success means the workspace changed under it, so
	// take the evidence snapshot before the shard runs (same mechanism
	// executeTestRunTask uses). A directory never stats as a regular file, so
	// the post-shard stat check can never verify it on its own.
	var before string
	if isDirectoryTarget {
		snap, snapErr := evidence.Snapshot(ctx, o.workspace)
		if snapErr != nil {
			return nil, fmt.Errorf("evidence snapshot before shard for directory target %s: %w", targetPath, snapErr)
		}
		before = snap
	}

	// Build task string for coder shard
	// NOTE: Don't use "instruction:<value>" format because strings.Fields() splits on spaces,
	// causing multi-word instructions to be truncated. Use simpler format where bare words
	// are joined into the instruction by parseTask.
	// F-STEP-1: a directory target is a package target, never a file target —
	// reuse the isDirectoryTarget stat above (same test testWriteShardTask
	// uses) so the planner's work steps do not run as file edits.
	action := "create"
	if task.Type == TaskTypeFileModify {
		action = "modify"
	}
	targetLabel := "file:"
	if isDirectoryTarget {
		targetLabel = "package:"
	}
	input, err := o.buildTaskInput(ctx, task)
	if err != nil {
		return nil, err
	}
	shardTask := fmt.Sprintf("%s %s%s %s", action, targetLabel, targetPath, input)
	// F-REC-9: a /file_modify task is satisfied only by changing one of its
	// declared write-set files. Name them so the shard does not guess a new
	// helper file instead. /file_create keeps today's string exactly.
	if task.Type == TaskTypeFileModify {
		shardTask += o.writeSetBriefing(task)
	}
	verb, err := o.taskVerb(task)
	if err != nil {
		return nil, err
	}
	logging.CampaignDebug("Spawning %s: action=%s, path=%s, task=%s", verb, action, targetPath, shardTask)

	result, err := o.spawnTask(ctx, task, verb, shardTask)
	if err != nil {
		// F-CAMP-3: once the context is expired or cancelled, any fallback's
		// LLM call can only fail with a bare "context deadline exceeded" that
		// hides the real shard failure. Surface the shard error, wrapped with
		// the task identity, instead of falling back.
		if ctxErr := ctx.Err(); ctxErr != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			logging.Get(logging.CategoryCampaign).Info("Shard failed for task %s with an expired context; surfacing shard error instead of falling back: %v", task.ID, err)
			return nil, fmt.Errorf("coder shard failed for %s task %s on %s: %w", task.Type, task.ID, targetPath, err)
		}
		// F-CAMP-1: the fallback is a creator, never an editor. For a directory
		// target it would generate content and try to write it over the
		// directory (kernel refusal that hides the real failure); for a modify
		// task it would clobber the existing file with generated content. Keep
		// the fallback only for task types it was built for.
		if isDirectoryTarget || task.Type == TaskTypeFileModify || stoppedAtObstacle(err) {
			logging.Get(logging.CategoryCampaign).Warn("Coder shard failed for %s task %s on %s; refusing create-style fallback so the real failure stays visible", task.Type, task.ID, targetPath)
			return nil, fmt.Errorf("coder shard failed for %s task %s on %s: %w", task.Type, task.ID, targetPath, err)
		}
		logging.Get(logging.CategoryCampaign).Warn("Coder shard failed for task %s, using fallback: %v", task.ID, err)
		// Fallback to direct LLM if shard fails
		return o.executeFileTaskFallback(ctx, task, targetPath, fmt.Errorf("coder shard failed for %s task %s on %s: %w", task.Type, task.ID, targetPath, err))
	}

	logging.CampaignDebug("Coder shard completed for task %s, result_len=%d", task.ID, len(result))

	// CRITICAL: Verify file was actually written
	// Shards may return successfully without calling write_file tool.
	// An empty target or a directory must never count as success: an empty
	// target joins to the workspace root itself, which always stats.
	verified := false
	if targetPath != "" {
		if info, statErr := os.Stat(fullPath); statErr == nil && !info.IsDir() && info.Mode().IsRegular() {
			verified = true
		}
	}
	// F-CAMP-1: a directory target is modified in place, so the success
	// criterion is that the workspace changed under it — measured by the
	// before/after evidence snapshot, never by the stat of the directory
	// itself, which existed before the shard ran.
	if !verified && isDirectoryTarget {
		after, snapErr := evidence.Snapshot(ctx, o.workspace)
		if snapErr != nil {
			return nil, fmt.Errorf("evidence snapshot after shard for directory target %s: %w", targetPath, snapErr)
		}
		verified = after != before
	}
	// Ladder C2: a /file_modify whose planned target did not exist is satisfied
	// by changing existing code where that code is, not by the guessed target
	// appearing. validateFileModifyOutcome, around this call, decides from the
	// attempt's writes; the create-style fallback below must not run for it.
	if !verified && task.Type == TaskTypeFileModify && !targetExisted {
		return map[string]any{"coder_result": result, "path": targetPath}, nil
	}
	if !verified {
		if isDirectoryTarget {
			// F-CAMP-1: a hollow success on a directory target must not fall
			// back to the creator path; that path generates a file and tries to
			// write it over the directory, turning "shard broke the tests" into
			// a kernel write refusal.
			logging.Get(logging.CategoryCampaign).Warn("Coder shard reported success for task %s but changed nothing under %s", task.ID, targetPath)
			return nil, fmt.Errorf("coder shard reported success for %s but changed nothing under %s", task.ID, targetPath)
		}
		logging.Get(logging.CategoryCampaign).Warn("Coder shard returned but file not created or not a regular file: %s, using fallback", fullPath)
		// Shard didn't write file - fall back to direct LLM
		return o.executeFileTaskFallback(ctx, task, targetPath, fmt.Errorf("coder shard reported success for %s but did not write %s", task.ID, targetPath))
	}

	logging.Campaign("File verified after shard execution: %s", fullPath)
	return map[string]any{"coder_result": result, "path": targetPath}, nil
}

// executeTestWriteTask writes tests for existing code using the Tester shard.
func (o *Orchestrator) executeTestWriteTask(ctx context.Context, task *Task) (any, error) {
	targetPath := o.resolveFileTaskTargetPath(task)
	logging.CampaignDebug("Executing test write task %s: target=%s", task.ID, targetPath)

	// Build task string for tester shard
	shardTask, err := o.testWriteShardTask(ctx, task, targetPath)
	if err != nil {
		return nil, err
	}

	verb, err := o.taskVerb(task)
	if err != nil {
		return nil, err
	}
	result, err := o.spawnTask(ctx, task, verb, shardTask)
	if err != nil {
		// F-CAMP-3: an expired or cancelled context makes any downstream
		// fallback's LLM call fail with a bare "context deadline exceeded" that
		// hides the real tester failure. Surface the shard error instead.
		if ctxErr := ctx.Err(); ctxErr != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			logging.Get(logging.CategoryCampaign).Warn("Tester shard failed for test write task %s with an expired context; surfacing shard error instead of falling back: %v", task.ID, err)
			return nil, fmt.Errorf("tester shard failed for test_write task %s on %s: %w", task.ID, targetPath, err)
		}
		logging.Get(logging.CategoryCampaign).Warn("Tester shard failed for test write task %s, falling back to coder: %v", task.ID, err)
		// Fallback to coder shard for test generation
		return o.executeFileTask(ctx, task)
	}

	logging.CampaignDebug("Test write task completed: %s", task.ID)
	return map[string]any{"tester_result": result, "target": targetPath}, nil
}

// testWriteShardTask builds the tester shard task string so the label matches
// what the target is: an existing directory is a package target, any other
// non-empty target is a file target, and an empty target carries no dangling
// "file:" label. The full path resolves the same way executeFileTask does.
func (o *Orchestrator) testWriteShardTask(ctx context.Context, task *Task, targetPath string) (string, error) {
	input, err := o.buildTaskInput(ctx, task)
	if err != nil {
		return "", err
	}
	if targetPath != "" {
		var fullPath string
		if filepath.IsAbs(targetPath) {
			fullPath = filepath.Clean(targetPath)
		} else {
			fullPath = filepath.Join(o.workspace, targetPath)
		}
		if info, statErr := os.Stat(fullPath); statErr == nil && info.IsDir() {
			return fmt.Sprintf("generate_tests package:%s %s", targetPath, input), nil
		}
		return fmt.Sprintf("generate_tests file:%s %s", targetPath, input), nil
	}
	return fmt.Sprintf("generate_tests %s", input), nil
}

// executeTestRunTask executes the declared check through the gated VirtualStore.
// Model prose is never an execution receipt. Test-writing and expert consultation
// remain separate tasks; running an already identified test needs no model call.
func (o *Orchestrator) executeTestRunTask(ctx context.Context, task *Task) (any, error) {
	if task == nil {
		return nil, fmt.Errorf("task cannot be nil")
	}
	o.mu.Lock()
	task.TestWitness = nil
	o.mu.Unlock()
	if o.virtualStore == nil {
		return nil, fmt.Errorf("test execution requires VirtualStore")
	}
	target := o.resolveTestRunTarget(task)
	if target == "" || strings.HasPrefix(target, "-") || strings.ContainsAny(target, "\\ :;|&$`\"'\n\r\t(){}[]<>") {
		return nil, fmt.Errorf("invalid test package target %q", target)
	}
	if o.kernel == nil {
		return nil, fmt.Errorf("test execution requires kernel authorization")
	}
	o.testRunMu.Lock()
	defer o.testRunMu.Unlock()
	beforeManifest, err := evidence.SnapshotManifest(ctx, o.workspace)
	if err != nil {
		return nil, err
	}
	before := beforeManifest.Digest()
	if before != "" && o.lastTestWitness != nil && o.lastTestTarget == target && o.lastTestSnapshot == before {
		cached := *o.lastTestWitness
		o.mu.Lock()
		task.TestWitness = &cached
		o.mu.Unlock()
		logging.Campaign("Reusing cached green test witness for %s on unchanged snapshot", target)
		return map[string]any{"target": target, "passed": true, "output": o.lastTestOutput, "witness": &cached, "witness_source": "virtual_store/run_tests_cached"}, nil
	}
	// Workspace build tags and configured go_flags (e.g. -p=4): a tagless run in
	// codeNERD's own tree tests a different build (sqlite-vec files excluded), and
	// omitting go_flags spawns unbounded parallel package builds on wide hosts.
	_, goArgs := build.GoInvocation(o.workspace, o.workspace, append(append([]string{"test", "-count=1"}, build.TestTagsForWorkspace(o.workspace)...), target))
	command := strings.Join(append([]string{"go"}, goArgs...), " ")
	actionID := "campaign-check-" + task.ID
	// campaign.test_run_timeout, in the seconds the run_tests action takes.
	// permitted/3 matches the payload the action is routed with, so the
	// asserted JSON and the routed map carry the same number.
	timeoutSec := int(o.policy.TestRunTimeout.Seconds())
	payload := map[string]any{"timeout": timeoutSec}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	pending := core.Fact{Predicate: "pending_action", Args: []any{actionID, core.MangleAtom("/run_tests"), command, string(payloadJSON), time.Now().Unix()}}
	if err := o.kernel.Assert(pending); err != nil {
		return nil, err
	}
	defer o.kernel.RetractFact(pending)
	result, err := o.virtualStore.RouteActionResult(ctx, core.Fact{Predicate: "next_action", Args: []any{actionID, "run_tests", command, payload}})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !result.Success {
		summary := testFailureSummary(target, result.Error, result.Output)
		if isReproDiagnosticTask(task) {
			after, snapErr := evidence.Snapshot(ctx, o.workspace)
			if snapErr != nil {
				return nil, snapErr
			}
			witness := &TestExecutionWitness{Snapshot: after, Command: command, OutputHash: fmt.Sprintf("%x", sha256.Sum256([]byte(result.Output))), RecordedAt: time.Now().UTC()}
			o.mu.Lock()
			task.TestWitness = witness
			o.mu.Unlock()
			return map[string]any{"target": target, "passed": false, "reproduced_red_suite": true, "output": summary, "witness": witness, "witness_source": "virtual_store/run_tests_repro"}, nil
		}
		return nil, withSignals(fmt.Errorf("test execution failed: %s", summary), "/tests_red")
	}
	afterManifest, err := evidence.SnapshotManifest(ctx, o.workspace)
	if err != nil {
		return nil, err
	}
	after := afterManifest.Digest()
	if before != after {
		return nil, witnessInvalidated(evidence.ChangedPaths(beforeManifest, afterManifest))
	}
	witness := &TestExecutionWitness{Snapshot: after, Command: command, OutputHash: fmt.Sprintf("%x", sha256.Sum256([]byte(result.Output))), RecordedAt: time.Now().UTC()}
	o.lastTestTarget = target
	o.lastTestSnapshot = after
	o.lastTestOutput = result.Output
	o.lastTestWitness = witness
	o.mu.Lock()
	task.TestWitness = witness
	o.mu.Unlock()
	return map[string]any{"target": target, "passed": true, "output": result.Output, "witness": witness, "witness_source": "virtual_store/run_tests"}, nil
}

// resolveTestRunTarget returns the package target for a TaskTypeTestRun task.
// When the task carries no explicit Artifact (for example an inferred repro
// task created after a red-suite failure), it scopes the run to the single Go
// package directory named by the task's or its inferred parent's WriteSet
// before falling back to "./...".
func (o *Orchestrator) resolveTestRunTarget(task *Task) string {
	if task == nil {
		return "./..."
	}
	if len(task.Artifacts) > 0 {
		return task.Artifacts[0].Path
	}
	candidates := append([]string(nil), task.WriteSet...)
	if len(candidates) == 0 && o != nil {
		o.mu.RLock()
		if o.campaign != nil {
			if task.InferredFrom != "" {
				for _, p := range o.campaign.Phases {
					for _, t := range p.Tasks {
						if t.ID == task.InferredFrom {
							for _, a := range t.Artifacts {
								candidates = append(candidates, a.Path)
							}
							candidates = append(candidates, t.WriteSet...)
						}
					}
				}
			}
			if len(candidates) == 0 {
				for _, p := range o.campaign.Phases {
					if task.PhaseID != "" && p.ID != task.PhaseID {
						continue
					}
					for _, t := range p.Tasks {
						candidates = append(candidates, t.WriteSet...)
					}
				}
			}
		}
		o.mu.RUnlock()
	}
	var pkgDir string
	for _, raw := range candidates {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || filepath.IsAbs(trimmed) {
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(trimmed))
		if clean == "." || strings.HasPrefix(clean, "..") {
			continue
		}
		dir := ""
		if strings.HasSuffix(clean, ".go") {
			dir = filepath.ToSlash(filepath.Dir(clean))
		} else if o != nil && strings.TrimSpace(o.workspace) != "" {
			if info, err := os.Stat(filepath.Join(o.workspace, filepath.FromSlash(clean))); err == nil && info.IsDir() {
				dir = clean
			}
		}
		if dir == "" {
			continue
		}
		if pkgDir == "" {
			pkgDir = dir
		} else if pkgDir != dir {
			return "./..."
		}
	}
	if pkgDir == "" {
		return "./..."
	}
	if pkgDir == "." {
		return "."
	}
	return "./" + strings.TrimPrefix(pkgDir, "./")
}

// testFailureSummary leads a failed run's error with the parsed failure list
// instead of the raw log. Downstream only the head of this error survives —
// the repro task carries 220 chars of "last error" — so a summary that opens
// with "exit status 1" followed by megabytes of log tells the agent the suite
// is red without ever saying which tests broke. Counts and names first, raw
// output (capped) after.
func testFailureSummary(target, runErr, output string) string {
	var sb strings.Builder
	counts := testoutput.Parse(output)
	if counts.Parsed && counts.Failed > 0 {
		// The runner may report more failures than it names.
		names := counts.FailedNames
		fmt.Fprintf(&sb, "%d failed / %d passed in %s", counts.Failed, counts.Passed, target)
		const maxNames = 8
		shown := names
		if len(shown) > maxNames {
			shown = shown[:maxNames]
		}
		if len(shown) > 0 {
			fmt.Fprintf(&sb, ": %s", strings.Join(shown, ", "))
		}
		if len(names) > len(shown) {
			fmt.Fprintf(&sb, " (+%d more)", len(names)-len(shown))
		}
		if first := firstFailureDetail(output); first != "" {
			fmt.Fprintf(&sb, ". First: %s", first)
		}
	} else {
		fmt.Fprintf(&sb, "%s (output did not parse as test results)", runErr)
	}
	// Head and tail, line-snapped, with the marker: test output ends with
	// the failing package list and the verdict, which a head-only cut drops.
	const maxRaw = 4000
	raw := types.ClampText(strings.TrimSpace(output), maxRaw, "test output")
	if raw != "" {
		sb.WriteString("\n" + raw)
	}
	return sb.String()
}

// firstFailureDetail returns the first assertion line of the first failing
// test. Verbose go output prints a test's log lines BEFORE its `--- FAIL:`
// marker, so it searches backward from the marker for the nearest
// `_test.go:NN: message` line.
func firstFailureDetail(output string) string {
	lines := strings.Split(output, "\n")
	for i, line := range lines {
		if !strings.Contains(line, "--- FAIL:") {
			continue
		}
		for j := i - 1; j >= 0 && j >= i-10; j-- {
			trimmed := strings.TrimSpace(lines[j])
			if strings.Contains(trimmed, "_test.go:") {
				return types.ClampInline(trimmed, 400, "failure line")
			}
			if strings.HasPrefix(trimmed, "=== RUN") || strings.HasPrefix(trimmed, "--- ") {
				break
			}
		}
		return strings.TrimSpace(line)
	}
	return ""
}

// executeVerifyTask judges a /verify task the way the kernel decides
// (verify_task_route): a build when the task's phase wrote code, a review of
// the phase's artifacts otherwise. The build is evidence only about code; a
// phase that wrote Markdown is not verified by `go build ./...`.
func (o *Orchestrator) executeVerifyTask(ctx context.Context, task *Task) (any, error) {
	if task == nil {
		return nil, fmt.Errorf("task cannot be nil")
	}
	// Honesty: fail a hollow report the kernel finds among the deliverables
	// this task checks (verify_report_hollow) before any route runs.
	if herr := o.checkVerifyHollowReport(task); herr != nil {
		logging.Get(logging.CategoryCampaign).Error("Verify task %s rejected hollow report: %v", task.ID, herr)
		return nil, herr
	}
	route, err := o.oneDerivedFor("verify_task_route", task.ID)
	if err != nil {
		return nil, fmt.Errorf("verify task %s: %w", task.ID, err)
	}
	switch route {
	case "/build":
	case "/review":
		logging.Campaign("Verify task %s: its phase wrote no code; the kernel routes it to a review of the phase's artifacts", task.ID)
		return o.executeResearchTask(ctx, task)
	default:
		return nil, fmt.Errorf("verify task %s: the kernel derived verify_task_route %s, which this orchestrator cannot run", task.ID, route)
	}

	logging.CampaignDebug("Executing verify task %s: go build ./...", task.ID)
	// Run build verification for this task
	cmd := tactile.Command{
		Binary:           "go",
		Arguments:        []string{"build", "./..."},
		WorkingDirectory: o.workspace,
		Limits: &tactile.ResourceLimits{
			TimeoutMs: o.policy.VerifyBuildTimeout.Milliseconds(),
		},
	}
	res, err := o.executor.Execute(ctx, cmd)
	output := ""
	if res != nil {
		output = res.Output()
	}
	// A completed command has infrastructure success and an observed exit.
	// Preserve partial output, but reserve /build_failed for a compiler verdict.
	if err == nil {
		switch {
		case ctx.Err() != nil:
			err = ctx.Err()
		case res == nil:
			err = fmt.Errorf("go build ./... returned no result")
		case res.Killed:
			err = fmt.Errorf("go build ./... was stopped: %s", res.KillReason)
		case !res.Success || res.ExitCode < 0:
			err = fmt.Errorf("go build ./... produced no exit verdict: %s", res.Error)
		case res.ExitCode != 0:
			err = withSignals(fmt.Errorf("go build ./... exited %d:\n%s", res.ExitCode, output), "/build_failed")
		}
	}
	if err != nil {
		logging.Get(logging.CategoryCampaign).Error("Verify task %s failed: %v", task.ID, err)
		return map[string]any{
			"task_id":  task.ID,
			"output":   output,
			"verified": false,
		}, err
	}
	logging.Campaign("Verify task %s passed", task.ID)
	return map[string]any{
		"task_id":  task.ID,
		"output":   output,
		"verified": true,
	}, nil
}

// executeShardSpawnTask spawns a specialized shard.
// executeShardSpawnTask spawns a specialized shard.
func (o *Orchestrator) executeShardSpawnTask(ctx context.Context, task *Task) (any, error) {
	intent, err := o.taskVerb(task)
	if err != nil {
		return nil, err
	}
	logging.CampaignDebug("Executing shard spawn task %s: intent=%s", task.ID, intent)
	// Holographic context: shard-spawn inputs carry upstream durable findings.
	input, err := o.buildTaskInput(ctx, task)
	if err != nil {
		return nil, err
	}
	result, err := o.spawnTask(ctx, task, intent, input)
	if err != nil {
		logging.Get(logging.CategoryCampaign).Error("Shard spawn task %s failed: %v", task.ID, err)
		return nil, err
	}
	logging.CampaignDebug("Shard spawn task completed: %s", task.ID)
	return map[string]any{"shard_result": result}, nil
}

// executeRefactorTask refactors existing code using the Coder shard.
// executeRefactorTask refactors existing code using the Coder shard.
func (o *Orchestrator) executeRefactorTask(ctx context.Context, task *Task) (any, error) {
	// Get target files from artifacts
	var targetPath string
	if len(task.Artifacts) > 0 {
		targetPath = task.Artifacts[0].Path
	}
	logging.CampaignDebug("Executing refactor task %s: path=%s", task.ID, targetPath)

	// Build task string for coder shard. Holographic context: the instruction
	// carries upstream durable findings via buildTaskInput.
	input, err := o.buildTaskInput(ctx, task)
	if err != nil {
		return nil, err
	}
	shardTask := fmt.Sprintf("refactor file:%s instruction:%s", targetPath, input)
	verb, err := o.taskVerb(task)
	if err != nil {
		return nil, err
	}
	logging.CampaignDebug("Spawning %s for refactoring", verb)

	result, err := o.spawnTask(ctx, task, verb, shardTask)
	if err != nil {
		logging.Get(logging.CategoryCampaign).Warn("Refactor shard failed for task %s, falling back to file task: %v", task.ID, err)
		// Fallback to generic file task
		return o.executeFileTask(ctx, task)
	}

	logging.CampaignDebug("Refactor task completed: %s", task.ID)
	return map[string]any{"coder_result": result, "path": targetPath}, nil
}

// executeIntegrateTask integrates components.
func (o *Orchestrator) executeIntegrateTask(ctx context.Context, task *Task) (any, error) {
	logging.CampaignDebug("Executing integrate task %s via file task", task.ID)
	return o.executeFileTask(ctx, task)
}

// executeDocumentTask generates documentation.
func (o *Orchestrator) executeDocumentTask(ctx context.Context, task *Task) (any, error) {
	logging.CampaignDebug("Executing document task %s via file task", task.ID)
	return o.executeFileTask(ctx, task)
}

// executeCampaignRefTask handles a sub-campaign reference.
// Currently it validates the sub-campaign ID and logs the intent.
// In a full fractal implementation, this would spawn a child Orchestrator.
func (o *Orchestrator) executeCampaignRefTask(ctx context.Context, task *Task) (any, error) {
	_ = ctx
	logging.CampaignDebug("Executing campaign ref task %s", task.ID)
	if task.SubCampaignID == "" {
		logging.Get(logging.CategoryCampaign).Error("Task %s has type /campaign_ref but no sub_campaign_id", task.ID)
		return nil, fmt.Errorf("task %s has type /campaign_ref but no sub_campaign_id", task.ID)
	}

	failurePolicy := normalizeCampaignRefFailurePolicy(task.CampaignRefFailurePolicy)
	inheritance := normalizeCampaignRefInheritance(task.CampaignRefInheritance)
	subStatus, found := o.lookupCampaignStatus(task.SubCampaignID)
	lifecycle := CampaignRefLifecycleLinked
	if found {
		lifecycle = campaignRefLifecycleFromStatus(subStatus)
	}

	envelope := CampaignRefResult{
		Version:       1,
		SubCampaignID: task.SubCampaignID,
		Status:        lifecycle,
		Artifacts:     []string{},
		LearnedFacts:  []string{},
		Checkpoints:   0,
		FailurePolicy: failurePolicy,
		Inheritance:   inheritance,
	}
	eventData := map[string]any{
		"sub_campaign_id": task.SubCampaignID,
		"lifecycle":       envelope.Status,
		"failure_policy":  string(envelope.FailurePolicy),
	}
	if found {
		eventData["sub_campaign_status"] = string(subStatus)
	} else {
		eventData["sub_campaign_status"] = "/unknown"
	}

	if lifecycle == CampaignRefLifecycleFailed {
		envelope.FailureSummary = fmt.Sprintf("sub-campaign %s is in failed state", task.SubCampaignID)
		envelope.Status, envelope.LearnedFacts = applyCampaignRefFailurePolicy(failurePolicy, envelope.LearnedFacts)
		eventData["mapped_lifecycle"] = envelope.Status

		o.emitEvent(EventSubCampaignReferenced, "", task.ID, fmt.Sprintf("Linking sub-campaign %s", task.SubCampaignID), eventData)
		if failurePolicy == CampaignRefPolicyPropagate {
			return nil, fmt.Errorf("%s", envelope.FailureSummary)
		}

		logging.Campaign("Linked sub-campaign %s with policy %s -> %s", task.SubCampaignID, failurePolicy, envelope.Status)
		return envelope, nil
	}

	o.emitEvent(EventSubCampaignReferenced, "", task.ID, fmt.Sprintf("Linking sub-campaign %s", task.SubCampaignID), eventData)
	logging.Campaign("Linked sub-campaign %s with lifecycle %s", task.SubCampaignID, envelope.Status)
	return envelope, nil
}

func (o *Orchestrator) lookupCampaignStatus(campaignID string) (CampaignStatus, bool) {
	if o.kernel == nil || campaignID == "" {
		return "", false
	}

	facts, err := o.kernel.Query("campaign")
	if err != nil {
		logging.CampaignWarn("failed to query campaign status for %s: %v", campaignID, err)
		return "", false
	}

	// Walk reverse to favor newest asserted campaign status.
	for i := len(facts) - 1; i >= 0; i-- {
		fact := facts[i]
		if len(fact.Args) < 5 {
			continue
		}
		if internaltypes.ExtractString(fact.Args[0]) != campaignID {
			continue
		}
		return CampaignStatus(internaltypes.ExtractString(fact.Args[4])), true
	}
	return "", false
}

func normalizeCampaignRefFailurePolicy(policy CampaignRefFailurePolicy) CampaignRefFailurePolicy {
	switch policy {
	case CampaignRefPolicyAbsorb, CampaignRefPolicyTransform, CampaignRefPolicyPropagate:
		return policy
	default:
		return CampaignRefPolicyPropagate
	}
}

func normalizeCampaignRefInheritance(inheritance *CampaignRefInheritance) CampaignRefInheritance {
	normalized := CampaignRefInheritance{
		FactsScope:  "campaign_namespace_readonly",
		FSScope:     "child_snapshot_rw",
		MemoryScope: "scoped_vector_campaign_namespace",
		ToolScope:   "parent_tool_allowlist",
	}
	if inheritance == nil {
		return normalized
	}

	if strings.TrimSpace(inheritance.FactsScope) != "" {
		normalized.FactsScope = strings.TrimSpace(inheritance.FactsScope)
	}
	if strings.TrimSpace(inheritance.FSScope) != "" {
		normalized.FSScope = strings.TrimSpace(inheritance.FSScope)
	}
	if strings.TrimSpace(inheritance.MemoryScope) != "" {
		normalized.MemoryScope = strings.TrimSpace(inheritance.MemoryScope)
	}
	if strings.TrimSpace(inheritance.ToolScope) != "" {
		normalized.ToolScope = strings.TrimSpace(inheritance.ToolScope)
	}

	return normalized
}

func applyCampaignRefFailurePolicy(policy CampaignRefFailurePolicy, learnedFacts []string) (string, []string) {
	switch policy {
	case CampaignRefPolicyAbsorb:
		return CampaignRefLifecycleCompleted, append(learnedFacts, "/campaign_ref_failure_absorbed")
	case CampaignRefPolicyTransform:
		return CampaignRefLifecycleCompleted, append(learnedFacts, "/campaign_ref_failure_transformed")
	default:
		return CampaignRefLifecycleFailed, learnedFacts
	}
}

// executeGenericTask runs a generic task via shard delegation.
func (o *Orchestrator) executeGenericTask(ctx context.Context, task *Task) (any, error) {
	if task == nil || (task.Description == "" && task.ShardInput == "") {
		return nil, fmt.Errorf("task description cannot be empty")
	}
	verb, err := o.taskVerb(task)
	if err != nil {
		return nil, err
	}
	logging.CampaignDebug("Executing generic task %s as %s", task.ID, verb)
	// Holographic context: generic inputs carry upstream durable findings.
	input, err := o.buildTaskInput(ctx, task)
	if err != nil {
		return nil, err
	}
	result, err := o.spawnTask(ctx, task, verb, input)
	if err != nil {
		logging.Get(logging.CategoryCampaign).Error("Generic task %s failed: %v", task.ID, err)
		return nil, err
	}
	logging.CampaignDebug("Generic task completed: %s", task.ID)
	return map[string]any{"result": result}, nil
}

var descriptionPathPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)create\s+(\S+\.\w+)`),  // "Create internal/domain/foo.go"
	regexp.MustCompile(`(?i)file[:\s]+(\S+\.\w+)`), // "file: path/to/file.go"
	regexp.MustCompile(`(?i)(\S+/\S+\.\w+)`),       // Any path with / and extension
	regexp.MustCompile(`(?i)internal/\S+\.\w+`),    // internal/... paths
	regexp.MustCompile(`(?i)cmd/\S+\.\w+`),         // cmd/... paths
	regexp.MustCompile(`(?i)pkg/\S+\.\w+`),         // pkg/... paths
}

// defaultTaskArtifactPath returns a deterministic, workspace-relative artifact
// path for an artifact-producing task that the decomposer left without a target
// path. Documents land under the campaign's own artifact directory (which is
// inside .nerd/, already excluded from world scans), so they never pollute the
// audited source tree and are stable across retries.
func (o *Orchestrator) defaultTaskArtifactPath(task *Task) string {
	id := strings.ReplaceAll(strings.TrimPrefix(task.ID, "/"), "/", "_")
	if id == "" {
		id = "task"
	}
	campID := "campaign"
	if o.campaign != nil {
		campID = campaignSlug(o.campaign.ID)
	}
	return filepath.ToSlash(filepath.Join(".nerd", "campaigns", campID, "artifacts", id+".md"))
}

// insideCampaignArtifacts reports whether an absolute path resolves inside
// this campaign's artifacts directory (`.nerd/campaigns/<slug>/artifacts`).
// The durable-output writer is the orchestrator's one direct file write and
// is allowed only there; every repository write goes through the VirtualStore.
func (o *Orchestrator) insideCampaignArtifacts(fullPath string) bool {
	campID := "campaign"
	if o.campaign != nil {
		campID = campaignSlug(o.campaign.ID)
	}
	root := filepath.Clean(filepath.Join(o.workspace, ".nerd", "campaigns", campID, "artifacts"))
	rel, err := filepath.Rel(root, filepath.Clean(fullPath))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// extractPathFromDescription attempts to extract a file path from a task description.
// Looks for common patterns like "Create internal/domain/foo.go" or "file: path/to/file.go"
func extractPathFromDescription(desc string) string {
	for _, re := range descriptionPathPatterns {
		matches := re.FindStringSubmatch(desc)
		if len(matches) > 1 {
			path := matches[1]
			// Validate it looks like a real path
			if strings.Contains(path, "/") && strings.Contains(path, ".") {
				return path
			}
		} else if len(matches) == 1 {
			path := matches[0]
			if strings.Contains(path, "/") && strings.Contains(path, ".") {
				return path
			}
		}
	}

	return ""
}

// witnessInvalidated names every file that changed while the check ran, so a
// replan sees which writer to stop instead of guessing.
func witnessInvalidated(changed []string) error {
	return fmt.Errorf("workspace changed during test execution; witness invalidated: %d file(s) changed: %s", len(changed), strings.Join(changed, ", "))
}
