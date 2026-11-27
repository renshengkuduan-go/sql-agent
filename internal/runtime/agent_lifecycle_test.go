package runtime

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sql-agent/internal/httpapi"
	"sql-agent/internal/identity"
	"sql-agent/internal/llm"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"strings"
	"sync/atomic"
	"testing"
)

// Exercise the public entry points and real model transport with deterministic
// model/DB fixtures. External model quality and DB performance are separate checks.
func TestAgentLifecycleRetrievalSSEApprovalAnalysisAndLearning(t *testing.T) {
	var learned atomic.Bool
	var sawExample atomic.Bool
	var executions atomic.Int32
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request llm.Request
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			t.Error("invalid model request")
			http.Error(w, "invalid", 400)
			return
		}
		start := 0
		for i, message := range request.Messages {
			if message.Role == "user" {
				start = i
			}
		}
		turn := 0
		for _, message := range request.Messages[start:] {
			turn += len(message.ToolCalls)
		}
		var name, args string
		if len(request.Tools) == 3 {
			switch turn {
			case 0:
				name, args = "inspect_result", `{}`
			case 1:
				last := request.Messages[len(request.Messages)-1]
				if last.Role != "tool" || !strings.Contains(last.Content, `"total":12`) {
					t.Error("executed data did not reach result-only tools")
				}
				name, args = "create_chart", `{"type":"bar","x":"product_name","y":"total"}`
			default:
				name, args = "finish_answer", `{"answer":"本次查询结果中 A 金额 12，B 金额 7。"}`
			}
		} else {
			if len(request.Tools) != 9 {
				t.Error("missing retrieval tools")
			}
			if turn == 0 {
				if !strings.Contains(request.Messages[start].Content, "paid_order_rule") {
					t.Error("knowledge enrichment missing")
				}
				var input struct {
					Examples []sqlagent.Example `json:"confirmed_examples"`
				}
				_ = json.Unmarshal([]byte(request.Messages[start].Content), &input)
				if learned.Load() && len(input.Examples) == 1 {
					sawExample.Store(true)
				}
			}
			switch turn {
			case 0:
				name, args = "search_knowledge", `{"query":"订单金额"}`
			case 1:
				name, args = "search_examples", `{"query":"订单金额"}`
			case 2:
				name, args = "select_schema", `{"tables":[{"table":"orders","columns":["product_name","amount"],"purpose":"按产品汇总订单金额"}]}`
			case 3:
				name, args = "check_sql", `{"sql":"SELECT product_name,SUM(amount) AS total FROM orders GROUP BY product_name"}`
			case 4:
				name, args = "explain_sql", `{}`
			default:
				name, args = "request_approval", `{}`
			}
		}
		call := llm.ToolCall{ID: fmt.Sprintf("call-%d", turn), Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "message": llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{call}}}}})
	}))
	defer modelServer.Close()
	cfg := runtimeConfig(t)
	// This fixture scripts the planner/analysis protocols. Judge integration has a separate fixture.
	cfg.RetrievalJudge = false
	cfg.ModelURL = modelServer.URL
	cfg.ModelName = "fixture"
	cfg.Loop.MaxTokens = 256000
	cfg.SummarizeResults = true
	catalog := sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: "orders", Description: "订单金额", AllowedRoles: []string{"admin"}, Columns: []sqlagent.Column{{Name: "product_name"}, {Name: "amount"}}}}}
	data, _ := json.Marshal(catalog)
	if err := os.WriteFile(cfg.CatalogPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg.KnowledgePath = filepath.Join(t.TempDir(), "knowledge.json")
	knowledge := sqlagent.Knowledge{Version: "1", Entries: []sqlagent.KnowledgeItem{{ID: "paid_order_rule", Title: "订单金额", Content: "按产品汇总 amount 字段", Tables: []string{"orders"}, AllowedRoles: []string{"admin"}}}}
	data, _ = json.Marshal(knowledge)
	if err := os.WriteFile(cfg.KnowledgePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	app, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	store, err := service.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	factory := func(ctx context.Context) (sqlagent.Engine, error) {
		engine, err := app.Engine(ctx)
		engine.Inspect = func(context.Context, string) (sqlagent.Cost, error) {
			return sqlagent.Cost{EstimatedRows: 2, QueryCost: 1}, nil
		}
		engine.Executor = func(context.Context, string) (string, error) {
			executions.Add(1)
			return `[{"product_name":"A","total":12},{"product_name":"B","total":7}]`, nil
		}
		return engine, err
	}
	token := strings.Repeat("a", 64)
	hash := sha256.Sum256([]byte(token))
	data, _ = json.Marshal(identity.File{Keys: []identity.Key{{Subject: "analyst", Role: "admin", Hash: hex.EncodeToString(hash[:])}}})
	authPath := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(authPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	svc := &service.Service{Store: store, Engine: factory, Analyze: app.Analyze}
	api := httptest.NewServer(httpapi.New(svc, authPath))
	defer api.Close()
	request := func(path, body string, stream bool) map[string]any {
		t.Helper()
		req, _ := http.NewRequest("POST", api.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if stream {
			req.Header.Set("Accept", "text/event-stream")
		}
		response, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != 200 && response.StatusCode != 201 {
			t.Fatalf("unexpected HTTP status %d", response.StatusCode)
		}
		var result map[string]any
		if !stream {
			if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
			return result
		}
		progress := 0
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var event struct {
				Type string          `json:"type"`
				Data json.RawMessage `json:"data"`
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event) != nil {
				t.Fatal("invalid SSE frame")
			}
			switch event.Type {
			case "progress":
				progress++
			case "result":
				_ = json.Unmarshal(event.Data, &result)
			case "error":
				t.Fatalf("stream error: %s", event.Data)
			}
		}
		if scanner.Err() != nil || progress < 3 || result == nil {
			t.Fatal("incomplete SSE lifecycle")
		}
		return result
	}
	first := request("/api/queries", `{"question":"各产品订单金额"}`, true)
	if first["status"] != "need_approval" || executions.Load() != 0 {
		t.Fatal("planning bypassed approval")
	}
	id := first["query_id"].(string)
	result := request("/api/queries/"+id+"/approve", `{"decision":"YES"}`, true)
	analysis := result["analysis"].(map[string]any)
	if result["status"] != "executed" || executions.Load() != 1 || analysis["chart"] == nil || !strings.Contains(result["answer"].(string), "12") || result["summary_unavailable"] == true {
		t.Fatalf("post-execution agent chain failed: %+v", result)
	}
	if saved := request("/api/queries/"+id+"/feedback", `{"correct":true}`, false); saved["saved"] != true {
		t.Fatal("feedback did not save example")
	}
	learned.Store(true)
	next := request("/api/queries", `{"question":"各产品订单金额"}`, true)
	if !sawExample.Load() || next["status"] != "need_approval" || executions.Load() != 1 {
		t.Fatal("confirmed case was not retrieved or executed without approval")
	}
}
