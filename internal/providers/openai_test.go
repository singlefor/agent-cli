package providers_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agent-cli/internal/protocol"
	"agent-cli/internal/providers"
)

func TestOpenAICompatibleLoopbackEndpoint(t *testing.T) {
	const apiKey = "test-key-never-log"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/chat/completions" {
			t.Errorf("request path = %q", request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer "+apiKey {
			t.Errorf("authorization header was not set")
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if strings.Contains(string(body), apiKey) {
			t.Errorf("request body contains the API key")
		}
		var decoded struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
			Messages  []struct {
				Role string `json:"role"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if decoded.Model != "model-v1" || decoded.MaxTokens != 4096 || len(decoded.Messages) != 2 || len(decoded.Tools) != 1 ||
			decoded.Tools[0].Function.Name != protocol.ToolReadFile {
			t.Errorf("unexpected request: %+v", decoded)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{
  "id":"chatcmpl-local",
  "object":"chat.completion",
  "created":1766200000,
  "model":"model-v1-resolved",
  "system_fingerprint":"fp-local",
  "choices":[{
    "index":0,
    "finish_reason":"tool_calls",
    "message":{
      "role":"assistant",
      "content":null,
      "tool_calls":[{
        "id":"call_local",
        "type":"function",
        "function":{"name":"read_file","arguments":"{\"path\":\"note.txt\"}"}
      }]
    }
  }],
  "usage":{
    "prompt_tokens":12,
    "completion_tokens":3,
    "total_tokens":15,
    "prompt_tokens_details":{"cached_tokens":2}
  }
}`)
	}))
	defer server.Close()

	provider, err := providers.NewOpenAICompatible(providers.OpenAIConfig{
		BaseURL: server.URL + "/v1",
		APIKey:  apiKey,
		Model:   "model-v1",
		Client:  server.Client(),
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	response, err := provider.Complete(context.Background(), protocol.CompletionRequest{
		Messages: []protocol.Message{
			{Role: protocol.RoleSystem, Content: "system"},
			{Role: protocol.RoleUser, Content: "read note.txt"},
		},
		Tools: []protocol.ToolSpec{{
			Name:        protocol.ToolReadFile,
			Description: "read",
			InputSchema: protocol.ReadFileSchema,
		}},
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].ID != "call_local" ||
		response.ToolCalls[0].Name != protocol.ToolReadFile ||
		string(response.ToolCalls[0].Arguments) != `{"path":"note.txt"}` {
		t.Fatalf("unexpected tool calls: %+v", response.ToolCalls)
	}
	if response.Usage.Provider != "openai-compatible" || response.Usage.Model != "model-v1-resolved" {
		t.Fatalf("unexpected usage identity: %+v", response.Usage)
	}
	if response.Usage.InputTokens == nil || *response.Usage.InputTokens != 12 ||
		response.Usage.OutputTokens == nil || *response.Usage.OutputTokens != 3 ||
		response.Usage.CacheReadTokens == nil || *response.Usage.CacheReadTokens != 2 ||
		response.Usage.CacheWriteTokens != nil ||
		response.Usage.EstimatedCostUSD != nil {
		t.Fatalf("unexpected usage values: %+v", response.Usage)
	}
}

func TestOpenAICompatibleRejectsInsecureRemoteHTTP(t *testing.T) {
	_, err := providers.NewOpenAICompatible(providers.OpenAIConfig{
		BaseURL: "http://example.com/v1",
		Model:   "model-v1",
	})
	if err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("insecure remote endpoint error = %v", err)
	}
}

func TestOpenAICompatibleRedactsEchoedAPIKey(t *testing.T) {
	const apiKey = "local-error-secret-123456"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(writer, `{"error":{"message":"bad key `+apiKey+`"}}`)
	}))
	defer server.Close()

	provider, err := providers.NewOpenAICompatible(providers.OpenAIConfig{
		BaseURL: server.URL,
		APIKey:  apiKey,
		Model:   "model-v1",
		Client:  server.Client(),
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	_, err = provider.Complete(context.Background(), protocol.CompletionRequest{})
	if err == nil {
		t.Fatalf("expected HTTP error")
	}
	if strings.Contains(err.Error(), apiKey) || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("error was not redacted: %v", err)
	}
}

func TestOpenAICompatibleRejectsTrailingJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"choices":[{"message":{"content":"ok"}}]}{"second":true}`)
	}))
	defer server.Close()

	provider, err := providers.NewOpenAICompatible(providers.OpenAIConfig{
		BaseURL: server.URL,
		Model:   "model-v1",
		Client:  server.Client(),
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	_, err = provider.Complete(context.Background(), protocol.CompletionRequest{})
	if err == nil || !strings.Contains(err.Error(), "trailing JSON") {
		t.Fatalf("trailing JSON error = %v", err)
	}
}

func TestOpenAICompatibleBoundsCumulativeRequest(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requests++
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer server.Close()

	provider, err := providers.NewOpenAICompatible(providers.OpenAIConfig{
		BaseURL:         server.URL,
		Model:           "model-v1",
		Client:          server.Client(),
		MaxRequestBytes: 2048,
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if _, err := provider.Complete(context.Background(), protocol.CompletionRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: "small"}},
	}); err != nil {
		t.Fatalf("small request failed: %v", err)
	}
	_, err = provider.Complete(context.Background(), protocol.CompletionRequest{
		Messages: []protocol.Message{
			{Role: protocol.RoleUser, Content: "small"},
			{Role: protocol.RoleAssistant, Content: strings.Repeat("x", 4096)},
			{Role: protocol.RoleUser, Content: "continue"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "request exceeds") {
		t.Fatalf("oversized cumulative request error = %v", err)
	}
	if requests != 1 {
		t.Fatalf("HTTP requests = %d, oversized request was sent", requests)
	}
}

func TestOpenAICompatibleAppliesOutputBound(t *testing.T) {
	observedMaxTokens := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
		}
		var decoded struct {
			MaxTokens int `json:"max_tokens"`
		}
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Errorf("decode request: %v", err)
		}
		observedMaxTokens = decoded.MaxTokens
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer server.Close()

	provider, err := providers.NewOpenAICompatible(providers.OpenAIConfig{
		BaseURL:         server.URL,
		Model:           "model-v1",
		Client:          server.Client(),
		MaxOutputTokens: 77,
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if _, err := provider.Complete(context.Background(), protocol.CompletionRequest{}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if observedMaxTokens != 77 {
		t.Fatalf("max_tokens = %d, want 77", observedMaxTokens)
	}
}

func TestOpenAICompatibleRedactsSecretAcrossHTTPErrorBoundary(t *testing.T) {
	const apiKey = "boundary-prefix-secret-0123456789"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		message := strings.Repeat("p", 500) + apiKey + "tail"
		_, _ = io.WriteString(writer, `{"error":{"message":"`+message+`"}}`)
	}))
	defer server.Close()

	provider, err := providers.NewOpenAICompatible(providers.OpenAIConfig{
		BaseURL: server.URL,
		APIKey:  apiKey,
		Model:   "model-v1",
		Client:  server.Client(),
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	_, err = provider.Complete(context.Background(), protocol.CompletionRequest{})
	if err == nil {
		t.Fatalf("expected HTTP error")
	}
	if strings.Contains(err.Error(), apiKey) || strings.Contains(err.Error(), apiKey[:12]) {
		t.Fatalf("error leaked the cross-boundary secret: %v", err)
	}
	if !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("error lost the HTTP status after redaction: %v", err)
	}
}

func TestOpenAICompatibleDoesNotFollowRedirects(t *testing.T) {
	redirectHits := 0
	target := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		redirectHits++
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"choices":[{"message":{"content":"should not arrive"}}]}`)
	}))
	defer target.Close()

	source := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, target.URL, http.StatusFound)
	}))
	defer source.Close()

	provider, err := providers.NewOpenAICompatible(providers.OpenAIConfig{
		BaseURL: source.URL,
		Model:   "model-v1",
		Client:  source.Client(),
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	_, err = provider.Complete(context.Background(), protocol.CompletionRequest{})
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("redirect error = %v, want HTTP 302", err)
	}
	if redirectHits != 0 {
		t.Fatalf("redirect target received %d request(s), want 0", redirectHits)
	}
}
