package telemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBatchHierarchyBoundedExportAndSecretFreeErrors(t *testing.T) {
	var runs []Run
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/runs/batch" || r.Header.Get("x-api-key") != "trace-key" || r.Header.Get("x-tenant-id") != "workspace" {
			t.Error("invalid LangSmith protocol")
		}
		var body struct {
			Post []Run `json:"post"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid batch")
		}
		runs = body.Post
		w.WriteHeader(202)
	}))
	defer server.Close()
	tracer := New(Config{Enabled: true, Endpoint: server.URL, Key: "trace-key", Project: "test-project", Workspace: "workspace"})
	ctx, root := Start(WithTracer(context.Background(), tracer), "request", "chain", map[string]any{"question_hash": Hash("private business question")})
	_, child := Start(ctx, "model.qwen", "llm", map[string]any{"model": "qwen-plus"})
	child.End(map[string]any{"total_tokens": 35}, context.DeadlineExceeded)
	RecordEvent(ctx, "tool", "check_sql", "ok", "ok", 3)
	Outcome(ctx, "answered", "")
	root.End(map[string]any{"completed": true}, nil)
	deadline, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := tracer.Close(deadline); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 || runs[0].Name != "request" || tracer.Stats().Exported != 3 || runs[0].Outputs["status"] != "answered" {
		t.Fatal("trace hierarchy missing", len(runs), tracer.Stats())
	}
	for _, run := range runs[1:] {
		if run.TraceID != runs[0].ID || run.ParentID != runs[0].ID || !strings.HasPrefix(run.DottedOrder, runs[0].DottedOrder+".") {
			t.Fatal("parent correlation lost")
		}
	}
	raw, _ := json.Marshal(runs)
	if strings.Contains(string(raw), "private business question") || strings.Contains(string(raw), "context deadline exceeded") || strings.Contains(string(raw), "trace-key") {
		t.Fatal("trace exposed private content")
	}
}

func TestTracingFailureAndDisabledDoNotFailCaller(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(503) }))
	defer server.Close()
	tracer := New(Config{Enabled: true, Endpoint: server.URL, Key: "key"})
	ctx, root := Start(WithTracer(context.Background(), tracer), "request", "chain", nil)
	_, child := Start(ctx, "tool", "tool", nil)
	child.End(nil, nil)
	root.End(nil, nil)
	deadline, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := tracer.Close(deadline); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || tracer.Stats().Failed != 1 {
		t.Fatal("export retries are not bounded", calls)
	}
	_, disabled := Start(WithTracer(context.Background(), New(Config{})), "request", "chain", nil)
	if disabled != nil {
		t.Fatal("disabled trace contacted exporter")
	}
}
