package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sql-agent/internal/config"
	"sql-agent/internal/httpapi"
	"sql-agent/internal/llm"
	"sql-agent/internal/service"
	"strings"
	"testing"
)

// This opt-in test uses only a local deterministic model. The MySQL connection
// and EXPLAIN/MCP reads are real; no business rows are logged or persisted.
func TestIntegrationToolLoopMemoryApprovalAndRealMySQL(t *testing.T) {
	if os.Getenv("SQL_AGENT_INTEGRATION") != "1" {
		t.Skip("set SQL_AGENT_INTEGRATION=1 to use local configured business MySQL")
	}
	project, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(project, ".env"))
	if err != nil {
		t.Fatal("integration configuration unavailable")
	}
	cfg.CatalogPath = filepath.Join(project, "config", "catalog.json")
	cfg.TraceDir = filepath.Join(t.TempDir(), "traces")
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []llm.Message `json:"messages"`
			Tools    []llm.Tool    `json:"tools"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Tools) != 9 {
			t.Error("native tool protocol missing")
			http.Error(w, "invalid model request", 400)
			return
		}
		start := 0
		question := ""
		for i, m := range request.Messages {
			if m.Role == "user" {
				start = i
				var input struct {
					Question string `json:"question"`
				}
				if json.Unmarshal([]byte(m.Content), &input) == nil {
					question = input.Question
				}
			}
		}
		name, args := "ask_user", `{"question":"订单行数还是金额合计？"}`
		if question != "看增长" {
			count := 0
			for _, m := range request.Messages[start:] {
				count += len(m.ToolCalls)
			}
			switch count {
			case 0:
				name, args = "select_schema", `{"tables":[{"table":"orders","columns":["id"],"purpose":"统计订单行数"}]}`
			case 1:
				name, args = "check_sql", `{"sql":"SELECT nonexistent_field FROM orders"}`
			case 2:
				name, args = "check_sql", `{"sql":"SELECT COUNT(id) AS total FROM orders"}`
			case 3:
				name, args = "explain_sql", `{}`
			default:
				name, args = "request_approval", `{}`
			}
			if question == "前一个" {
				history, _ := json.Marshal(request.Messages[:start])
				if !bytes.Contains(history, []byte("订单行数还是金额合计")) {
					t.Error("clarification memory missing from native model request")
				}
			}
		}
		call := llm.ToolCall{ID: fmt.Sprintf("call-%d", len(request.Messages)), Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "message": llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{call}}}}})
	}))
	defer model.Close()
	cfg.ModelURL, cfg.ModelName, cfg.ModelKey = model.URL, "integration-fixture", "not-a-real-key"
	cfg.SummarizeResults = false
	cfg.RetrievalJudge = false
	app, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := app.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	store, err := service.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := &service.Service{Store: store, Engine: app.Engine, Analyze: app.Analyze}
	api := httptest.NewServer(httpapi.New(svc, filepath.Join(project, "config", "api_keys.local.json")))
	defer api.Close()
	token, err := os.ReadFile(filepath.Join(project, "data", "local-admin-token.txt"))
	if err != nil {
		t.Fatal("local token unavailable")
	}
	request := func(method, path string, body any, expected int) map[string]any {
		t.Helper()
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		req, _ := http.NewRequest(method, api.URL+path, bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		req.Header.Set("Content-Type", "application/json")
		response, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		if response.StatusCode != expected {
			var safe struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(raw, &safe)
			t.Fatalf("%s: status=%d error=%s", path, response.StatusCode, safe.Error)
		}
		var result map[string]any
		if json.Unmarshal(raw, &result) != nil {
			t.Fatal("invalid API JSON")
		}
		return result
	}
	first := request("POST", "/api/queries", map[string]string{"question": "看增长"}, 201)
	if first["status"] != "need_clarification" {
		t.Fatal("clarification was not requested")
	}
	next := request("POST", "/api/queries/"+first["query_id"].(string)+"/refine", map[string]string{"question": "前一个"}, 201)
	if next["status"] != "need_approval" {
		t.Fatalf("bounded planner did not reach approval: status=%v code=%v", next["status"], next["error_code"])
	}
	if len(next["actions"].([]any)) != 5 {
		t.Fatal("tool repair/explain sequence incomplete")
	}
	queryID := next["query_id"].(string)
	result := request("POST", "/api/queries/"+queryID+"/approve", map[string]string{"decision": "YES"}, 200)
	if result["status"] != "executed" || result["data"] == nil {
		t.Fatal("approved real MySQL query failed")
	}
	request("POST", "/api/queries/"+queryID+"/feedback", map[string]bool{"correct": true}, 200)
	learned := request("POST", "/api/queries", map[string]string{"question": "订单行数"}, 201)
	if learned["example_count"] == nil || learned["example_count"].(float64) < 1 {
		t.Fatal("real executed query was not retrieved after confirmation")
	}
	request("POST", "/api/queries/"+queryID+"/approve", map[string]string{"decision": "YES"}, 409)
	session := request("GET", "/api/sessions/"+next["session_id"].(string), nil, 200)
	if len(session["messages"].([]any)) != 4 {
		t.Fatal("conversation did not persist both turns")
	}
	t.Log("Native tool calling, SQL repair, real EXPLAIN, clarification memory, real MCP read and replay protection passed; external model quality was not measured.")
}
