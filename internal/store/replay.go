package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"agent-cli/internal/protocol"
)

const (
	CallRequested = "requested"
	CallDenied    = "denied"
	CallApproved  = "approved"
	CallPrepared  = "prepared"
	CallSettled   = "settled"
	CallCompleted = "completed"

	RecoveryAppliedWithoutReceipt = "applied_without_receipt"
	RecoveryOutcomeUnknown        = "outcome_unknown"
)

type SessionState struct {
	SessionID  string
	EventCount int
	NextSeq    int
	Runs       map[string]*RunState
	Calls      map[string]*CallState
	RunOrder   []string
	CallOrder  []string
}

type RunState struct {
	RunID        string
	Trigger      string
	Workspace    string
	Mode         string
	Provider     string
	Model        string
	Status       string
	FinalMessage string
	ErrorCode    string
	StartedAt    time.Time
	FinishedAt   time.Time
}

type CallState struct {
	CallID         string
	RunID          string
	Tool           string
	State          string
	PolicyDecision string
	PolicyCode     string
	PolicyReason   string
	ApprovalScope  string
	ApprovalExpiry time.Time
	WorkspaceRoot  string
	TargetPath     string
	OriginalSHA256 *string
	OriginalBytes  int64
	Existed        bool
	TargetSHA256   string
	TargetBytes    int64
	ObservedExists bool
	ObservedSHA256 *string
	RecoveryReason string
	ErrorCode      string
	SettledStatus  string
	Outcome        string
	ReceiptStatus  string
	PreparedSeq    int
	SettledSeq     int
	RecoverySeq    int
	CompletedSeq   int
}

type RecoveryCandidate struct {
	Call          *CallState
	Run           *RunState
	WorkspaceRoot string
}

func Replay(events []protocol.Event) (SessionState, error) {
	state := SessionState{
		Runs:    make(map[string]*RunState),
		Calls:   make(map[string]*CallState),
		NextSeq: 1,
	}
	if len(events) == 0 {
		return state, errors.New("cannot replay an empty session")
	}
	state.SessionID = events[0].SessionID
	for index, event := range events {
		if event.Seq != index+1 {
			return state, fmt.Errorf("event sequence mismatch at %d", event.Seq)
		}
		if event.SessionID != state.SessionID {
			return state, errors.New("session id mismatch while replaying")
		}
		if err := applyEvent(&state, event); err != nil {
			return state, fmt.Errorf("replay event %d (%s): %w", event.Seq, event.Kind, err)
		}
		state.EventCount++
		state.NextSeq = event.Seq + 1
	}
	return state, nil
}

func applyEvent(state *SessionState, event protocol.Event) error {
	switch event.Kind {
	case protocol.EventRunStarted:
		payload, err := decodePayload[protocol.RunStartedPayload](event.Payload)
		if err != nil {
			return err
		}
		if _, exists := state.Runs[event.RunID]; exists {
			return errors.New("run started more than once")
		}
		state.Runs[event.RunID] = &RunState{
			RunID:     event.RunID,
			Trigger:   payload.Trigger,
			Workspace: payload.Workspace,
			Mode:      payload.Mode,
			Provider:  payload.Provider,
			Model:     payload.Model,
			Status:    "in_progress",
			StartedAt: event.RecordedAt,
		}
		state.RunOrder = append(state.RunOrder, event.RunID)
	case protocol.EventModelResponded:
		_, err := decodePayload[protocol.ModelRespondedPayload](event.Payload)
		return err
	case protocol.EventUsageRecorded:
		_, err := decodePayload[protocol.Usage](event.Payload)
		return err
	case protocol.EventToolRequested:
		payload, err := decodePayload[protocol.ToolRequestedPayload](event.Payload)
		if err != nil {
			return err
		}
		if payload.CallID == "" {
			return errors.New("tool request has no call id")
		}
		if _, exists := state.Calls[payload.CallID]; exists {
			return fmt.Errorf("duplicate call id %q", payload.CallID)
		}
		if _, exists := state.Runs[event.RunID]; !exists {
			return errors.New("tool request references an unknown run")
		}
		state.Calls[payload.CallID] = &CallState{
			CallID: payload.CallID,
			RunID:  event.RunID,
			Tool:   payload.Tool,
			State:  CallRequested,
		}
		state.CallOrder = append(state.CallOrder, payload.CallID)
	case protocol.EventPolicyDecided:
		payload, err := decodePayload[protocol.PolicyDecidedPayload](event.Payload)
		if err != nil {
			return err
		}
		call, err := requireCall(state, payload.CallID)
		if err != nil {
			return err
		}
		call.PolicyDecision = payload.Decision
		call.PolicyCode = payload.Code
		call.PolicyReason = payload.Reason
		if payload.Decision == "deny" {
			if err := transitionCall(call, CallDenied); err != nil {
				return err
			}
		} else if call.State != CallRequested {
			return fmt.Errorf("policy decision for call %q arrived after state %q", call.CallID, call.State)
		}
	case protocol.EventUserApproved:
		payload, err := decodePayload[protocol.UserApprovedPayload](event.Payload)
		if err != nil {
			return err
		}
		call, err := requireCall(state, payload.CallID)
		if err != nil {
			return err
		}
		if err := transitionCall(call, CallApproved); err != nil {
			return err
		}
		call.ApprovalScope = payload.Scope
		call.ApprovalExpiry = payload.ExpiresAt
	case protocol.EventUserDenied:
		payload, err := decodePayload[protocol.UserDeniedPayload](event.Payload)
		if err != nil {
			return err
		}
		call, err := requireCall(state, payload.CallID)
		if err != nil {
			return err
		}
		if err := transitionCall(call, CallDenied); err != nil {
			return err
		}
		call.ErrorCode = payload.Code
	case protocol.EventToolPrepared:
		payload, err := decodePayload[protocol.ToolPreparedPayload](event.Payload)
		if err != nil {
			return err
		}
		call, err := requireCall(state, payload.CallID)
		if err != nil {
			return err
		}
		if err := transitionCall(call, CallPrepared); err != nil {
			return err
		}
		call.WorkspaceRoot = payload.WorkspaceRoot
		call.TargetPath = payload.TargetPath
		call.OriginalSHA256 = payload.OriginalSHA256
		call.OriginalBytes = payload.OriginalBytes
		call.Existed = payload.Existed
		call.TargetSHA256 = payload.TargetSHA256
		call.TargetBytes = payload.TargetBytes
		call.PreparedSeq = event.Seq
	case protocol.EventToolSettled:
		payload, err := decodePayload[protocol.ToolSettledPayload](event.Payload)
		if err != nil {
			return err
		}
		call, err := requireCall(state, payload.CallID)
		if err != nil {
			return err
		}
		if payload.Status != "applied" && payload.Status != "failed" {
			return fmt.Errorf("unknown settled status %q", payload.Status)
		}
		switch payload.Outcome {
		case protocol.OutcomeApplied, protocol.OutcomeNotApplied, protocol.OutcomeAppliedReceiptIncomplete:
		default:
			return fmt.Errorf("unknown tool outcome %q", payload.Outcome)
		}
		if err := transitionCall(call, CallSettled); err != nil {
			return err
		}
		call.SettledStatus = payload.Status
		call.Outcome = payload.Outcome
		call.ReceiptStatus = receiptStatusFor(payload.Outcome)
		call.ErrorCode = payload.ErrorCode
		call.SettledSeq = event.Seq
	case protocol.EventToolCompleted:
		payload, err := decodePayload[protocol.ToolCompletedPayload](event.Payload)
		if err != nil {
			return err
		}
		call, err := requireCall(state, payload.CallID)
		if err != nil {
			return err
		}
		if err := transitionCall(call, CallCompleted); err != nil {
			return err
		}
		call.CompletedSeq = event.Seq
	case protocol.EventRecoveryRecorded:
		payload, err := decodePayload[protocol.RecoveryRecordedPayload](event.Payload)
		if err != nil {
			return err
		}
		if payload.State != RecoveryAppliedWithoutReceipt && payload.State != RecoveryOutcomeUnknown {
			return fmt.Errorf("unknown recovery state %q", payload.State)
		}
		call, err := requireCall(state, payload.CallID)
		if err != nil {
			return err
		}
		if err := transitionCall(call, payload.State); err != nil {
			return err
		}
		call.WorkspaceRoot = payload.WorkspaceRoot
		call.TargetPath = payload.TargetPath
		call.TargetSHA256 = payload.TargetSHA256
		call.ObservedExists = payload.ObservedExists
		call.ObservedSHA256 = payload.ObservedSHA256
		call.RecoveryReason = payload.Reason
		call.RecoverySeq = event.Seq
	case protocol.EventRunFinished:
		payload, err := decodePayload[protocol.RunFinishedPayload](event.Payload)
		if err != nil {
			return err
		}
		run, exists := state.Runs[event.RunID]
		if !exists {
			return errors.New("run finish references an unknown run")
		}
		run.Status = payload.Status
		run.FinalMessage = payload.FinalMessage
		run.ErrorCode = payload.ErrorCode
		run.FinishedAt = event.RecordedAt
	default:
		return fmt.Errorf("unknown event kind %q", event.Kind)
	}
	return nil
}

func (s SessionState) PendingWrites() []RecoveryCandidate {
	var pending []RecoveryCandidate
	for _, callID := range s.CallOrder {
		call := s.Calls[callID]
		if call.State != CallPrepared || call.Tool != protocol.ToolWriteFile {
			continue
		}
		pending = append(pending, RecoveryCandidate{
			Call:          call,
			Run:           s.Runs[call.RunID],
			WorkspaceRoot: call.WorkspaceRoot,
		})
	}
	return pending
}

func (s SessionState) NeedsAttentionCalls() []*CallState {
	var calls []*CallState
	for _, callID := range s.CallOrder {
		call := s.Calls[callID]
		if call.State == RecoveryAppliedWithoutReceipt ||
			call.State == RecoveryOutcomeUnknown ||
			call.Outcome == protocol.OutcomeAppliedReceiptIncomplete ||
			call.ReceiptStatus == "incomplete" {
			calls = append(calls, call)
		}
	}
	return calls
}

func receiptStatusFor(outcome string) string {
	switch outcome {
	case protocol.OutcomeApplied:
		return "complete"
	case protocol.OutcomeAppliedReceiptIncomplete:
		return "incomplete"
	default:
		return "not_applied"
	}
}

func transitionCall(call *CallState, next string) error {
	if call == nil {
		return errors.New("missing call state")
	}
	if !allowedCallTransition(call.State, next) {
		return fmt.Errorf("call %q cannot transition from %q to %q", call.CallID, call.State, next)
	}
	call.State = next
	return nil
}

func allowedCallTransition(from, to string) bool {
	switch from {
	case CallRequested:
		return to == CallApproved || to == CallDenied || to == CallCompleted
	case CallApproved:
		return to == CallPrepared || to == CallDenied
	case CallPrepared:
		return to == CallSettled || to == CallDenied ||
			to == RecoveryAppliedWithoutReceipt || to == RecoveryOutcomeUnknown
	default:
		return false
	}
}

func (s SessionState) LatestWorkspace() string {
	for index := len(s.RunOrder) - 1; index >= 0; index-- {
		run := s.Runs[s.RunOrder[index]]
		if run != nil && run.Workspace != "" {
			return run.Workspace
		}
	}
	return ""
}

func (s SessionState) LatestRun() *RunState {
	for index := len(s.RunOrder) - 1; index >= 0; index-- {
		if run := s.Runs[s.RunOrder[index]]; run != nil {
			return run
		}
	}
	return nil
}

func LoadSession(home, sessionID string) ([]protocol.Event, SessionState, error) {
	events, err := ReadSession(home, sessionID)
	if err != nil {
		return nil, SessionState{}, err
	}
	state, err := Replay(events)
	if err != nil {
		return nil, SessionState{}, err
	}
	return events, state, nil
}

func requireCall(state *SessionState, callID string) (*CallState, error) {
	if callID == "" {
		return nil, errors.New("event has no call id")
	}
	call, exists := state.Calls[callID]
	if !exists {
		return nil, fmt.Errorf("event references unknown call %q", callID)
	}
	return call, nil
}

func decodePayload[T any](payload json.RawMessage) (T, error) {
	var value T
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return value, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return value, errors.New("trailing JSON value in payload")
		}
		return value, err
	}
	return value, nil
}
