package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"agent-cli/internal/runtime"
)

func TestTerminalApproverCancellationUnblocksAndDenies(t *testing.T) {
	reader, writer := io.Pipe()
	t.Cleanup(func() {
		_ = writer.Close()
		_ = reader.Close()
	})
	var output bytes.Buffer
	approver := NewTerminalApprover(reader, &output)
	ctx, cancel := context.WithCancel(context.Background())

	type approvalResult struct {
		decision runtime.ApprovalDecision
		err      error
	}
	resultCh := make(chan approvalResult, 1)
	go func() {
		decision, err := approver.Approve(ctx, runtime.ApprovalRequest{
			CallID:        "call_write",
			WorkspaceRoot: "/tmp/workspace",
			RelativePath:  "note.txt",
			TargetBytes:   6,
		})
		resultCh <- approvalResult{decision: decision, err: err}
	}()

	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case result := <-resultCh:
		if result.err == nil || !errors.Is(result.err, context.Canceled) {
			t.Fatalf("approval error = %v, want context.Canceled", result.err)
		}
		if result.decision.Approved {
			t.Fatalf("canceled approval was approved: %+v", result.decision)
		}
		if !bytes.Contains(output.Bytes(), []byte("Approve this single write?")) {
			t.Fatalf("prompt was not written: %q", output.String())
		}
	case <-time.After(time.Second):
		t.Fatalf("TerminalApprover stayed blocked after context cancellation")
	}
}
