package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sql-agent/internal/config"
	"sql-agent/internal/llm"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
	"time"
)

func runtimeConfig(t *testing.T) config.Config {
	t.Helper()
	directory := t.TempDir()
	cfg, err := config.Load(filepath.Join(directory, "missing.env"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ModelURL = "http://127.0.0.1/v1"
	cfg.ModelName = "test"
	cfg.ModelKey = "test-key"
	// Legacy fixtures do not exercise the evaluator; dedicated tests enable it explicitly.
	cfg.RetrievalJudge = false
	cfg.MySQL = config.MySQLConfig{Host: "db", Port: "3306", Username: "reader", Database: "first", TLS: "false"}
	cfg.CatalogPath = filepath.Join(directory, "catalog.json")
	cfg.TraceDir = filepath.Join(directory, "traces")
	data, _ := json.Marshal(sqlagent.Catalog{Version: "v1", Tables: []sqlagent.Table{{Name: "orders", AllowedRoles: []string{"admin"}, Columns: []sqlagent.Column{{Name: "id"}}}}})
	if err := os.WriteFile(cfg.CatalogPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	return cfg
}
func TestPendingApprovalCannotMoveToDifferentDatabase(t *testing.T) {
	cfg := runtimeConfig(t)
	app, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	one, _ := app.Engine(context.Background())
	one.Chat = nil
	one.Generate = func(_ context.Context, system, input string) (string, error) {
		if system == sqlagent.SelectionPrompt {
			return `{"status":"ready","tables":[{"table":"orders","columns":["id"],"purpose":"count"}]}`, nil
		}
		return "SELECT COUNT(id) AS total FROM orders", nil
	}
	trace, err := one.Prepare(context.Background(), "count", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cfg.MySQL.Database = "second"
	changed, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	two, _ := changed.Engine(context.Background())
	two.Executor = func(context.Context, string) (string, error) {
		t.Fatal("old approval reached the other database")
		return "", nil
	}
	if _, err := two.Execute(context.Background(), trace, "admin"); err == nil || trace.ErrorCode != "approval_stale" {
		t.Fatal("database switch did not invalidate approval")
	}
}
func TestResultSummaryRequiresExplicitOptIn(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"summary"}}]}`))
	}))
	defer server.Close()
	cfg := runtimeConfig(t)
	cfg.ModelURL = server.URL
	app, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.Answer(context.Background(), "question", "select id from orders", `[{"id":"private-result"}]`); err != nil || calls != 0 {
		t.Fatal("result data left the service without opt-in")
	}
	cfg.SummarizeResults = true
	app, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if answer, err := app.Answer(context.Background(), "question", "select id from orders", `[]`); err != nil || answer != "summary" || calls != 1 {
		t.Fatal("explicit result summary did not use model")
	}
}

func TestRetrievalJudgeUsesSeparateModelCallInRuntime(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer qwen-test-key" {
			t.Error("judge did not use its own credentials")
		}
		var request struct {
			llm.Request
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Tools) != 1 || request.Tools[0].Function.Name != "submit_retrieval_evaluation" {
			t.Error("runtime did not use dedicated judge protocol")
		}
		if request.Model != "qwen-fixture" {
			t.Error("judge did not use its own model name")
		}
		encoded, _ := json.Marshal(map[string]any{"overall_score": 95, "coverage_score": 95, "conflict": false, "items": []map[string]any{{"kind": "schema", "id": "orders", "relevance": 95, "applicability": 95, "reason": "存在订单编号，可计数", "suitability": "usable"}}, "checks": runtimeRuleChecks([]string{"business_object", "metric_definition", "filters", "time_scope", "joins", "aggregation_grain", "output_shape"}, "orders"), "missing_facts": []string{}, "decision": "proceed", "search_query": "", "clarification": ""})
		args := string(encoded)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "judge", Type: "function", Function: llm.FunctionCall{Name: "submit_retrieval_evaluation", Arguments: args}}}}}}})
	}))
	defer server.Close()
	plannerCalls := 0
	planner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plannerCalls++
		if r.Header.Get("Authorization") != "Bearer planner-test-key" {
			t.Error("planner did not use its own credentials")
		}
		var request struct {
			llm.Request
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Model != "deepseek-fixture" || len(request.Tools) < 5 {
			t.Error("planner used wrong model protocol")
		}
		actions := []llm.FunctionCall{{Name: "select_schema", Arguments: `{"tables":[{"table":"orders","columns":["id"],"purpose":"订单计数"}]}`}, {Name: "check_sql", Arguments: `{"sql":"SELECT COUNT(id) AS total FROM orders"}`}, {Name: "explain_sql", Arguments: `{}`}, {Name: "request_approval", Arguments: `{}`}}
		if plannerCalls > len(actions) {
			t.Error("unexpected planner request")
			w.WriteHeader(500)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: fmt.Sprintf("plan-%d", plannerCalls), Type: "function", Function: actions[plannerCalls-1]}}}}}})
	}))
	defer planner.Close()
	cfg := runtimeConfig(t)
	cfg.ModelURL, cfg.ModelName, cfg.ModelKey = planner.URL, "deepseek-fixture", "planner-test-key"
	cfg.JudgeURL, cfg.JudgeName, cfg.JudgeKey = server.URL, "qwen-fixture", "qwen-test-key"
	cfg.JudgeTimeout = 7 * time.Second
	cfg.RetrievalJudge = true
	app, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	e, err := app.Engine(context.Background())
	if err != nil || e.Judge == nil {
		t.Fatal("runtime judge not wired", err)
	}
	if app.JudgeModel == app.Model || app.JudgeModel.HTTP.Timeout != 7*time.Second || e.JudgeTimeout != 7*time.Second {
		t.Fatal("judge client or timeout is shared with planner")
	}
	e.Inspect = func(context.Context, string) (sqlagent.Cost, error) { return sqlagent.Cost{EstimatedRows: 1}, nil }
	trace, err := e.Prepare(context.Background(), "统计订单记录数", "admin")
	if err != nil || trace.Status != "need_approval" || calls != 1 || plannerCalls != 4 || len(trace.Assessments) != 1 {
		t.Fatal("runtime did not run judge before planning", trace, err)
	}
	if !strings.Contains(e.ModelVersion, "deepseek-fixture") || !strings.Contains(e.JudgeModelVersion, "qwen-fixture") || trace.Assessments[0].ModelVersion != e.JudgeModelVersion || trace.JudgeModelVersion != e.JudgeModelVersion {
		t.Fatal("independent model identities absent from trace")
	}
	traceJSON, _ := json.Marshal(trace)
	if strings.Contains(string(traceJSON), "qwen-test-key") || strings.Contains(string(traceJSON), "planner-test-key") {
		t.Fatal("model credentials entered trace")
	}
	changed := e
	changed.JudgeModelVersion = "another-qwen-model"
	if _, err := changed.Execute(context.Background(), trace, "admin"); err == nil || trace.ErrorCode != "approval_stale" {
		t.Fatal("judge model switch reused old approval")
	}
	cfg.RetrievalJudge = false
	disabled, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer disabled.Close()
	engine, _ := disabled.Engine(context.Background())
	if engine.Judge != nil {
		t.Fatal("runtime ignored evaluator opt-out")
	}
}

func runtimeRuleChecks(aspects []string, table string) []map[string]any {
	checks := []map[string]any{}
	for _, aspect := range aspects {
		checks = append(checks, map[string]any{"aspect": aspect, "status": "supported", "reason": "实际字段支持此要求", "evidence": []map[string]any{{"kind": "schema", "id": table, "columns": []string{}}}})
	}
	return checks
}
