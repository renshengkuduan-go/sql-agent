package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sql-agent/internal/llm"
	"strings"
	"testing"
	"time"
)

func TestCompleteUsesCompatibleProtocol(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-model-key" {
			t.Error("model request contract changed")
		}
		var body struct {
			Model    string                           `json:"model"`
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "test-model" || len(body.Messages) != 2 || body.Messages[0].Role != "system" || body.Messages[1].Content != "question" {
			t.Error("invalid model request payload")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"SELECT 1"}}]}`))
	}))
	defer server.Close()
	answer, err := New(server.URL+"/v1/", "test-model", "test-model-key", time.Second).Complete(context.Background(), "system", "question")
	if err != nil || answer != "SELECT 1" {
		t.Fatalf("completion failed: %q %v", answer, err)
	}
}

func TestNativeToolCallAndObservationWireProtocol(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools      []llm.Tool    `json:"tools"`
			Messages   []llm.Message `json:"messages"`
			ToolChoice string        `json:"tool_choice"`
			Parallel   bool          `json:"parallel_tool_calls"`
			MaxTokens  int           `json:"max_tokens"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Tools) != 1 || body.ToolChoice != "required" || body.Parallel || body.MaxTokens != 512 || len(body.Messages) != 4 || body.Messages[3].ToolCallID != "previous" {
			t.Error("native function calling request contract violated")
		}
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"next","type":"function","function":{"name":"ask_user","arguments":"{\"question\":\"which?\"}"}}]}}],"usage":{"total_tokens":123}}`))
	}))
	defer server.Close()
	request := llm.Request{Tools: []llm.Tool{{Type: "function", Function: llm.Function{Name: "ask_user", Parameters: map[string]any{"type": "object"}}}}, MaxTokens: 512, Messages: []llm.Message{{Role: "system", Content: "rules"}, {Role: "user", Content: "question"}, {Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "previous", Type: "function", Function: llm.FunctionCall{Name: "check_sql", Arguments: "{}"}}}}, {Role: "tool", ToolCallID: "previous", Content: `{"ok":false}`}}}
	response, err := New(server.URL, "test", "key", time.Second).Chat(context.Background(), request)
	if err != nil || len(response.Message.ToolCalls) != 1 || response.Message.ToolCalls[0].Function.Name != "ask_user" || response.TotalTokens != 123 {
		t.Fatalf("tool response not parsed: %+v %v", response, err)
	}
}

func TestModelFailuresDoNotExposeUpstreamBodies(t *testing.T) {
	for _, test := range []struct {
		status int
		body   string
	}{{401, "secret-from-upstream"}, {400, `{"error":{"code":"secret-from-upstream","message":"secret-from-upstream"}}`}, {200, `{"choices":[]}`}, {200, strings.Repeat("x", (1<<20)+1)}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(test.status)
			_, _ = w.Write([]byte(test.body))
		}))
		_, err := New(server.URL, "test", "key", time.Second).Complete(context.Background(), "system", "input")
		server.Close()
		if err == nil || strings.Contains(err.Error(), "secret-from-upstream") {
			t.Fatalf("invalid response handling: %v", err)
		}
	}
}

func TestIncompleteCompletionRetainsUsageWithoutReturningPartialTools(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"length","message":{"content":"private-partial-output"}}],"usage":{"prompt_tokens":100,"completion_tokens":200,"total_tokens":300}}`))
	}))
	defer server.Close()
	response, err := New(server.URL, "test", "key", time.Second).Chat(context.Background(), llm.Request{})
	if !errors.Is(err, llm.ErrIncompleteCompletion) || response.TotalTokens != 300 || response.Message.Content != "" || len(response.Message.ToolCalls) != 0 {
		t.Fatalf("incomplete output must fail with usage only: %+v %v", response, err)
	}
}
