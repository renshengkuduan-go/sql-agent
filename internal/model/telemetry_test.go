package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sql-agent/internal/llm"
	"sql-agent/internal/telemetry"
	"strings"
	"testing"
	"time"
)

func TestModelTracingOmitsPromptsCompletionsAndAPIKeys(t *testing.T) {
	var exported []telemetry.Run
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch struct {
			Post []telemetry.Run `json:"post"`
		}
		_ = json.NewDecoder(r.Body).Decode(&batch)
		exported = batch.Post
		w.WriteHeader(202)
	}))
	defer collector.Close()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"private result"}}],"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}`))
	}))
	defer provider.Close()
	tracer := telemetry.New(telemetry.Config{Enabled: true, Endpoint: collector.URL, Key: "tracing-secret"})
	ctx := telemetry.WithTracer(context.Background(), tracer)
	result, err := New(provider.URL, "test-model", "provider-secret", time.Second).Chat(ctx, llm.Request{Messages: []llm.Message{{Role: "user", Content: "private prompt"}}, MaxTokens: 20})
	if err != nil || result.Message.Content != "private result" {
		t.Fatal("model output changed", err)
	}
	deadline, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := tracer.Close(deadline); err != nil {
		t.Fatal(err)
	}
	if len(exported) != 1 || exported[0].TotalTokens != 14 || exported[0].PromptTokens != 11 || exported[0].CompletionTokens != 3 {
		t.Fatal("native LangSmith token fields missing", exported)
	}
	data, _ := json.Marshal(exported)
	for _, secret := range []string{"private prompt", "private result", "provider-secret", "tracing-secret"} {
		if strings.Contains(string(data), secret) {
			t.Fatal("model tracing leaked private data")
		}
	}
}
