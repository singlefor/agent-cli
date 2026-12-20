package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"agent-cli/internal/protocol"
)

const (
	maxOpenAIResponseBytes   = 4 * 1024 * 1024
	defaultMaxOutputTokens   = 4096
	defaultMaxRequestBytes   = 8 * 1024 * 1024
	maxHTTPErrorMessageBytes = 512
)

type OpenAIConfig struct {
	BaseURL         string
	APIKey          string
	Model           string
	Client          *http.Client
	MaxOutputTokens int
	MaxRequestBytes int
}

type OpenAICompatible struct {
	endpoint        string
	apiKey          string
	model           string
	client          *http.Client
	maxOutputTokens int
	maxRequestBytes int
	redactor        *protocol.Redactor
}

type apiRequest struct {
	Model      string       `json:"model"`
	Messages   []apiMessage `json:"messages"`
	Tools      []apiTool    `json:"tools,omitempty"`
	ToolChoice string       `json:"tool_choice,omitempty"`
	MaxTokens  int          `json:"max_tokens,omitempty"`
}

type apiMessage struct {
	Role       string        `json:"role"`
	Content    string        `json:"content"`
	ToolCalls  []apiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	Name       string        `json:"name,omitempty"`
}

type apiToolCall struct {
	ID       string          `json:"id"`
	Type     string          `json:"type"`
	Function apiFunctionCall `json:"function"`
}

type apiFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type apiTool struct {
	Type     string      `json:"type"`
	Function apiFunction `json:"function"`
}

type apiFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type apiResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content   json.RawMessage `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string          `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage apiUsage `json:"usage"`
}

type apiUsage struct {
	PromptTokens             *int64 `json:"prompt_tokens"`
	CompletionTokens         *int64 `json:"completion_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
	CacheWriteTokens         *int64 `json:"cache_write_tokens"`
	PromptTokensDetails      *struct {
		CachedTokens *int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

func NewOpenAICompatible(config OpenAIConfig) (*OpenAICompatible, error) {
	if strings.TrimSpace(config.Model) == "" {
		return nil, errors.New("openai-compatible provider requires --model")
	}
	if strings.TrimSpace(config.BaseURL) == "" {
		return nil, errors.New("openai-compatible provider requires AGENT_CLI_OPENAI_BASE_URL")
	}
	parsed, err := url.Parse(config.BaseURL)
	if err != nil {
		return nil, errors.New("invalid openai-compatible base URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("openai-compatible base URL must not contain credentials, query, or fragment")
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname())) {
		return nil, errors.New("openai-compatible base URL must use HTTPS except for loopback hosts")
	}
	if parsed.Host == "" {
		return nil, errors.New("openai-compatible base URL has no host")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/chat/completions"
	client := config.Client
	if client == nil {
		client = &http.Client{Timeout: 120 * time.Second}
	} else {
		copied := *client
		client = &copied
	}
	// 始终禁止自动跟随重定向，避免把 Authorization 头转发到兼容端点指定的其他主机。
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	maxOutputTokens := config.MaxOutputTokens
	if maxOutputTokens <= 0 {
		maxOutputTokens = defaultMaxOutputTokens
	}
	maxRequestBytes := config.MaxRequestBytes
	if maxRequestBytes <= 0 {
		maxRequestBytes = defaultMaxRequestBytes
	}
	return &OpenAICompatible{
		endpoint:        parsed.String(),
		apiKey:          config.APIKey,
		model:           config.Model,
		client:          client,
		maxOutputTokens: maxOutputTokens,
		maxRequestBytes: maxRequestBytes,
		redactor:        protocol.NewRedactor([]string{config.APIKey}),
	}, nil
}

func (p *OpenAICompatible) Complete(ctx context.Context, request protocol.CompletionRequest) (protocol.CompletionResponse, error) {
	body := apiRequest{
		Model:      p.model,
		Messages:   make([]apiMessage, 0, len(request.Messages)),
		Tools:      make([]apiTool, 0, len(request.Tools)),
		ToolChoice: "auto",
		MaxTokens:  p.maxOutputTokens,
	}
	for _, message := range request.Messages {
		converted := apiMessage{
			Role:       message.Role,
			Content:    message.Content,
			ToolCallID: message.ToolCallID,
			Name:       message.Name,
		}
		for _, call := range message.ToolCalls {
			arguments := string(call.Arguments)
			if strings.TrimSpace(arguments) == "" {
				arguments = "{}"
			}
			converted.ToolCalls = append(converted.ToolCalls, apiToolCall{
				ID:   call.ID,
				Type: "function",
				Function: apiFunctionCall{
					Name:      call.Name,
					Arguments: arguments,
				},
			})
		}
		body.Messages = append(body.Messages, converted)
	}
	for _, tool := range request.Tools {
		body.Tools = append(body.Tools, apiTool{
			Type: "function",
			Function: apiFunction{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  tool.InputSchema,
			},
		})
	}
	if len(body.Tools) == 0 {
		body.ToolChoice = ""
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return protocol.CompletionResponse{}, errors.New("encode openai-compatible request")
	}
	if len(encoded) > p.maxRequestBytes {
		return protocol.CompletionResponse{}, fmt.Errorf("openai-compatible request exceeds %d bytes", p.maxRequestBytes)
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(encoded))
	if err != nil {
		return protocol.CompletionResponse{}, errors.New("create openai-compatible request")
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/json")
	httpRequest.Header.Set("User-Agent", "agent-cli/0.1")
	if p.apiKey != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	response, err := p.client.Do(httpRequest)
	if err != nil {
		return protocol.CompletionResponse{}, errors.New(p.redact("openai-compatible request failed: " + err.Error()))
	}
	defer response.Body.Close()
	responseBytes, err := io.ReadAll(io.LimitReader(response.Body, maxOpenAIResponseBytes+1))
	if err != nil {
		return protocol.CompletionResponse{}, errors.New("read openai-compatible response failed")
	}
	if len(responseBytes) > maxOpenAIResponseBytes {
		return protocol.CompletionResponse{}, fmt.Errorf("openai-compatible response exceeds %d bytes", maxOpenAIResponseBytes)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return protocol.CompletionResponse{}, errors.New(formatHTTPError(response.StatusCode, responseBytes, p.redact))
	}

	var decoded apiResponse
	decoder := json.NewDecoder(bytes.NewReader(responseBytes))
	if err := decoder.Decode(&decoded); err != nil {
		return protocol.CompletionResponse{}, errors.New("decode openai-compatible response failed")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return protocol.CompletionResponse{}, errors.New("openai-compatible response has trailing JSON")
	}
	if len(decoded.Choices) == 0 {
		return protocol.CompletionResponse{}, errors.New("openai-compatible response has no choices")
	}
	choice := decoded.Choices[0]
	content := ""
	if len(choice.Message.Content) > 0 && string(choice.Message.Content) != "null" {
		if err := json.Unmarshal(choice.Message.Content, &content); err != nil {
			return protocol.CompletionResponse{}, errors.New("openai-compatible response content is not text")
		}
	}
	result := protocol.CompletionResponse{
		Content:      content,
		FinishReason: choice.FinishReason,
		ToolCalls:    make([]protocol.ToolCall, 0, len(choice.Message.ToolCalls)),
		Usage: protocol.Usage{
			Provider:         "openai-compatible",
			Model:            firstNonEmpty(decoded.Model, p.model),
			InputTokens:      decoded.Usage.PromptTokens,
			OutputTokens:     decoded.Usage.CompletionTokens,
			CacheReadTokens:  decoded.Usage.CacheReadInputTokens,
			CacheWriteTokens: decoded.Usage.CacheWriteTokens,
		},
	}
	if result.Usage.CacheReadTokens == nil && decoded.Usage.PromptTokensDetails != nil {
		result.Usage.CacheReadTokens = decoded.Usage.PromptTokensDetails.CachedTokens
	}
	if result.Usage.CacheWriteTokens == nil {
		result.Usage.CacheWriteTokens = decoded.Usage.CacheCreationInputTokens
	}
	for _, call := range choice.Message.ToolCalls {
		if call.Function.Name == "" {
			return protocol.CompletionResponse{}, errors.New("openai-compatible tool call has no name")
		}
		arguments, err := toolCallArguments(call.Function.Arguments)
		if err != nil {
			return protocol.CompletionResponse{}, fmt.Errorf("openai-compatible tool call arguments: %w", err)
		}
		result.ToolCalls = append(result.ToolCalls, protocol.ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: arguments,
		})
	}
	return result, nil
}

func toolCallArguments(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return json.RawMessage("{}"), nil
	}
	if trimmed[0] == '"' {
		var encoded string
		if err := json.Unmarshal(trimmed, &encoded); err != nil {
			return nil, errors.New("arguments string is invalid")
		}
		// 无效 JSON 参数保留为“无效文本”而不是制造合法对象，交给运行时按禁用输入拒绝。
		return json.RawMessage(encoded), nil
	}
	return append(json.RawMessage(nil), trimmed...), nil
}

func formatHTTPError(status int, body []byte, redact func(string) string) string {
	var structured struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	message := ""
	if json.Unmarshal(body, &structured) == nil {
		message = strings.TrimSpace(structured.Error.Message)
	}
	if message == "" {
		message = strings.TrimSpace(string(body))
	}
	message = redact(message)
	message = strings.Join(strings.Fields(message), " ")
	message, truncated := protocol.BoundedText(message, maxHTTPErrorMessageBytes)
	if truncated {
		message += "..."
	}
	if message == "" {
		return fmt.Sprintf("openai-compatible HTTP %d", status)
	}
	return fmt.Sprintf("openai-compatible HTTP %d: %s", status, message)
}

func (p *OpenAICompatible) redact(value string) string {
	if p.redactor != nil {
		return p.redactor.String(value)
	}
	return value
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
