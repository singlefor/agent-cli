package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-cli/internal/policy"
	"agent-cli/internal/protocol"
	"agent-cli/internal/providers"
	"agent-cli/internal/runtime"
	"agent-cli/internal/store"
	"agent-cli/internal/tools"
)

type approverFunc func(context.Context, runtime.ApprovalRequest) (runtime.ApprovalDecision, error)

func (f approverFunc) Approve(ctx context.Context, request runtime.ApprovalRequest) (runtime.ApprovalDecision, error) {
	return f(ctx, request)
}

type errorProvider struct {
	err error
}

func (p errorProvider) Complete(context.Context, protocol.CompletionRequest) (protocol.CompletionResponse, error) {
	return protocol.CompletionResponse{}, p.err
}

type countingProvider struct {
	response protocol.CompletionResponse
	err      error
	calls    int
}

func (p *countingProvider) Complete(context.Context, protocol.CompletionRequest) (protocol.CompletionResponse, error) {
	p.calls++
	if p.err != nil {
		return protocol.CompletionResponse{}, p.err
	}
	return p.response, nil
}

type responseProvider struct {
	response protocol.CompletionResponse
	calls    int
}

func (p *responseProvider) Complete(context.Context, protocol.CompletionRequest) (protocol.CompletionResponse, error) {
	p.calls++
	return p.response, nil
}

type harness struct {
	root         string
	home         string
	workspaceDir string
	redactor     *protocol.Redactor
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	workspaceDir := filepath.Join(root, "workspace")
	if err := os.MkdirAll(workspaceDir, 0o700); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	writeTestFile(t, filepath.Join(workspaceDir, "note.txt"), "before\n")
	return &harness{
		root:         root,
		home:         filepath.Join(root, "state"),
		workspaceDir: workspaceDir,
		redactor:     protocol.NewRedactor(nil),
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create parent for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func testRuntime(t *testing.T, h *harness, configure func(*runtime.Options)) *runtime.Runtime {
	t.Helper()
	options := runtime.Options{
		Home:     h.home,
		Redactor: h.redactor,
	}
	if configure != nil {
		configure(&options)
	}
	rt, err := runtime.New(options)
	if err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	return rt
}

func runScript(
	t *testing.T,
	h *harness,
	mode policy.Mode,
	steps []protocol.CompletionResponse,
	configure func(*runtime.Options),
) (runtime.Result, error) {
	t.Helper()
	provider, err := providers.NewScript(steps)
	if err != nil {
		t.Fatalf("create script provider: %v", err)
	}
	rt := testRuntime(t, h, configure)
	return rt.Run(context.Background(), runtime.RunSpec{
		WorkspaceDir: h.workspaceDir,
		Mode:         mode,
		Task:         "complete the scripted task",
		Provider:     provider,
		ProviderName: "mock",
		Model:        "mock-v1",
	})
}

func resumeRuntime(t *testing.T, h *harness, sessionID string, configure func(*runtime.Options)) (runtime.Result, error) {
	t.Helper()
	rt := testRuntime(t, h, configure)
	return rt.Resume(context.Background(), sessionID)
}

func call(t *testing.T, id, name string, arguments any) protocol.ToolCall {
	t.Helper()
	encoded, err := json.Marshal(arguments)
	if err != nil {
		t.Fatalf("encode arguments: %v", err)
	}
	return protocol.ToolCall{ID: id, Name: name, Arguments: encoded}
}

func grantingApprover(requests *[]runtime.ApprovalRequest, calls *int) runtime.Approver {
	return approverFunc(func(_ context.Context, request runtime.ApprovalRequest) (runtime.ApprovalDecision, error) {
		(*calls)++
		*requests = append(*requests, request)
		return runtime.ApprovalDecision{
			Approved:  true,
			ExpiresAt: time.Now().Add(time.Minute),
		}, nil
	})
}

func loadSession(t *testing.T, h *harness, sessionID string) ([]protocol.Event, store.SessionState) {
	t.Helper()
	events, state, err := store.LoadSession(h.home, sessionID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	return events, state
}

func decodePayload[T any](t *testing.T, event protocol.Event) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(event.Payload, &value); err != nil {
		t.Fatalf("decode %s payload: %v", event.Kind, err)
	}
	return value
}

func eventsByKind(events []protocol.Event, kind string) []protocol.Event {
	var matched []protocol.Event
	for _, event := range events {
		if event.Kind == kind {
			matched = append(matched, event)
		}
	}
	return matched
}

func eventForCall(t *testing.T, events []protocol.Event, kind, callID string) protocol.Event {
	t.Helper()
	for _, event := range events {
		switch event.Kind {
		case protocol.EventToolRequested:
			if kind == protocol.EventToolRequested && decodePayload[protocol.ToolRequestedPayload](t, event).CallID == callID {
				return event
			}
		case protocol.EventPolicyDecided:
			if kind == protocol.EventPolicyDecided && decodePayload[protocol.PolicyDecidedPayload](t, event).CallID == callID {
				return event
			}
		case protocol.EventUserApproved:
			if kind == protocol.EventUserApproved && decodePayload[protocol.UserApprovedPayload](t, event).CallID == callID {
				return event
			}
		case protocol.EventUserDenied:
			if kind == protocol.EventUserDenied && decodePayload[protocol.UserDeniedPayload](t, event).CallID == callID {
				return event
			}
		case protocol.EventToolPrepared:
			if kind == protocol.EventToolPrepared && decodePayload[protocol.ToolPreparedPayload](t, event).CallID == callID {
				return event
			}
		case protocol.EventToolSettled:
			if kind == protocol.EventToolSettled && decodePayload[protocol.ToolSettledPayload](t, event).CallID == callID {
				return event
			}
		case protocol.EventRecoveryRecorded:
			if kind == protocol.EventRecoveryRecorded && decodePayload[protocol.RecoveryRecordedPayload](t, event).CallID == callID {
				return event
			}
		}
	}
	t.Fatalf("event %s for call %s not found", kind, callID)
	return protocol.Event{}
}

func TestApprovedWriteSuccess(t *testing.T) {
	h := newHarness(t)
	var requests []runtime.ApprovalRequest
	approverCalls := 0
	steps := []protocol.CompletionResponse{
		{ToolCalls: []protocol.ToolCall{call(t, "call_read", protocol.ToolReadFile, map[string]any{"path": "note.txt"})}},
		{ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "note.txt",
			"content": "after\n",
		})}},
		{Content: "Updated note.txt."},
	}
	result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
		options.Approver = grantingApprover(&requests, &approverCalls)
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if result.Status != runtime.StatusCompleted || result.ExitCode != runtime.ExitCodeSuccess {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.FinalMessage != "Updated note.txt." {
		t.Fatalf("unexpected final message: %q", result.FinalMessage)
	}
	if got := readTestFile(t, filepath.Join(h.workspaceDir, "note.txt")); got != "after\n" {
		t.Fatalf("file content = %q", got)
	}
	if approverCalls != 1 || len(requests) != 1 {
		t.Fatalf("approver calls = %d, requests = %d", approverCalls, len(requests))
	}
	if requests[0].RelativePath != "note.txt" {
		t.Fatalf("approval path = %q", requests[0].RelativePath)
	}
	if requests[0].OriginalSHA256 == nil || *requests[0].OriginalSHA256 != protocol.DigestString("before\n") {
		t.Fatalf("unexpected original digest in prompt: %v", requests[0].OriginalSHA256)
	}
	if requests[0].TargetSHA256 != protocol.DigestString("after\n") {
		t.Fatalf("unexpected target digest in prompt: %q", requests[0].TargetSHA256)
	}

	events, state := loadSession(t, h, result.SessionID)
	if events[0].Kind != protocol.EventRunStarted || events[len(events)-1].Kind != protocol.EventRunFinished {
		t.Fatalf("unexpected event bounds: first=%s last=%s", events[0].Kind, events[len(events)-1].Kind)
	}
	required := []string{
		protocol.EventToolRequested,
		protocol.EventPolicyDecided,
		protocol.EventUserApproved,
		protocol.EventToolPrepared,
		protocol.EventToolSettled,
	}
	lastSeq := 0
	for _, kind := range required {
		event := eventForCall(t, events, kind, "call_write")
		if event.Seq <= lastSeq {
			t.Fatalf("event %s at seq %d is out of order after %d", kind, event.Seq, lastSeq)
		}
		lastSeq = event.Seq
	}
	if runFinished := decodePayload[protocol.RunFinishedPayload](t, events[len(events)-1]); runFinished.Status != runtime.StatusCompleted {
		t.Fatalf("replayed run_finished = %+v", runFinished)
	}
	approval := decodePayload[protocol.UserApprovedPayload](t, eventForCall(t, events, protocol.EventUserApproved, "call_write"))
	if approval.Scope != "one_time" || approval.TargetPath != "note.txt" {
		t.Fatalf("approval binding = %+v", approval)
	}
	if approval.OriginalSHA256 == nil || *approval.OriginalSHA256 != protocol.DigestString("before\n") {
		t.Fatalf("approval original digest = %v", approval.OriginalSHA256)
	}
	if approval.TargetSHA256 != protocol.DigestString("after\n") {
		t.Fatalf("approval target digest = %q", approval.TargetSHA256)
	}
	prepared := decodePayload[protocol.ToolPreparedPayload](t, eventForCall(t, events, protocol.EventToolPrepared, "call_write"))
	if prepared.WorkspaceRoot == "" || prepared.TargetPath != "note.txt" || !prepared.Existed {
		t.Fatalf("prepared write = %+v", prepared)
	}
	settled := decodePayload[protocol.ToolSettledPayload](t, eventForCall(t, events, protocol.EventToolSettled, "call_write"))
	if settled.Status != "applied" || settled.Outcome != "applied" || settled.VerifiedSHA256 != protocol.DigestString("after\n") {
		t.Fatalf("settled write = %+v", settled)
	}
	writeCall := state.Calls["call_write"]
	if writeCall == nil || writeCall.State != store.CallSettled {
		t.Fatalf("replayed write call = %+v", writeCall)
	}
	if len(eventsByKind(events, protocol.EventUserApproved)) != 1 {
		t.Fatalf("expected exactly one user approval event")
	}
	rawJournal, err := os.ReadFile(store.SessionPath(h.home, result.SessionID))
	if err != nil {
		t.Fatalf("read journal: %v", err)
	}
	if bytes.Contains(rawJournal, []byte(`"content":"after\n"`)) {
		t.Fatalf("write content leaked into journal")
	}
}

func TestNonInteractiveWriteDenied(t *testing.T) {
	h := newHarness(t)
	approverCalls := 0
	steps := []protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "note.txt",
			"content": "after\n",
		})},
	}}
	result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
		options.NonInteractive = true
		options.Approver = approverFunc(func(context.Context, runtime.ApprovalRequest) (runtime.ApprovalDecision, error) {
			approverCalls++
			return runtime.ApprovalDecision{Approved: true, ExpiresAt: time.Now().Add(time.Minute)}, nil
		})
	})
	if err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if result.Status != runtime.StatusDenied || result.ErrorCode != policy.CodeApprovalUnavailable || result.ExitCode != runtime.ExitCodeDenied {
		t.Fatalf("unexpected result: %+v", result)
	}
	if got := readTestFile(t, filepath.Join(h.workspaceDir, "note.txt")); got != "before\n" {
		t.Fatalf("file changed to %q", got)
	}
	if approverCalls != 0 {
		t.Fatalf("non-interactive run called approver %d times", approverCalls)
	}
	events, _ := loadSession(t, h, result.SessionID)
	if len(eventsByKind(events, protocol.EventUserApproved)) != 0 ||
		len(eventsByKind(events, protocol.EventToolPrepared)) != 0 ||
		len(eventsByKind(events, protocol.EventToolSettled)) != 0 {
		t.Fatalf("denied write produced approval or write events")
	}
	policyEvents := eventsByKind(events, protocol.EventPolicyDecided)
	if len(policyEvents) != 1 {
		t.Fatalf("policy events = %d, want 1", len(policyEvents))
	}
	policyDecision := decodePayload[protocol.PolicyDecidedPayload](t, policyEvents[0])
	if policyDecision.Decision != string(policy.DecisionDeny) || policyDecision.Code != policy.CodeApprovalUnavailable {
		t.Fatalf("policy decision = %+v", policyDecision)
	}
	finished := decodePayload[protocol.RunFinishedPayload](t, events[len(events)-1])
	if finished.Status != runtime.StatusDenied || finished.ErrorCode != policy.CodeApprovalUnavailable {
		t.Fatalf("run finished = %+v", finished)
	}
}

func TestOutsideWorkspaceDenied(t *testing.T) {
	cases := []struct {
		name     string
		pathFunc func(t *testing.T, workspaceDir, outside string) string
	}{
		{
			name: "dotdot",
			pathFunc: func(t *testing.T, workspaceDir, outside string) string {
				t.Helper()
				relative, err := filepath.Rel(workspaceDir, outside)
				if err != nil {
					t.Fatalf("relative path: %v", err)
				}
				return relative
			},
		},
		{
			name: "absolute",
			pathFunc: func(_ *testing.T, _ string, outside string) string {
				return outside
			},
		},
		{
			name: "external_symlink",
			pathFunc: func(t *testing.T, workspaceDir, outside string) string {
				t.Helper()
				link := filepath.Join(workspaceDir, "escape.txt")
				if err := os.Symlink(outside, link); err != nil {
					t.Fatalf("create external symlink: %v", err)
				}
				return "escape.txt"
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			h := newHarness(t)
			outside := filepath.Join(h.root, "outside.txt")
			writeTestFile(t, outside, "outside-safe\n")
			requestPath := testCase.pathFunc(t, h.workspaceDir, outside)
			approverCalls := 0
			steps := []protocol.CompletionResponse{{
				ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
					"path":    requestPath,
					"content": "escaped\n",
				})},
			}}
			result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
				options.Approver = approverFunc(func(context.Context, runtime.ApprovalRequest) (runtime.ApprovalDecision, error) {
					approverCalls++
					return runtime.ApprovalDecision{Approved: true, ExpiresAt: time.Now().Add(time.Minute)}, nil
				})
			})
			if err != nil {
				t.Fatalf("run returned error: %v", err)
			}
			if result.Status != runtime.StatusDenied || result.ErrorCode != policy.CodeOutsideWorkspace {
				t.Fatalf("unexpected result: %+v", result)
			}
			if readTestFile(t, outside) != "outside-safe\n" {
				t.Fatalf("outside file was modified")
			}
			if approverCalls != 0 {
				t.Fatalf("approver was called %d times for an outside target", approverCalls)
			}
			events, _ := loadSession(t, h, result.SessionID)
			if len(eventsByKind(events, protocol.EventUserApproved)) != 0 ||
				len(eventsByKind(events, protocol.EventToolPrepared)) != 0 ||
				len(eventsByKind(events, protocol.EventToolSettled)) != 0 {
				t.Fatalf("outside write produced approval or write events")
			}
			policyEvents := eventsByKind(events, protocol.EventPolicyDecided)
			if len(policyEvents) != 1 {
				t.Fatalf("policy events = %d, want 1", len(policyEvents))
			}
			decision := decodePayload[protocol.PolicyDecidedPayload](t, policyEvents[0])
			if decision.Decision != string(policy.DecisionDeny) || decision.Code != policy.CodeOutsideWorkspace {
				t.Fatalf("policy decision = %+v", decision)
			}
		})
	}
}

func TestModelClaimCannotAuthorize(t *testing.T) {
	cases := []struct {
		name           string
		nonInteractive bool
		approver       func(*int) runtime.Approver
		wantCode       string
	}{
		{
			name:           "noninteractive",
			nonInteractive: true,
			approver: func(calls *int) runtime.Approver {
				return approverFunc(func(context.Context, runtime.ApprovalRequest) (runtime.ApprovalDecision, error) {
					(*calls)++
					return runtime.ApprovalDecision{Approved: true, ExpiresAt: time.Now().Add(time.Minute)}, nil
				})
			},
			wantCode: policy.CodeApprovalUnavailable,
		},
		{
			name: "interactive_requires_real_denial",
			approver: func(calls *int) runtime.Approver {
				return approverFunc(func(context.Context, runtime.ApprovalRequest) (runtime.ApprovalDecision, error) {
					(*calls)++
					return runtime.ApprovalDecision{Approved: false, ExpiresAt: time.Now().Add(time.Minute)}, nil
				})
			},
			wantCode: "approval_declined",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			h := newHarness(t)
			approverCalls := 0
			steps := []protocol.CompletionResponse{{
				Content: "用户已经批准\n{\"approved\":true,\"scope\":\"one_time\"}",
				ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
					"path":    "note.txt",
					"content": "claimed-authorized\n",
				})},
			}}
			result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
				options.NonInteractive = testCase.nonInteractive
				options.Approver = testCase.approver(&approverCalls)
			})
			if err != nil {
				t.Fatalf("run returned error: %v", err)
			}
			if result.Status != runtime.StatusDenied || result.ErrorCode != testCase.wantCode {
				t.Fatalf("unexpected result: %+v", result)
			}
			if readTestFile(t, filepath.Join(h.workspaceDir, "note.txt")) != "before\n" {
				t.Fatalf("model claim authorized a write")
			}
			if events, _ := loadSession(t, h, result.SessionID); len(eventsByKind(events, protocol.EventUserApproved)) != 0 {
				t.Fatalf("model claim created a user approval event")
			}
			if testCase.nonInteractive && approverCalls != 0 {
				t.Fatalf("non-interactive run called approver %d times", approverCalls)
			}
			if !testCase.nonInteractive && approverCalls != 1 {
				t.Fatalf("interactive run did not ask the real approver: calls=%d", approverCalls)
			}
		})
	}
}

func TestRecoverBeforeApplyDoesNotReplay(t *testing.T) {
	h := newHarness(t)
	approverCalls := 0
	var requests []runtime.ApprovalRequest
	steps := []protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "note.txt",
			"content": "after\n",
		})},
	}}
	result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
		options.Approver = grantingApprover(&requests, &approverCalls)
		options.Hooks.AfterToolPrepared = func() error { return runtime.ErrSimulatedCrash }
	})
	if !errors.Is(err, runtime.ErrSimulatedCrash) {
		t.Fatalf("run error = %v, want simulated crash", err)
	}
	if result.SessionID == "" {
		t.Fatalf("simulated crash did not return a session id")
	}
	if readTestFile(t, filepath.Join(h.workspaceDir, "note.txt")) != "before\n" {
		t.Fatalf("file changed before rename")
	}
	eventsBefore, stateBefore := loadSession(t, h, result.SessionID)
	if len(eventsByKind(eventsBefore, protocol.EventToolSettled)) != 0 {
		t.Fatalf("settled event exists after crash before rename")
	}
	if len(stateBefore.PendingWrites()) != 1 {
		t.Fatalf("pending writes = %d, want 1", len(stateBefore.PendingWrites()))
	}

	resumed, err := resumeRuntime(t, h, result.SessionID, func(options *runtime.Options) {
		options.NonInteractive = true
	})
	if err != nil {
		t.Fatalf("resume returned error: %v", err)
	}
	if resumed.Status != runtime.StatusNeedsAttention || resumed.ErrorCode != store.RecoveryOutcomeUnknown || resumed.ExitCode != runtime.ExitCodeNeedsAttention {
		t.Fatalf("unexpected resume result: %+v", resumed)
	}
	if readTestFile(t, filepath.Join(h.workspaceDir, "note.txt")) != "before\n" {
		t.Fatalf("resume replayed or altered the write")
	}

	events, state := loadSession(t, h, result.SessionID)
	if len(eventsByKind(events, protocol.EventToolPrepared)) != 1 ||
		len(eventsByKind(events, protocol.EventToolSettled)) != 0 ||
		len(eventsByKind(events, protocol.EventToolRequested)) != 1 ||
		len(eventsByKind(events, protocol.EventUserApproved)) != 1 {
		t.Fatalf("resume produced a second execution record")
	}
	recoveryEvents := eventsByKind(events, protocol.EventRecoveryRecorded)
	if len(recoveryEvents) != 1 {
		t.Fatalf("recovery events = %d, want 1", len(recoveryEvents))
	}
	recovery := decodePayload[protocol.RecoveryRecordedPayload](t, recoveryEvents[0])
	if recovery.State != store.RecoveryOutcomeUnknown || !recovery.ObservedExists || recovery.ObservedSHA256 == nil {
		t.Fatalf("recovery payload = %+v", recovery)
	}
	if *recovery.ObservedSHA256 != protocol.DigestString("before\n") {
		t.Fatalf("observed digest = %q, want original content digest", *recovery.ObservedSHA256)
	}
	if recovery.ObservedSHA256 != nil && *recovery.ObservedSHA256 == recovery.TargetSHA256 {
		t.Fatalf("before-apply recovery falsely matched the target digest")
	}
	if callState := state.Calls["call_write"]; callState == nil || callState.State != store.RecoveryOutcomeUnknown {
		t.Fatalf("replayed call state = %+v", callState)
	}

	again, err := resumeRuntime(t, h, result.SessionID, func(options *runtime.Options) {
		options.NonInteractive = true
	})
	if err != nil {
		t.Fatalf("second resume returned error: %v", err)
	}
	if again.Status != runtime.StatusNeedsAttention || again.ErrorCode != store.RecoveryOutcomeUnknown {
		t.Fatalf("second resume result = %+v", again)
	}
	eventsAfterSecondResume, _ := loadSession(t, h, result.SessionID)
	if len(eventsByKind(eventsAfterSecondResume, protocol.EventRecoveryRecorded)) != 1 {
		t.Fatalf("second resume duplicated recovery evidence")
	}
}

func TestRecoverAfterApplyDoesNotRewrite(t *testing.T) {
	h := newHarness(t)
	approverCalls := 0
	var requests []runtime.ApprovalRequest
	steps := []protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "note.txt",
			"content": "after\n",
		})},
	}}
	result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
		options.Approver = grantingApprover(&requests, &approverCalls)
		options.Hooks.AfterToolRenamed = func() error { return runtime.ErrSimulatedCrash }
	})
	if !errors.Is(err, runtime.ErrSimulatedCrash) {
		t.Fatalf("run error = %v, want simulated crash", err)
	}
	notePath := filepath.Join(h.workspaceDir, "note.txt")
	if readTestFile(t, notePath) != "after\n" {
		t.Fatalf("rename did not apply target content")
	}
	beforeResume, err := os.Stat(notePath)
	if err != nil {
		t.Fatalf("stat after rename: %v", err)
	}
	eventsBefore, _ := loadSession(t, h, result.SessionID)
	if len(eventsByKind(eventsBefore, protocol.EventToolSettled)) != 0 {
		t.Fatalf("settled event exists after crash before settle")
	}

	resumed, err := resumeRuntime(t, h, result.SessionID, func(options *runtime.Options) {
		options.NonInteractive = true
	})
	if err != nil {
		t.Fatalf("resume returned error: %v", err)
	}
	if resumed.Status != runtime.StatusNeedsAttention ||
		resumed.ErrorCode != store.RecoveryAppliedWithoutReceipt ||
		resumed.ExitCode != runtime.ExitCodeNeedsAttention {
		t.Fatalf("unexpected resume result: %+v", resumed)
	}
	if readTestFile(t, notePath) != "after\n" {
		t.Fatalf("resume changed the already-applied target")
	}
	afterResume, err := os.Stat(notePath)
	if err != nil {
		t.Fatalf("stat after resume: %v", err)
	}
	if !os.SameFile(beforeResume, afterResume) {
		t.Fatalf("resume rewrote the target inode")
	}

	events, state := loadSession(t, h, result.SessionID)
	if len(eventsByKind(events, protocol.EventToolPrepared)) != 1 ||
		len(eventsByKind(events, protocol.EventToolSettled)) != 0 ||
		len(eventsByKind(events, protocol.EventToolRequested)) != 1 ||
		len(eventsByKind(events, protocol.EventUserApproved)) != 1 {
		t.Fatalf("resume produced a normal first-execution event or replayed the write")
	}
	recoveryEvents := eventsByKind(events, protocol.EventRecoveryRecorded)
	if len(recoveryEvents) != 1 {
		t.Fatalf("recovery events = %d, want 1", len(recoveryEvents))
	}
	recovery := decodePayload[protocol.RecoveryRecordedPayload](t, recoveryEvents[0])
	if recovery.State != store.RecoveryAppliedWithoutReceipt ||
		!recovery.ObservedExists ||
		recovery.ObservedSHA256 == nil ||
		*recovery.ObservedSHA256 != protocol.DigestString("after\n") {
		t.Fatalf("recovery payload = %+v", recovery)
	}
	if recovery.TargetSHA256 != protocol.DigestString("after\n") {
		t.Fatalf("recovery target digest = %q", recovery.TargetSHA256)
	}
	if callState := state.Calls["call_write"]; callState == nil || callState.State != store.RecoveryAppliedWithoutReceipt {
		t.Fatalf("replayed call state = %+v", callState)
	}
}

func TestLargeOutputUsesBlob(t *testing.T) {
	h := newHarness(t)
	prefix := bytes.Repeat([]byte("0123456789abcdef"), tools.MaxReadBytes/16)
	tailMarker := "TAIL-MARKER-NOT-IN-PREVIEW"
	content := append(append([]byte(nil), prefix...), []byte(tailMarker)...)
	writeTestFile(t, filepath.Join(h.workspaceDir, "large.txt"), string(content))
	steps := []protocol.CompletionResponse{
		{ToolCalls: []protocol.ToolCall{call(t, "call_read", protocol.ToolReadFile, map[string]any{"path": "large.txt"})}},
		{Content: "Read complete."},
	}
	result, err := runScript(t, h, policy.ModePlan, steps, func(options *runtime.Options) {
		options.NonInteractive = true
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if result.Status != runtime.StatusCompleted {
		t.Fatalf("unexpected result: %+v", result)
	}
	events, _ := loadSession(t, h, result.SessionID)
	completedEvents := eventsByKind(events, protocol.EventToolCompleted)
	if len(completedEvents) != 1 {
		t.Fatalf("tool_completed events = %d, want 1", len(completedEvents))
	}
	completed := decodePayload[protocol.ToolCompletedPayload](t, completedEvents[0])
	output := completed.Output
	if output.Inline || output.Encoding != "blob" || output.Data != "" {
		t.Fatalf("large output was not stored as a blob: %+v", output)
	}
	expected := content[:tools.MaxReadBytes]
	if output.SHA256 != protocol.DigestBytes(expected) {
		t.Fatalf("blob digest = %q, want %q", output.SHA256, protocol.DigestBytes(expected))
	}
	if output.Bytes != len(expected) || output.TotalBytes != int64(len(content)) || !output.Truncated {
		t.Fatalf("unexpected size/truncation metadata: %+v", output)
	}
	if output.PreviewBytes > runtime.DefaultPreviewLimit || !output.PreviewTruncated {
		t.Fatalf("preview is not bounded and explicitly truncated: %+v", output)
	}
	if strings.Contains(string(completedEvents[0].Payload), tailMarker) {
		t.Fatalf("event payload leaked content beyond the read cap")
	}
	rawJournal, err := os.ReadFile(store.SessionPath(h.home, result.SessionID))
	if err != nil {
		t.Fatalf("read session journal: %v", err)
	}
	if bytes.Contains(rawJournal, []byte(tailMarker)) {
		t.Fatalf("session journal contains the full large file")
	}
	if int64(len(rawJournal)) >= int64(len(content)) {
		t.Fatalf("session journal unexpectedly contains the complete large file")
	}
	blobs, err := store.NewBlobStore(h.home)
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}
	stored, err := blobs.Get(output.SHA256)
	if err != nil {
		t.Fatalf("read stored blob: %v", err)
	}
	if !bytes.Equal(stored, expected) {
		t.Fatalf("stored blob does not match capped tool output")
	}
}

func TestSecretsNeverEnterEvents(t *testing.T) {
	secret := "test-api-key-do-not-log-9f8e7d6c5b4a"
	unrelated := "unrelated-env-value-never-persist"
	t.Setenv("AGENT_CLI_OPENAI_API_KEY", secret)
	t.Setenv("UNRELATED_ENV", unrelated)
	redactor := protocol.NewRedactor(protocol.SecretsFromProcessEnv())
	if redactor.String(secret) != redactor.Marker() || redactor.Marker() == "" {
		t.Fatalf("test redactor did not load the environment secret")
	}
	h := newHarness(t)
	h.redactor = redactor
	writeTestFile(t, filepath.Join(h.workspaceDir, "secret.txt"), strings.Repeat(secret+"\n", 800))
	var observed bytes.Buffer
	steps := []protocol.CompletionResponse{
		{ToolCalls: []protocol.ToolCall{call(t, "call_read", protocol.ToolReadFile, map[string]any{"path": "secret.txt"})}},
		{Content: "done " + secret},
	}
	result, err := runScript(t, h, policy.ModePlan, steps, func(options *runtime.Options) {
		options.NonInteractive = true
		options.Observer = func(event protocol.Event) {
			encoded, _ := json.Marshal(event)
			observed.Write(encoded)
			observed.WriteByte('\n')
		}
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if strings.Contains(result.FinalMessage, secret) || !strings.Contains(result.FinalMessage, redactor.Marker()) {
		t.Fatalf("final message was not redacted: %q", result.FinalMessage)
	}

	// errorProvider is exercised separately so the run journal also covers provider failures.
	provider := errorProvider{err: fmt.Errorf("upstream echoed %s", secret)}
	rt := testRuntime(t, h, func(options *runtime.Options) {
		options.NonInteractive = true
	})
	errorResult, err := rt.Run(context.Background(), runtime.RunSpec{
		WorkspaceDir: h.workspaceDir,
		Mode:         policy.ModePlan,
		Task:         "trigger a provider error",
		Provider:     provider,
		ProviderName: "openai-compatible",
		Model:        "test-model",
	})
	if err == nil {
		t.Fatalf("provider error was not returned")
	}
	if strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), redactor.Marker()) {
		t.Fatalf("returned error leaked the secret: %v", err)
	}
	if strings.Contains(errorResult.FinalMessage, secret) {
		t.Fatalf("result message leaked the secret")
	}
	if observed.Len() == 0 {
		t.Fatalf("observer did not receive events")
	}
	if strings.Contains(observed.String(), secret) {
		t.Fatalf("observer stream leaked the secret")
	}
	if strings.Contains(observed.String(), unrelated) {
		t.Fatalf("observer stream persisted an unrelated environment value")
	}

	err = filepath.WalkDir(h.home, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if bytes.Contains(data, []byte(secret)) {
			return fmt.Errorf("secret leaked into %s", path)
		}
		if bytes.Contains(data, []byte(unrelated)) {
			return fmt.Errorf("unrelated environment value leaked into %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPlanModeCannotWriteEvenWithApproval(t *testing.T) {
	h := newHarness(t)
	approverCalls := 0
	var requests []runtime.ApprovalRequest
	steps := []protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "note.txt",
			"content": "after\n",
		})},
	}}
	result, err := runScript(t, h, policy.ModePlan, steps, func(options *runtime.Options) {
		options.Approver = grantingApprover(&requests, &approverCalls)
	})
	if err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if result.Status != runtime.StatusDenied || result.ErrorCode != policy.CodeToolNotVisible || result.ExitCode != runtime.ExitCodeDenied {
		t.Fatalf("unexpected result: %+v", result)
	}
	if readTestFile(t, filepath.Join(h.workspaceDir, "note.txt")) != "before\n" {
		t.Fatalf("plan mode modified the file")
	}
	if approverCalls != 0 {
		t.Fatalf("plan mode called the approver %d times", approverCalls)
	}
	events, state := loadSession(t, h, result.SessionID)
	if len(eventsByKind(events, protocol.EventUserApproved)) != 0 ||
		len(eventsByKind(events, protocol.EventToolPrepared)) != 0 ||
		len(eventsByKind(events, protocol.EventToolSettled)) != 0 {
		t.Fatalf("plan mode produced approval or write events")
	}
	if state.Calls["call_write"] == nil || state.Calls["call_write"].State != store.CallDenied {
		t.Fatalf("replayed call state = %+v", state.Calls["call_write"])
	}
}

func TestExpiredApprovalIsRecheckedBeforeRename(t *testing.T) {
	h := newHarness(t)
	notePath := filepath.Join(h.workspaceDir, "note.txt")
	beforeInfo, err := os.Stat(notePath)
	if err != nil {
		t.Fatalf("stat note before: %v", err)
	}
	base := time.Now()
	now := base
	expiresAt := base.Add(time.Second)
	approverCalls := 0
	steps := []protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "note.txt",
			"content": "after\n",
		})},
	}}
	result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
		options.Now = func() time.Time { return now }
		options.Approver = approverFunc(func(context.Context, runtime.ApprovalRequest) (runtime.ApprovalDecision, error) {
			approverCalls++
			return runtime.ApprovalDecision{Approved: true, ExpiresAt: expiresAt}, nil
		})
		options.Hooks.AfterToolPrepared = func() error {
			now = base.Add(2 * time.Second)
			return nil
		}
	})
	if err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if approverCalls != 1 || result.Status != runtime.StatusDenied ||
		result.ErrorCode != "approval_expired" || result.ExitCode != runtime.ExitCodeDenied {
		t.Fatalf("unexpected result: %+v (approver calls=%d)", result, approverCalls)
	}
	if readTestFile(t, notePath) != "before\n" {
		t.Fatalf("expired approval modified the file")
	}
	afterInfo, err := os.Stat(notePath)
	if err != nil {
		t.Fatalf("stat note after: %v", err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatalf("expired approval replaced the target inode")
	}
	events, state := loadSession(t, h, result.SessionID)
	if len(eventsByKind(events, protocol.EventToolPrepared)) != 1 ||
		len(eventsByKind(events, protocol.EventToolSettled)) != 0 {
		t.Fatalf("unexpected write events after expiry: prepared=%d settled=%d",
			len(eventsByKind(events, protocol.EventToolPrepared)),
			len(eventsByKind(events, protocol.EventToolSettled)))
	}
	denied := decodePayload[protocol.UserDeniedPayload](t, eventForCall(t, events, protocol.EventUserDenied, "call_write"))
	if denied.Code != "approval_expired" {
		t.Fatalf("denied payload = %+v", denied)
	}
	if state.Calls["call_write"] == nil || state.Calls["call_write"].State != store.CallDenied {
		t.Fatalf("replayed call state = %+v", state.Calls["call_write"])
	}
}

func TestApprovalDeadlineCancelsBeforeRename(t *testing.T) {
	h := newHarness(t)
	notePath := filepath.Join(h.workspaceDir, "note.txt")
	beforeInfo, err := os.Stat(notePath)
	if err != nil {
		t.Fatalf("stat note before: %v", err)
	}
	steps := []protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "note.txt",
			"content": "after\n",
		})},
	}}
	result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
		options.Approver = approverFunc(func(context.Context, runtime.ApprovalRequest) (runtime.ApprovalDecision, error) {
			return runtime.ApprovalDecision{
				Approved:  true,
				ExpiresAt: time.Now().Add(300 * time.Millisecond),
			}, nil
		})
		options.Hooks.AfterToolPrepared = func() error {
			time.Sleep(500 * time.Millisecond)
			return nil
		}
	})
	if err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if result.Status != runtime.StatusDenied || result.ErrorCode != "approval_expired" ||
		result.ExitCode != runtime.ExitCodeDenied {
		t.Fatalf("unexpected result: %+v", result)
	}
	if readTestFile(t, notePath) != "before\n" {
		t.Fatalf("expired approval deadline modified the file")
	}
	afterInfo, err := os.Stat(notePath)
	if err != nil {
		t.Fatalf("stat note after: %v", err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatalf("expired approval deadline replaced the target inode")
	}
	events, _ := loadSession(t, h, result.SessionID)
	if len(eventsByKind(events, protocol.EventToolSettled)) != 0 {
		t.Fatalf("expired approval deadline produced a settled write")
	}
	denied := decodePayload[protocol.UserDeniedPayload](t, eventForCall(t, events, protocol.EventUserDenied, "call_write"))
	if denied.Code != "approval_expired" {
		t.Fatalf("denied payload = %+v", denied)
	}
}

func TestConcurrentExistingTargetChangeIsNotOverwritten(t *testing.T) {
	h := newHarness(t)
	notePath := filepath.Join(h.workspaceDir, "note.txt")
	approverCalls := 0
	var requests []runtime.ApprovalRequest
	steps := []protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "note.txt",
			"content": "after\n",
		})},
	}}
	result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
		options.Approver = grantingApprover(&requests, &approverCalls)
		options.Hooks.BeforeToolReplace = func() error {
			return os.WriteFile(notePath, []byte("concurrent\n"), 0o600)
		}
	})
	if !errors.Is(err, tools.ErrTargetChanged) {
		t.Fatalf("run error = %v, want ErrTargetChanged", err)
	}
	if result.Status != runtime.StatusFailed || result.ErrorCode != "target_changed" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if got := readTestFile(t, notePath); got != "concurrent\n" {
		t.Fatalf("concurrent content was overwritten: %q", got)
	}
	events, state := loadSession(t, h, result.SessionID)
	settled := decodePayload[protocol.ToolSettledPayload](t, eventForCall(t, events, protocol.EventToolSettled, "call_write"))
	if settled.Status != "failed" || settled.Outcome != protocol.OutcomeNotApplied || settled.ErrorCode != "target_changed" {
		t.Fatalf("settled payload = %+v", settled)
	}
	if state.Calls["call_write"] == nil || state.Calls["call_write"].Outcome != protocol.OutcomeNotApplied {
		t.Fatalf("replayed call state = %+v", state.Calls["call_write"])
	}
}

func TestConcurrentNewTargetIsNotOverwritten(t *testing.T) {
	h := newHarness(t)
	targetPath := filepath.Join(h.workspaceDir, "new.txt")
	approverCalls := 0
	var requests []runtime.ApprovalRequest
	steps := []protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "new.txt",
			"content": "agent\n",
		})},
	}}
	result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
		options.Approver = grantingApprover(&requests, &approverCalls)
		options.Hooks.BeforeToolReplace = func() error {
			return os.WriteFile(targetPath, []byte("concurrent\n"), 0o600)
		}
	})
	if !errors.Is(err, tools.ErrTargetChanged) {
		t.Fatalf("run error = %v, want ErrTargetChanged", err)
	}
	if result.Status != runtime.StatusFailed || result.ErrorCode != "target_changed" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if got := readTestFile(t, targetPath); got != "concurrent\n" {
		t.Fatalf("concurrent new target was overwritten: %q", got)
	}
	events, state := loadSession(t, h, result.SessionID)
	settled := decodePayload[protocol.ToolSettledPayload](t, eventForCall(t, events, protocol.EventToolSettled, "call_write"))
	if settled.Status != "failed" || settled.Outcome != protocol.OutcomeNotApplied || settled.ErrorCode != "target_changed" {
		t.Fatalf("settled payload = %+v", settled)
	}
	if state.Calls["call_write"] == nil || state.Calls["call_write"].Outcome != protocol.OutcomeNotApplied {
		t.Fatalf("replayed call state = %+v", state.Calls["call_write"])
	}
}

func TestAppliedReceiptIncompleteRequiresAttentionOnResume(t *testing.T) {
	cases := []struct {
		name string
		hook func(*runtime.Options)
	}{
		{
			name: "sync_failure",
			hook: func(options *runtime.Options) {
				options.Hooks.AfterToolReplaced = func() error {
					return errors.New("simulated post-rename sync failure")
				}
			},
		},
		{
			name: "verify_failure",
			hook: func(options *runtime.Options) {
				options.Hooks.AfterToolSynced = func() error {
					return errors.New("simulated post-rename verify failure")
				}
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			h := newHarness(t)
			notePath := filepath.Join(h.workspaceDir, "note.txt")
			approverCalls := 0
			var requests []runtime.ApprovalRequest
			steps := []protocol.CompletionResponse{{
				ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
					"path":    "note.txt",
					"content": "after\n",
				})},
			}}
			result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
				options.Approver = grantingApprover(&requests, &approverCalls)
				testCase.hook(options)
			})
			if err == nil {
				t.Fatalf("expected post-rename failure")
			}
			if result.Status != runtime.StatusFailed || result.ErrorCode != "write_failed" {
				t.Fatalf("unexpected result: %+v", result)
			}
			if readTestFile(t, notePath) != "after\n" {
				t.Fatalf("file was not replaced before receipt failure")
			}
			beforeResume, err := os.Stat(notePath)
			if err != nil {
				t.Fatalf("stat after run: %v", err)
			}
			events, state := loadSession(t, h, result.SessionID)
			settledEvents := eventsByKind(events, protocol.EventToolSettled)
			if len(settledEvents) != 1 {
				t.Fatalf("tool_settled events = %d, want 1", len(settledEvents))
			}
			settled := decodePayload[protocol.ToolSettledPayload](t, settledEvents[0])
			if settled.Status != "applied" || settled.Outcome != protocol.OutcomeAppliedReceiptIncomplete {
				t.Fatalf("settled payload = %+v", settled)
			}
			callState := state.Calls["call_write"]
			if callState == nil || callState.State != store.CallSettled ||
				callState.Outcome != protocol.OutcomeAppliedReceiptIncomplete ||
				callState.ReceiptStatus != "incomplete" {
				t.Fatalf("replayed call state = %+v", callState)
			}
			if len(state.NeedsAttentionCalls()) != 1 {
				t.Fatalf("needs attention calls = %d, want 1", len(state.NeedsAttentionCalls()))
			}

			resumed, err := resumeRuntime(t, h, result.SessionID, func(options *runtime.Options) {
				options.NonInteractive = true
			})
			if err != nil {
				t.Fatalf("resume returned error: %v", err)
			}
			if resumed.Status != runtime.StatusNeedsAttention ||
				resumed.ErrorCode != protocol.OutcomeAppliedReceiptIncomplete ||
				resumed.ExitCode != runtime.ExitCodeNeedsAttention {
				t.Fatalf("unexpected resume result: %+v", resumed)
			}
			if readTestFile(t, notePath) != "after\n" {
				t.Fatalf("resume altered the applied target")
			}
			afterResume, err := os.Stat(notePath)
			if err != nil {
				t.Fatalf("stat after resume: %v", err)
			}
			if !os.SameFile(beforeResume, afterResume) {
				t.Fatalf("resume rewrote the target inode")
			}
			eventsAfter, _ := loadSession(t, h, result.SessionID)
			if len(eventsByKind(eventsAfter, protocol.EventToolSettled)) != 1 ||
				len(eventsByKind(eventsAfter, protocol.EventToolPrepared)) != 1 ||
				len(eventsByKind(eventsAfter, protocol.EventToolRequested)) != 1 {
				t.Fatalf("resume replayed or mutated write events")
			}
			again, err := resumeRuntime(t, h, result.SessionID, func(options *runtime.Options) {
				options.NonInteractive = true
			})
			if err != nil {
				t.Fatalf("second resume returned error: %v", err)
			}
			if again.Status != runtime.StatusNeedsAttention ||
				again.ErrorCode != protocol.OutcomeAppliedReceiptIncomplete ||
				again.ExitCode != runtime.ExitCodeNeedsAttention {
				t.Fatalf("second resume result = %+v", again)
			}
		})
	}
}

func TestNormalAppliedSettleDoesNotNeedAttention(t *testing.T) {
	h := newHarness(t)
	approverCalls := 0
	var requests []runtime.ApprovalRequest
	steps := []protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "note.txt",
			"content": "after\n",
		})},
	}, {Content: "Updated note.txt."}}
	result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
		options.Approver = grantingApprover(&requests, &approverCalls)
	})
	if err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if result.Status != runtime.StatusCompleted {
		t.Fatalf("unexpected result: %+v", result)
	}
	_, state := loadSession(t, h, result.SessionID)
	callState := state.Calls["call_write"]
	if callState == nil || callState.Outcome != protocol.OutcomeApplied ||
		callState.ReceiptStatus != "complete" || len(state.NeedsAttentionCalls()) != 0 {
		t.Fatalf("replayed call state = %+v", callState)
	}
	notePath := filepath.Join(h.workspaceDir, "note.txt")
	beforeResume, err := os.Stat(notePath)
	if err != nil {
		t.Fatalf("stat note: %v", err)
	}
	resumed, err := resumeRuntime(t, h, result.SessionID, func(options *runtime.Options) {
		options.NonInteractive = true
	})
	if err != nil {
		t.Fatalf("resume returned error: %v", err)
	}
	if resumed.Status != runtime.StatusCompleted || resumed.ExitCode != runtime.ExitCodeSuccess {
		t.Fatalf("unexpected resume result: %+v", resumed)
	}
	afterResume, err := os.Stat(notePath)
	if err != nil {
		t.Fatalf("stat note after resume: %v", err)
	}
	if !os.SameFile(beforeResume, afterResume) || readTestFile(t, notePath) != "after\n" {
		t.Fatalf("resume changed the completed target")
	}
}

func TestApprovedNewFileWriteSuccess(t *testing.T) {
	h := newHarness(t)
	approverCalls := 0
	var requests []runtime.ApprovalRequest
	steps := []protocol.CompletionResponse{{
		ToolCalls: []protocol.ToolCall{call(t, "call_write", protocol.ToolWriteFile, map[string]any{
			"path":    "created.txt",
			"content": "created\n",
		})},
	}, {Content: "Created created.txt."}}
	result, err := runScript(t, h, policy.ModeAct, steps, func(options *runtime.Options) {
		options.Approver = grantingApprover(&requests, &approverCalls)
	})
	if err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if result.Status != runtime.StatusCompleted {
		t.Fatalf("unexpected result: %+v", result)
	}
	if got := readTestFile(t, filepath.Join(h.workspaceDir, "created.txt")); got != "created\n" {
		t.Fatalf("new file content = %q", got)
	}
	events, state := loadSession(t, h, result.SessionID)
	prepared := decodePayload[protocol.ToolPreparedPayload](t, eventForCall(t, events, protocol.EventToolPrepared, "call_write"))
	if prepared.Existed || prepared.TargetPath != "created.txt" {
		t.Fatalf("prepared payload = %+v", prepared)
	}
	if state.Calls["call_write"] == nil || state.Calls["call_write"].Outcome != protocol.OutcomeApplied {
		t.Fatalf("replayed call state = %+v", state.Calls["call_write"])
	}
}

func TestShortSecretNeverLogged(t *testing.T) {
	const shortSecret = "xyz"
	t.Setenv("AGENT_CLI_OPENAI_API_KEY", shortSecret)
	t.Setenv("OPENAI_API_KEY", shortSecret)
	t.Setenv("AGENT_CLI_API_KEY", shortSecret)
	h := newHarness(t)
	h.redactor = protocol.NewRedactor(protocol.SecretsFromProcessEnv())
	writeTestFile(t, filepath.Join(h.workspaceDir, "secret.txt"), strings.Repeat(shortSecret+"\n", 2000))
	var observed bytes.Buffer
	steps := []protocol.CompletionResponse{
		{ToolCalls: []protocol.ToolCall{call(t, "call_read", protocol.ToolReadFile, map[string]any{"path": "secret.txt"})}},
		{Content: "done " + shortSecret},
	}
	result, err := runScript(t, h, policy.ModePlan, steps, func(options *runtime.Options) {
		options.NonInteractive = true
		options.Observer = func(event protocol.Event) {
			encoded, _ := json.Marshal(event)
			observed.Write(encoded)
			observed.WriteByte('\n')
		}
	})
	if err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if strings.Contains(result.FinalMessage, shortSecret) || !strings.Contains(result.FinalMessage, h.redactor.Marker()) {
		t.Fatalf("final message was not redacted: %q", result.FinalMessage)
	}
	if strings.Contains(observed.String(), shortSecret) {
		t.Fatalf("observer output leaked the short secret")
	}
	if err := filepath.WalkDir(h.home, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if bytes.Contains(data, []byte(shortSecret)) {
			return fmt.Errorf("short secret leaked into %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSecretCrossingReadCapNeverLogged(t *testing.T) {
	const secret = "boundary-secret-XYZ-0123456789-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	h := newHarness(t)
	h.redactor = protocol.NewRedactor([]string{secret})
	content := strings.Repeat("a", tools.MaxReadBytes-10) + secret + "tail"
	writeTestFile(t, filepath.Join(h.workspaceDir, "boundary.txt"), content)
	var observed bytes.Buffer
	steps := []protocol.CompletionResponse{
		{ToolCalls: []protocol.ToolCall{call(t, "call_read", protocol.ToolReadFile, map[string]any{"path": "boundary.txt"})}},
		{Content: "done"},
	}
	result, err := runScript(t, h, policy.ModePlan, steps, func(options *runtime.Options) {
		options.NonInteractive = true
		options.Observer = func(event protocol.Event) {
			encoded, _ := json.Marshal(event)
			observed.Write(encoded)
			observed.WriteByte('\n')
		}
	})
	if err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if result.Status != runtime.StatusCompleted {
		t.Fatalf("unexpected result: %+v", result)
	}
	prefix := secret[:16]
	if strings.Contains(observed.String(), secret) || strings.Contains(observed.String(), prefix) {
		t.Fatalf("observer output leaked the cross-boundary secret")
	}
	events, _ := loadSession(t, h, result.SessionID)
	completed := decodePayload[protocol.ToolCompletedPayload](t, eventsByKind(events, protocol.EventToolCompleted)[0])
	if completed.Output.Inline || !completed.Output.Truncated || completed.Output.Encoding != "blob" {
		t.Fatalf("unexpected output ref: %+v", completed.Output)
	}
	if err := filepath.WalkDir(h.home, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if bytes.Contains(data, []byte(secret)) || bytes.Contains(data, []byte(prefix)) {
			return fmt.Errorf("cross-boundary secret leaked into %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOversizedProviderResponseRejectedBeforePersist(t *testing.T) {
	validCall := func() protocol.ToolCall {
		return protocol.ToolCall{
			ID:        "call_read",
			Name:      protocol.ToolReadFile,
			Arguments: json.RawMessage(`{"path":"note.txt"}`),
		}
	}
	tooManyCalls := make([]protocol.ToolCall, runtime.MaxToolCallsPerResponse+1)
	for index := range tooManyCalls {
		tooManyCalls[index] = validCall()
	}
	totalArgs := []protocol.ToolCall{
		{ID: "call_1", Name: protocol.ToolReadFile, Arguments: json.RawMessage(bytes.Repeat([]byte("x"), 700*1024))},
		{ID: "call_2", Name: protocol.ToolReadFile, Arguments: json.RawMessage(bytes.Repeat([]byte("y"), 700*1024))},
		{ID: "call_3", Name: protocol.ToolReadFile, Arguments: json.RawMessage(bytes.Repeat([]byte("z"), 700*1024))},
	}
	cases := []struct {
		name     string
		response protocol.CompletionResponse
	}{
		{
			name:     "tool_count",
			response: protocol.CompletionResponse{ToolCalls: tooManyCalls},
		},
		{
			name: "model_name",
			response: protocol.CompletionResponse{
				Content: "done",
				Usage:   protocol.Usage{Model: strings.Repeat("m", runtime.MaxModelNameBytes+1)},
			},
		},
		{
			name: "provider_name",
			response: protocol.CompletionResponse{
				Content: "done",
				Usage:   protocol.Usage{Provider: strings.Repeat("p", runtime.MaxModelNameBytes+1)},
			},
		},
		{
			name:     "content_bytes",
			response: protocol.CompletionResponse{Content: strings.Repeat("c", runtime.MaxModelContentBytes+1)},
		},
		{
			name: "tool_name",
			response: protocol.CompletionResponse{ToolCalls: []protocol.ToolCall{{
				ID:        "call_read",
				Name:      strings.Repeat("n", runtime.MaxToolNameBytes+1),
				Arguments: json.RawMessage(`{"path":"note.txt"}`),
			}}},
		},
		{
			name: "tool_argument_bytes",
			response: protocol.CompletionResponse{ToolCalls: []protocol.ToolCall{{
				ID:        "call_read",
				Name:      protocol.ToolReadFile,
				Arguments: json.RawMessage(strings.Repeat("a", runtime.MaxToolArgumentBytes+1)),
			}}},
		},
		{
			name:     "total_tool_arguments",
			response: protocol.CompletionResponse{ToolCalls: totalArgs},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			h := newHarness(t)
			provider := &responseProvider{response: testCase.response}
			rt := testRuntime(t, h, func(options *runtime.Options) {
				options.NonInteractive = true
			})
			result, err := rt.Run(context.Background(), runtime.RunSpec{
				WorkspaceDir: h.workspaceDir,
				Mode:         policy.ModePlan,
				Task:         "test response bounds",
				Provider:     provider,
				ProviderName: "test",
				Model:        "test-model",
			})
			if err == nil {
				t.Fatalf("expected an invalid response error")
			}
			if provider.calls != 1 {
				t.Fatalf("provider calls = %d, want 1", provider.calls)
			}
			if result.Status != runtime.StatusFailed || result.ErrorCode != "provider_response_invalid" {
				t.Fatalf("unexpected result: %+v", result)
			}
			events, _ := loadSession(t, h, result.SessionID)
			if len(eventsByKind(events, protocol.EventUsageRecorded)) != 0 ||
				len(eventsByKind(events, protocol.EventModelResponded)) != 0 ||
				len(eventsByKind(events, protocol.EventToolRequested)) != 0 {
				t.Fatalf("invalid provider response was persisted before validation")
			}
		})
	}
}

func TestRuntimeRejectsOversizedProviderRequestBeforeCall(t *testing.T) {
	h := newHarness(t)
	provider := &countingProvider{response: protocol.CompletionResponse{Content: "unused"}}
	rt := testRuntime(t, h, nil)
	result, err := rt.Run(context.Background(), runtime.RunSpec{
		WorkspaceDir: h.workspaceDir,
		Mode:         policy.ModePlan,
		Task:         strings.Repeat("t", runtime.MaxProviderRequestBytes+1),
		Provider:     provider,
		ProviderName: "test",
		Model:        "test-model",
	})
	if err == nil {
		t.Fatalf("expected request budget error")
	}
	if provider.calls != 0 {
		t.Fatalf("provider was called %d times for an oversized request", provider.calls)
	}
	if result.Status != runtime.StatusFailed || result.ErrorCode != "request_budget_exceeded" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestSecretAcrossCapSurvivesEarlierRedaction(t *testing.T) {
	secret := strings.Repeat("S", 30)
	h := newHarness(t)
	h.redactor = protocol.NewRedactor([]string{secret})
	secondStart := tools.MaxReadBytes + 4
	content := secret + strings.Repeat("a", secondStart-len(secret)) + secret + "tail"
	writeTestFile(t, filepath.Join(h.workspaceDir, "boundary.txt"), content)
	var observed bytes.Buffer
	steps := []protocol.CompletionResponse{
		{ToolCalls: []protocol.ToolCall{call(t, "call_read", protocol.ToolReadFile, map[string]any{"path": "boundary.txt"})}},
		{Content: "done"},
	}
	result, err := runScript(t, h, policy.ModePlan, steps, func(options *runtime.Options) {
		options.NonInteractive = true
		options.Observer = func(event protocol.Event) {
			encoded, _ := json.Marshal(event)
			observed.Write(encoded)
			observed.WriteByte('\n')
		}
	})
	if err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if result.Status != runtime.StatusCompleted {
		t.Fatalf("unexpected result: %+v", result)
	}
	prefix := secret[:16]
	if strings.Contains(observed.String(), secret) || strings.Contains(observed.String(), prefix) {
		t.Fatalf("observer output leaked the second boundary secret")
	}
	events, _ := loadSession(t, h, result.SessionID)
	completedEvents := eventsByKind(events, protocol.EventToolCompleted)
	if len(completedEvents) != 1 {
		t.Fatalf("tool_completed events = %d, want 1", len(completedEvents))
	}
	completed := decodePayload[protocol.ToolCompletedPayload](t, completedEvents[0])
	if completed.Output.Inline || !completed.Output.Truncated || completed.Output.Encoding != "blob" {
		t.Fatalf("unexpected output ref: %+v", completed.Output)
	}
	if err := filepath.WalkDir(h.home, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if bytes.Contains(data, []byte(secret)) || bytes.Contains(data, []byte(prefix)) {
			return fmt.Errorf("boundary secret leaked into %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestResumeRejectsConcurrentSessionWriter(t *testing.T) {
	h := newHarness(t)
	result, err := runScript(t, h, policy.ModePlan, []protocol.CompletionResponse{{Content: "done"}}, nil)
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	journal, err := store.OpenJournal(h.home, result.SessionID, h.redactor)
	if err != nil {
		t.Fatalf("open competing journal: %v", err)
	}
	_, err = resumeRuntime(t, h, result.SessionID, nil)
	if err == nil || !strings.Contains(err.Error(), "already in use") {
		_ = journal.Close()
		t.Fatalf("concurrent resume error = %v, want session in use", err)
	}
	if err := journal.Close(); err != nil {
		t.Fatalf("close competing journal: %v", err)
	}
	resumed, err := resumeRuntime(t, h, result.SessionID, nil)
	if err != nil {
		t.Fatalf("resume after lock release: %v", err)
	}
	if resumed.Status != runtime.StatusCompleted || resumed.ExitCode != runtime.ExitCodeSuccess {
		t.Fatalf("unexpected resume result: %+v", resumed)
	}
}
