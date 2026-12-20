package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"agent-cli/internal/policy"
	"agent-cli/internal/protocol"
	"agent-cli/internal/store"
)

const (
	StatusCompleted      = "completed"
	StatusDenied         = "denied"
	StatusFailed         = "failed"
	StatusNeedsAttention = "needs_attention"

	ExitCodeSuccess        = 0
	ExitCodeFailure        = 1
	ExitCodeDenied         = 3
	ExitCodeNeedsAttention = 4

	DefaultInlineOutputLimit = 4096
	DefaultPreviewLimit      = 512
	DefaultApprovalTTL       = 2 * time.Minute

	MaxModelTurns           = 24
	MaxToolCalls            = 64
	MaxToolCallsPerResponse = 16
	MaxEventTextBytes       = 16 * 1024
	MaxCallIDBytes          = 128
	MaxModelNameBytes       = 256
	MaxToolNameBytes        = 128
	MaxToolArgumentBytes    = 1024 * 1024
	MaxToolArgumentsTotal   = 2 * 1024 * 1024
	MaxModelContentBytes    = 1024 * 1024
	MaxProviderRequestBytes = 8 * 1024 * 1024
)

var ErrSimulatedCrash = errors.New("simulated crash")

type Approver interface {
	Approve(ctx context.Context, request ApprovalRequest) (ApprovalDecision, error)
}

type ApprovalRequest struct {
	SessionID               string
	CallID                  string
	WorkspaceRoot           string
	CanonicalPath           string
	RelativePath            string
	OriginalExists          bool
	OriginalBytes           int64
	OriginalSHA256          *string
	OriginalSample          []byte
	OriginalSampleTruncated bool
	TargetBytes             int64
	TargetSHA256            string
	TargetSample            []byte
	TargetSampleTruncated   bool
}

type ApprovalDecision struct {
	Approved  bool
	ExpiresAt time.Time
}

type Hooks struct {
	BeforeToolReplace func() error
	AfterToolPrepared func() error
	AfterToolReplaced func() error
	AfterToolSynced   func() error
	AfterToolRenamed  func() error
}

type Options struct {
	Home              string
	NonInteractive    bool
	Approver          Approver
	Redactor          *protocol.Redactor
	Hooks             Hooks
	Observer          func(protocol.Event)
	InlineOutputLimit int
	PreviewLimit      int
	Now               func() time.Time
}

type Runtime struct {
	options Options
}

type RunSpec struct {
	WorkspaceDir string
	Mode         policy.Mode
	Task         string
	Provider     protocol.ModelProvider
	ProviderName string
	Model        string
}

type Result struct {
	SessionID    string
	RunID        string
	Status       string
	FinalMessage string
	ErrorCode    string
	ExitCode     int
}

func New(options Options) (*Runtime, error) {
	if options.Home == "" {
		home, err := store.DefaultHome()
		if err != nil {
			return nil, err
		}
		options.Home = home
	}
	if options.Redactor == nil {
		options.Redactor = protocol.NewRedactor(nil)
	}
	if options.InlineOutputLimit <= 0 {
		options.InlineOutputLimit = DefaultInlineOutputLimit
	}
	if options.PreviewLimit <= 0 {
		options.PreviewLimit = DefaultPreviewLimit
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Runtime{options: options}, nil
}

func exitCode(status string) int {
	switch status {
	case StatusCompleted:
		return ExitCodeSuccess
	case StatusDenied:
		return ExitCodeDenied
	case StatusNeedsAttention:
		return ExitCodeNeedsAttention
	default:
		return ExitCodeFailure
	}
}

func newRandomID(prefix string, size int) (string, error) {
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return prefix + hex.EncodeToString(buffer), nil
}
