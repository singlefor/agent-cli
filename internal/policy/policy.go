package policy

import (
	"fmt"

	"agent-cli/internal/protocol"
)

type Mode string

const (
	ModePlan Mode = "plan"
	ModeAct  Mode = "act"
)

type Decision string

const (
	DecisionAllow Decision = "allow"
	DecisionDeny  Decision = "deny"
	DecisionAsk   Decision = "ask"
)

const (
	CodeApprovalUnavailable = "approval_unavailable"
	CodeOutsideWorkspace    = "outside_workspace"
	CodeInvalidArguments    = "invalid_arguments"
	CodeToolNotVisible      = "tool_not_visible"
	CodeWriteRequiresAsk    = "write_requires_approval"
	CodeInvalidPath         = "invalid_path"
	CodeStaleTarget         = "stale_target"
)

type Request struct {
	Mode         Mode
	Tool         string
	CanPrompt    bool
	ArgumentErr  error
	BoundaryCode string
}

type Result struct {
	Decision Decision
	Code     string
	Reason   string
}

func ParseMode(value string) (Mode, error) {
	switch Mode(value) {
	case ModePlan:
		return ModePlan, nil
	case ModeAct:
		return ModeAct, nil
	default:
		return "", fmt.Errorf("invalid mode %q: expected plan or act", value)
	}
}

func VisibleTools(mode Mode) []string {
	if mode == ModeAct {
		return []string{protocol.ToolListFiles, protocol.ToolReadFile, protocol.ToolWriteFile}
	}
	return []string{protocol.ToolListFiles, protocol.ToolReadFile}
}

func IsVisible(mode Mode, tool string) bool {
	for _, visible := range VisibleTools(mode) {
		if visible == tool {
			return true
		}
	}
	return false
}

func Evaluate(request Request) Result {
	// 可见性、参数与资源边界必须在审批之前判定；后续批准不能覆盖这里已经成立的策略拒绝。
	if !IsVisible(request.Mode, request.Tool) {
		return Result{
			Decision: DecisionDeny,
			Code:     CodeToolNotVisible,
			Reason:   fmt.Sprintf("%s is not visible in %s mode", request.Tool, request.Mode),
		}
	}
	if request.ArgumentErr != nil {
		return Result{
			Decision: DecisionDeny,
			Code:     CodeInvalidArguments,
			Reason:   "tool arguments were rejected before execution",
		}
	}
	if request.BoundaryCode != "" {
		return Result{
			Decision: DecisionDeny,
			Code:     request.BoundaryCode,
			Reason:   "workspace resource boundary rejected the call before execution",
		}
	}
	if request.Tool == protocol.ToolWriteFile {
		if !request.CanPrompt {
			return Result{
				Decision: DecisionDeny,
				Code:     CodeApprovalUnavailable,
				Reason:   "write_file requires a one-time interactive approval, but no prompt is available",
			}
		}
		return Result{
			Decision: DecisionAsk,
			Code:     CodeWriteRequiresAsk,
			Reason:   "write_file requires one-time approval for the normalized target and content digest",
		}
	}
	return Result{
		Decision: DecisionAllow,
		Code:     "read_only_allowed",
		Reason:   "read-only tool is allowed inside the workspace",
	}
}
