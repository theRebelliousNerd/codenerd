package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"codenerd/internal/projectdoc"
	"codenerd/internal/types"
)

// GeneratedToolReceipts returns copies of the bridge's actual returned values,
// in call order. A receipt may be partial, rejected, replayed or malformed;
// callers must inspect its outcomes beside the tool/turn errors. These values
// never establish permission, recognized write effects or task acceptance.
// Raw payloads remain private to this explicit accessor, not automatic result
// serialization or model context. Like the result's other measurements, read
// them after the owning call has completed.
func (r *ExecutionResult) GeneratedToolReceipts() []types.GeneratedToolReceipt {
	if r == nil {
		return nil
	}
	return append([]types.GeneratedToolReceipt(nil), r.generatedToolReceipts...)
}

type generatedReceiptLogKey struct{}

type generatedCallLog struct {
	receipts []types.GeneratedToolReceipt
	write    *generatedWrite
}

// The accounting wrapper owns this call-local log. Dispatch is synchronous;
// the backend receipt and the host's file observation are recorded separately.
func withGeneratedReceiptLog(ctx context.Context) (context.Context, *generatedCallLog) {
	log := new(generatedCallLog)
	return context.WithValue(ctx, generatedReceiptLogKey{}, log), log
}

type generatedWrite struct {
	path       string
	expected   string
	before     PreImage
	after      PreImage
	validation types.ToolValidation
}

func generatedImageIdentity(img PreImage) string {
	if !img.Existed {
		return identityAbsent
	}
	digest := sha256.Sum256([]byte(img.Content))
	return "sha256:" + hex.EncodeToString(digest[:])
}

func readGeneratedWriteImage(workspace, path string) PreImage {
	file := turnFilePath(workspace, path)
	info, err := os.Stat(file)
	if err == nil && !info.Mode().IsRegular() {
		return PreImage{Unknown: "generated literal target is not a regular file"}
	}
	return readPreImage(file)
}

// snapshotGeneratedWrite is run against the frozen authorized arguments,
// immediately before the generated bridge. The generated validator's literal
// file contract names one target and a string content. Other generated calls
// remain opaque to the turn write recorder.
func snapshotGeneratedWrite(workspace string, request types.GeneratedToolRequest, args map[string]any) *generatedWrite {
	if workspace == "" {
		return nil
	}
	expected, literal := args["content"].(string)
	if !literal {
		return nil
	}
	paths, err := projectdoc.TargetPaths(args)
	if err != nil || len(paths) != 1 || paths[0] != request.Target {
		return nil
	}
	path, contained := resolvedWorkspaceRel(workspace, request.Target)
	if !contained {
		return nil
	}
	before := readGeneratedWriteImage(workspace, path)
	if !before.Known() {
		return nil
	}
	return &generatedWrite{path: path, expected: expected, before: before}
}

func recordGeneratedReceipt(ctx context.Context, workspace string, request types.GeneratedToolRequest, receipt types.GeneratedToolReceipt, write *generatedWrite) {
	log, ok := ctx.Value(generatedReceiptLogKey{}).(*generatedCallLog)
	if !ok {
		return
	}
	log.receipts = append(log.receipts, receipt)
	if write == nil || receipt.Request != request || !receipt.ProcessStarted || receipt.Replayed || receipt.SharedCallPending {
		return
	}
	path, contained := resolvedWorkspaceRel(workspace, request.Target)
	if !contained || path != write.path {
		return
	}
	write.after = readGeneratedWriteImage(workspace, path)
	if !write.after.Known() || write.after == write.before {
		return
	}
	switch {
	case receipt.ValidationCompleted && receipt.ValidationPassed:
		if !write.after.Existed || write.after.Content != write.expected {
			return // A different state superseded the validated bytes before readback.
		}
		write.validation.State = types.ToolValidationVerified
	case receipt.ValidationCompleted && receipt.ValidationError != nil:
		write.validation = types.ToolValidation{State: types.ToolValidationRejected, Reason: receipt.ValidationError.Error()}
	default:
		write.validation = types.ToolValidation{State: types.ToolValidationIncomplete, Reason: "the generated bridge did not complete validation"}
	}
	log.write = write
}

func (e *Executor) settleGeneratedWrite(call types.ToolCall, write *generatedWrite, out string, callErr error, result *ExecutionResult) string {
	path := write.path
	if result.PreWriteContents == nil {
		result.PreWriteContents = make(map[string]PreImage)
	}
	if _, seen := result.PreWriteContents[path]; !seen {
		result.PreWriteContents[path] = write.before
	}
	addWrittenPath(result, path)
	result.noteLastWrittenBytes(path, []byte(write.after.Content), !write.after.Existed)
	e.noteWriteEffect(result)
	if !write.before.Existed && write.after.Existed {
		e.recordGoFileCreations(map[string]bool{path: false}, nil)
	}
	receipt := ToolEffectReceipt{
		CallID:     fmt.Sprintf("%s#%d", call.ID, result.ToolCallsExecuted),
		Tool:       call.Name,
		Seq:        result.gateSeq,
		Effects:    []ResourceEffect{{Path: path, Before: generatedImageIdentity(write.before), After: generatedImageIdentity(write.after), State: EffectChanged}},
		Validation: write.validation,
	}
	var failure *types.GeneratedExecutionError
	if errors.As(callErr, &failure) && failure.Receipt.BackendError != nil {
		receipt.HandlerError = failure.Receipt.BackendError.Error()
	}
	e.assertToolReceipt(result, receipt)
	receipt.Recovery = e.toolEffectRecovery(result, receipt.CallID)
	result.ToolReceipts = append(result.ToolReceipts, receipt)
	if note := receipt.recoveryNote(); note != "" {
		if strings.TrimSpace(out) == "" {
			return note
		}
		return out + "\n\n" + note
	}
	return out
}
