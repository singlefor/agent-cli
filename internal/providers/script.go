package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"agent-cli/internal/protocol"
)

const maxScriptBytes = 16 * 1024 * 1024

type ScriptProvider struct {
	steps []protocol.CompletionResponse
	index int
}

type scriptFile struct {
	Steps []scriptStep `json:"steps"`
}

type scriptStep struct {
	Content      string           `json:"content,omitempty"`
	ToolCalls    []scriptToolCall `json:"tool_calls,omitempty"`
	FinishReason string           `json:"finish_reason,omitempty"`
}

type scriptToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func NewScript(steps []protocol.CompletionResponse) (*ScriptProvider, error) {
	if len(steps) == 0 {
		return nil, errors.New("script provider requires at least one response")
	}
	copied := make([]protocol.CompletionResponse, len(steps))
	for index, step := range steps {
		copied[index] = cloneResponse(step)
	}
	return &ScriptProvider{steps: copied}, nil
}

func NewScriptFile(path string) (*ScriptProvider, error) {
	if path == "" {
		return nil, errors.New("mock script path is empty")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat mock script: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("mock script must be a regular file")
	}
	if info.Size() > maxScriptBytes {
		return nil, fmt.Errorf("mock script exceeds %d bytes", maxScriptBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read mock script: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var file scriptFile
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("decode mock script: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("mock script has trailing content")
	}
	if len(file.Steps) == 0 {
		return nil, errors.New("mock script must contain steps")
	}
	responses := make([]protocol.CompletionResponse, 0, len(file.Steps))
	for index, step := range file.Steps {
		if step.Content == "" && len(step.ToolCalls) == 0 {
			return nil, fmt.Errorf("mock script step %d has no content or tool calls", index+1)
		}
		response := protocol.CompletionResponse{
			Content:      step.Content,
			FinishReason: step.FinishReason,
			ToolCalls:    make([]protocol.ToolCall, 0, len(step.ToolCalls)),
		}
		for callIndex, call := range step.ToolCalls {
			if call.Name == "" {
				return nil, fmt.Errorf("mock script step %d call %d has no name", index+1, callIndex+1)
			}
			arguments, err := normalizeArguments(call.Arguments)
			if err != nil {
				return nil, fmt.Errorf("mock script step %d call %d arguments: %w", index+1, callIndex+1, err)
			}
			response.ToolCalls = append(response.ToolCalls, protocol.ToolCall{
				ID:        call.ID,
				Name:      call.Name,
				Arguments: arguments,
			})
		}
		responses = append(responses, response)
	}
	return NewScript(responses)
}

func (p *ScriptProvider) Complete(ctx context.Context, _ protocol.CompletionRequest) (protocol.CompletionResponse, error) {
	if err := ctx.Err(); err != nil {
		return protocol.CompletionResponse{}, err
	}
	if p.index >= len(p.steps) {
		return protocol.CompletionResponse{}, errors.New("mock script exhausted before a final response")
	}
	response := cloneResponse(p.steps[p.index])
	p.index++
	return response, nil
}

func normalizeArguments(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return json.RawMessage("{}"), nil
	}
	if trimmed[0] == '"' {
		var encoded string
		if err := json.Unmarshal(trimmed, &encoded); err != nil {
			return nil, err
		}
		trimmed = []byte(encoded)
		if !json.Valid(trimmed) {
			return nil, errors.New("string arguments are not valid JSON")
		}
		return append(json.RawMessage(nil), trimmed...), nil
	}
	if !json.Valid(trimmed) {
		return nil, errors.New("arguments are not valid JSON")
	}
	return append(json.RawMessage(nil), trimmed...), nil
}

func cloneResponse(response protocol.CompletionResponse) protocol.CompletionResponse {
	copied := response
	copied.ToolCalls = make([]protocol.ToolCall, len(response.ToolCalls))
	for index, call := range response.ToolCalls {
		copied.ToolCalls[index] = call
		copied.ToolCalls[index].Arguments = append(json.RawMessage(nil), call.Arguments...)
	}
	return copied
}
