package protocol

import (
	"encoding/json"
	"time"
)

const SchemaVersion = 1

const (
	OutcomeApplied                  = "applied"
	OutcomeNotApplied               = "not_applied"
	OutcomeAppliedReceiptIncomplete = "applied_receipt_incomplete"
)

const (
	EventRunStarted       = "run_started"
	EventModelResponded   = "model_responded"
	EventUsageRecorded    = "usage_recorded"
	EventToolRequested    = "tool_requested"
	EventPolicyDecided    = "policy_decided"
	EventUserApproved     = "user_approved"
	EventUserDenied       = "user_denied"
	EventToolPrepared     = "tool_prepared"
	EventToolSettled      = "tool_settled"
	EventToolCompleted    = "tool_completed"
	EventRecoveryRecorded = "recovery_recorded"
	EventRunFinished      = "run_finished"
)

type Event struct {
	SchemaVersion int             `json:"schema_version"`
	SessionID     string          `json:"session_id"`
	RunID         string          `json:"run_id"`
	Seq           int             `json:"seq"`
	Kind          string          `json:"kind"`
	RecordedAt    time.Time       `json:"recorded_at"`
	CausationID   string          `json:"causation_id"`
	Payload       json.RawMessage `json:"payload"`
}

type RunStartedPayload struct {
	Trigger        string `json:"trigger"`
	Workspace      string `json:"workspace"`
	Mode           string `json:"mode"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	Task           string `json:"task,omitempty"`
	TaskTruncated  bool   `json:"task_truncated,omitempty"`
	NonInteractive bool   `json:"non_interactive"`
}

type SanitizedToolCall struct {
	CallID    string          `json:"call_id"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

type ModelRespondedPayload struct {
	Content          string              `json:"content"`
	ContentTruncated bool                `json:"content_truncated,omitempty"`
	ToolCalls        []SanitizedToolCall `json:"tool_calls"`
}

type ToolRequestedPayload struct {
	CallID    string          `json:"call_id"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

type PolicyDecidedPayload struct {
	CallID   string `json:"call_id"`
	Tool     string `json:"tool"`
	Mode     string `json:"mode"`
	Decision string `json:"decision"`
	Code     string `json:"code"`
	Reason   string `json:"reason"`
}

type UserApprovedPayload struct {
	CallID         string    `json:"call_id"`
	Scope          string    `json:"scope"`
	WorkspaceRoot  string    `json:"workspace_root"`
	TargetPath     string    `json:"target_path"`
	OriginalSHA256 *string   `json:"original_sha256"`
	TargetSHA256   string    `json:"target_sha256"`
	ExpiresAt      time.Time `json:"expires_at"`
}

type UserDeniedPayload struct {
	CallID string `json:"call_id"`
	Tool   string `json:"tool"`
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

type ToolPreparedPayload struct {
	CallID         string  `json:"call_id"`
	Tool           string  `json:"tool"`
	WorkspaceRoot  string  `json:"workspace_root"`
	TargetPath     string  `json:"target_path"`
	OriginalSHA256 *string `json:"original_sha256"`
	OriginalBytes  int64   `json:"original_bytes"`
	Existed        bool    `json:"existed"`
	TargetSHA256   string  `json:"target_sha256"`
	TargetBytes    int64   `json:"target_bytes"`
}

type ToolSettledPayload struct {
	CallID         string  `json:"call_id"`
	Tool           string  `json:"tool"`
	Status         string  `json:"status"`
	Outcome        string  `json:"outcome"`
	WorkspaceRoot  string  `json:"workspace_root,omitempty"`
	TargetPath     string  `json:"target_path,omitempty"`
	OriginalSHA256 *string `json:"original_sha256,omitempty"`
	TargetSHA256   string  `json:"target_sha256,omitempty"`
	VerifiedSHA256 string  `json:"verified_sha256,omitempty"`
	ErrorCode      string  `json:"error_code,omitempty"`
	Error          string  `json:"error,omitempty"`
}

type ToolCompletedPayload struct {
	CallID string    `json:"call_id"`
	Tool   string    `json:"tool"`
	Output OutputRef `json:"output"`
}

type RecoveryRecordedPayload struct {
	CallID         string  `json:"call_id"`
	Tool           string  `json:"tool"`
	State          string  `json:"state"`
	WorkspaceRoot  string  `json:"workspace_root"`
	TargetPath     string  `json:"target_path"`
	TargetSHA256   string  `json:"target_sha256"`
	ObservedExists bool    `json:"observed_exists"`
	ObservedSHA256 *string `json:"observed_sha256"`
	Reason         string  `json:"reason"`
}

type RunFinishedPayload struct {
	Status       string `json:"status"`
	FinalMessage string `json:"final_message"`
	ErrorCode    string `json:"error_code,omitempty"`
}
