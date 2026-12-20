package runtime

import (
	"context"
	"errors"
	"fmt"

	"agent-cli/internal/protocol"
	"agent-cli/internal/store"
	"agent-cli/internal/tools"
)

type recoveryStats struct {
	pending          int
	appliedNoReceipt int
	outcomeUnknown   int
}

func (r *Runtime) Resume(ctx context.Context, sessionID string) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	journal, state, err := store.OpenJournalForResume(r.options.Home, sessionID, r.options.Redactor)
	if err != nil {
		return Result{SessionID: sessionID, Status: StatusFailed, ExitCode: ExitCodeFailure}, r.options.Redactor.Error(err)
	}
	defer func() { _ = journal.Close() }()
	runID, err := newRandomID("run_", 12)
	if err != nil {
		return Result{SessionID: sessionID, Status: StatusFailed, ExitCode: ExitCodeFailure}, err
	}
	priorAttention := state.NeedsAttentionCalls()
	pending := state.PendingWrites()
	workspaceRoot := state.LatestWorkspace()
	if workspaceRoot == "" && len(pending) > 0 {
		workspaceRoot = pending[0].WorkspaceRoot
	}
	eng := &engine{
		runtime:     r,
		journal:     journal,
		runID:       runID,
		usedCallIDs: make(map[string]struct{}),
	}
	base := eng.baseResult(StatusFailed, "interrupted", "")
	if _, err := eng.append(protocol.EventRunStarted, runID, protocol.RunStartedPayload{
		Trigger:        "resume",
		Workspace:      workspaceRoot,
		Mode:           "resume",
		NonInteractive: r.options.NonInteractive,
	}); err != nil {
		return base, r.options.Redactor.Error(err)
	}
	if err := ctx.Err(); err != nil {
		return eng.finishWithCause(StatusFailed, "canceled", "Recovery canceled before inspecting pending writes.", err)
	}

	stats := recoveryStats{pending: len(pending)}
	// 恢复路径只读取日志和目标摘要，不调用 provider、不申请新授权，也不重放任何写操作。
	for _, candidate := range pending {
		if err := ctx.Err(); err != nil {
			return eng.finishWithCause(StatusFailed, "canceled", "Recovery canceled before inspecting all pending writes.", err)
		}
		stateName, observedExists, observedSHA, reason := inspectRecoveryTarget(ctx, candidate)
		if _, err := eng.append(protocol.EventRecoveryRecorded, candidate.Call.CallID, protocol.RecoveryRecordedPayload{
			CallID:         candidate.Call.CallID,
			Tool:           candidate.Call.Tool,
			State:          stateName,
			WorkspaceRoot:  candidate.Call.WorkspaceRoot,
			TargetPath:     candidate.Call.TargetPath,
			TargetSHA256:   candidate.Call.TargetSHA256,
			ObservedExists: observedExists,
			ObservedSHA256: observedSHA,
			Reason:         reason,
		}); err != nil {
			return base, r.options.Redactor.Error(err)
		}
		if stateName == store.RecoveryAppliedWithoutReceipt {
			stats.appliedNoReceipt++
		} else {
			stats.outcomeUnknown++
		}
	}

	priorUnknown, priorApplied, priorIncomplete := attentionKinds(priorAttention)
	switch {
	case stats.outcomeUnknown > 0:
		return eng.finish(
			StatusNeedsAttention,
			store.RecoveryOutcomeUnknown,
			fmt.Sprintf("Recovery requires attention: %d write call(s) have unknown outcomes. No write was replayed.", stats.outcomeUnknown),
		)
	case stats.appliedNoReceipt > 0:
		return eng.finish(
			StatusNeedsAttention,
			store.RecoveryAppliedWithoutReceipt,
			fmt.Sprintf("Recovered %d write call(s) with missing receipts: target content already matched the prepared digest. No write was replayed.", stats.appliedNoReceipt),
		)
	case priorUnknown:
		return eng.finish(
			StatusNeedsAttention,
			store.RecoveryOutcomeUnknown,
			"Session still requires attention because a previous write has outcome_unknown. No write was replayed.",
		)
	case priorApplied:
		return eng.finish(
			StatusNeedsAttention,
			store.RecoveryAppliedWithoutReceipt,
			"Session still requires attention because a previous write is applied_without_receipt. No write was replayed.",
		)
	case priorIncomplete:
		return eng.finish(
			StatusNeedsAttention,
			protocol.OutcomeAppliedReceiptIncomplete,
			"Session still requires attention because a previous write is applied_receipt_incomplete. No write was replayed.",
		)
	default:
		return eng.finish(StatusCompleted, "", "No unresolved write calls to recover.")
	}
}

func inspectRecoveryTarget(ctx context.Context, candidate store.RecoveryCandidate) (string, bool, *string, string) {
	if candidate.Call == nil {
		return store.RecoveryOutcomeUnknown, false, nil, "prepared_call_missing"
	}
	workspaceRoot := candidate.Call.WorkspaceRoot
	if workspaceRoot == "" && candidate.Run != nil {
		workspaceRoot = candidate.Run.Workspace
	}
	if workspaceRoot == "" {
		return store.RecoveryOutcomeUnknown, false, nil, "workspace_unavailable"
	}
	workspace, err := tools.OpenWorkspace(workspaceRoot)
	if err != nil {
		return store.RecoveryOutcomeUnknown, false, nil, "workspace_unavailable"
	}
	defer workspace.Close()
	exists, digest, err := workspace.InspectTarget(ctx, candidate.Call.TargetPath)
	if err != nil {
		if errors.Is(err, tools.ErrNotRegularFile) {
			return store.RecoveryOutcomeUnknown, exists, nil, "target_not_regular_file"
		}
		return store.RecoveryOutcomeUnknown, exists, digest, "target_unavailable"
	}
	if exists && digest != nil && *digest == candidate.Call.TargetSHA256 {
		return store.RecoveryAppliedWithoutReceipt, true, digest, "target_matches_prepared_digest"
	}
	if !exists {
		return store.RecoveryOutcomeUnknown, false, nil, "target_missing"
	}
	return store.RecoveryOutcomeUnknown, exists, digest, "target_digest_differs"
}

func attentionKinds(calls []*store.CallState) (unknown bool, applied bool, incomplete bool) {
	for _, call := range calls {
		switch call.State {
		case store.RecoveryOutcomeUnknown:
			unknown = true
		case store.RecoveryAppliedWithoutReceipt:
			applied = true
		default:
			if call.Outcome == protocol.OutcomeAppliedReceiptIncomplete || call.ReceiptStatus == "incomplete" {
				incomplete = true
			}
		}
	}
	return unknown, applied, incomplete
}
