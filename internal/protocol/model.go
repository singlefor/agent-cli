package protocol

import (
	"context"
	"encoding/json"
)

const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type Budget struct {
	MaxProviderCalls int `json:"max_provider_calls"`
	MaxToolCalls     int `json:"max_tool_calls"`
}

type Usage struct {
	Provider         string   `json:"provider"`
	Model            string   `json:"model"`
	InputTokens      *int64   `json:"input_tokens"`
	OutputTokens     *int64   `json:"output_tokens"`
	CacheReadTokens  *int64   `json:"cache_read_tokens"`
	CacheWriteTokens *int64   `json:"cache_write_tokens"`
	EstimatedCostUSD *float64 `json:"estimated_cost_usd"`
}

type CompletionRequest struct {
	Messages []Message
	Tools    []ToolSpec
	Budget   Budget
}

type CompletionResponse struct {
	Content      string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        Usage
}

type ModelProvider interface {
	Complete(ctx context.Context, request CompletionRequest) (CompletionResponse, error)
}
