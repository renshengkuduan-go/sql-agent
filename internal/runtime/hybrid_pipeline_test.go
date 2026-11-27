package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sql-agent/internal/llm"
	"sql-agent/internal/retrieval"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/telemetry"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMonitoredHybridPipelineWithRealQdrant(t *testing.T) {
	qdrant := os.Getenv("QDRANT_TEST_URL")
	if qdrant == "" {
		t.Skip("requires QDRANT_TEST_URL; LLMs and embeddings remain local fixtures")
	}
	var mu sync.Mutex
	var exported []telemetry.Run
	plannerCalls, judgeCalls, embeddingCalls := 0, 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/runs/batch" {
			var batch struct {
				Post []telemetry.Run `json:"post"`
			}
			if json.NewDecoder(r.Body).Decode(&batch) != nil {
				t.Error("invalid trace batch")
			}
			exported = append(exported, batch.Post...)
			w.WriteHeader(202)
			return
		}
		if r.URL.Path == "/v1/embeddings" {
			embeddingCalls++
			var input struct {
				Input []string `json:"input"`
			}
			_ = json.NewDecoder(r.Body).Decode(&input)
			data := []map[string]any{}
			for i := range input.Input {
				data = append(data, map[string]any{"index": i, "embedding": []float64{1, 0, 0}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]int{"total_tokens": len(data) * 3}})
			return
		}
		if r.URL.Path != "/v1/chat/completions" {
			t.Error("unexpected fixture endpoint", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		var request struct {
			llm.Request
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		tool, args := "", ""
		if request.Model == "qwen-fixture" {
			judgeCalls++
			tool = "submit_retrieval_evaluation"
			var evidence struct {
				Candidates []sqlagent.EvidenceCandidate `json:"candidates"`
			}
			_ = json.Unmarshal([]byte(request.Messages[1].Content), &evidence)
			items := []map[string]any{}
			for _, item := range evidence.Candidates {
				items = append(items, map[string]any{"kind": item.Kind, "id": item.ID, "relevance": 100, "applicability": 100, "reason": "字段充分", "suitability": "usable"})
			}
			raw, _ := json.Marshal(map[string]any{"overall_score": 100, "coverage_score": 100, "conflict": false, "items": items, "checks": runtimeRuleChecks([]string{"business_object", "metric_definition", "filters", "time_scope", "joins", "aggregation_grain", "output_shape"}, "orders"), "missing_facts": []string{}, "decision": "proceed", "search_query": "", "clarification": ""})
			args = string(raw)
			if request.Tools[0].Function.Name == "review_sql_rules" {
				tool = "review_sql_rules"
				raw, _ := json.Marshal(map[string]any{"decision": "accept", "checks": runtimeRuleChecks([]string{"intent", "filters", "time_scope", "joins", "aggregation_grain", "output_shape", "null_units"}, "orders"), "issues": []string{}, "clarification": ""})
				args = string(raw)
			}
		} else {
			actions := []struct{ name, args string }{{"select_schema", `{"tables":[{"table":"orders","columns":["id"],"purpose":"订单计数"}]}`}, {"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM orders"}`}, {"explain_sql", `{}`}, {"request_approval", `{}`}}
			if plannerCalls >= len(actions) {
				t.Error("unexpected model repeat")
				w.WriteHeader(500)
				return
			}
			action := actions[plannerCalls]
			plannerCalls++
			tool, args = action.name, action.args
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "message": llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: fmt.Sprint(tool, plannerCalls, judgeCalls), Type: "function", Function: llm.FunctionCall{Name: tool, Arguments: args}}}}}}, "usage": map[string]int{"prompt_tokens": 15, "completion_tokens": 5, "total_tokens": 20}})
	}))
	defer server.Close()
	cfg := runtimeConfig(t)
	cfg.ModelURL = server.URL + "/v1"
	cfg.ModelName = "deepseek-fixture"
	cfg.ModelKey = "planner-fixture-secret"
	cfg.RetrievalJudge = true
	cfg.JudgeURL = server.URL + "/v1"
	cfg.JudgeName = "qwen-fixture"
	cfg.JudgeKey = "judge-fixture-secret"
	cfg.Hybrid = retrieval.Config{Enabled: true, EmbeddingURL: server.URL + "/v1", EmbeddingKey: "embedding-fixture-secret", Model: "embedding-fixture", Dimensions: 3, QdrantURL: qdrant, Collection: "sql_agent_pipeline_test_" + time.Now().UTC().Format("20060102_150405_000000"), Timeout: 5 * time.Second, TopK: 5, RRFK: 60, MinScore: 0.2}
	t.Cleanup(func() {
		request, _ := http.NewRequest(http.MethodDelete, qdrant+"/collections/"+cfg.Hybrid.Collection, nil)
		client := &http.Client{Timeout: time.Second}
		response, err := client.Do(request)
		if err == nil {
			response.Body.Close()
		}
	})
	app, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	engine, err := app.Engine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	engine.RetrievalOwner = "fixture-user"
	engine.ConfidenceRouting = true
	engine.Inspect = func(context.Context, string) (sqlagent.Cost, error) { return sqlagent.Cost{EstimatedRows: 12}, nil }
	engine.Executor = func(context.Context, string) (string, error) { return `[{"total":12}]`, nil }
	tracer := telemetry.New(telemetry.Config{Enabled: true, Endpoint: server.URL, Key: "langsmith-fixture-secret", Project: "local-integration"})
	ctx, root := telemetry.Start(telemetry.WithTracer(context.Background(), tracer), "answer.pipeline", "chain", map[string]any{"fixture": true})
	trace, err := engine.Prepare(ctx, "private fixture question: 统计订单数量", "admin")
	if err != nil || !sqlagent.CanAnswerConfidently(trace) {
		root.End(nil, err)
		t.Fatal("hybrid preparation failed", trace, err)
	}
	result, err := engine.Execute(ctx, trace, "admin")
	root.End(map[string]any{"status": trace.Status}, err)
	if err != nil || result != `[{"total":12}]` {
		t.Fatal("guarded fixture execution failed", err)
	}
	deadline, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := tracer.Close(deadline); err != nil {
		t.Fatal(err)
	}
	if embeddingCalls != 2 || plannerCalls != 4 || judgeCalls != 2 || tracer.Stats().Failed != 0 || trace.MonitoringTraceID == "" {
		t.Fatal("pipeline calls or correlation missing", embeddingCalls, plannerCalls, judgeCalls, tracer.Stats())
	}
	names := map[string]bool{}
	for _, run := range exported {
		names[run.Name] = true
		if run.TraceID != trace.MonitoringTraceID {
			t.Fatal("pipeline trace split across roots")
		}
	}
	for _, name := range []string{"answer.pipeline", "sql_agent.prepare", "retrieval.hybrid.schema", "embedding.embedding-fixture", "model.qwen-fixture", "model.deepseek-fixture", "sql_agent.execute"} {
		if !names[name] {
			t.Fatal("missing monitored pipeline stage", name)
		}
	}
	raw, _ := json.Marshal(exported)
	for _, secret := range []string{"private fixture question", "SELECT COUNT", "planner-fixture-secret", "judge-fixture-secret", "embedding-fixture-secret", "langsmith-fixture-secret"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("private content reached monitoring collector")
		}
	}
	t.Log("real Qdrant + local embedding/planner/judge + SQL guards + LangSmith batch hierarchy passed; no external model or cloud credentials were used")
}
