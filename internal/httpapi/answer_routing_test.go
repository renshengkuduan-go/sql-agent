package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sql-agent/internal/config"
	"sql-agent/internal/datasource"
	"sql-agent/internal/identity"
	"sql-agent/internal/llm"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
)

func TestAnswerAutomaticallyRoutesAllAuthorizedSourcesWithoutDefaultSchema(t *testing.T) {
	root := t.TempDir()
	principal := identity.Principal{Subject: "alice", Role: "user"}
	token := strings.Repeat("a", 64)
	hash := sha256.Sum256([]byte(token))
	keyPath := filepath.Join(root, "keys.json")
	keys, _ := json.Marshal(identity.File{Keys: []identity.Key{{Subject: principal.Subject, Role: principal.Role, Hash: hex.EncodeToString(hash[:])}}})
	if err := os.WriteFile(keyPath, keys, 0600); err != nil {
		t.Fatal(err)
	}
	defaultCatalog := sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: "system_only", AllowedRoles: []string{"admin"}, Columns: []sqlagent.Column{{Name: "id"}}}}}
	data, _ := json.Marshal(defaultCatalog)
	catalogPath := filepath.Join(root, "catalog.json")
	if err := os.WriteFile(catalogPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	manager := &datasource.Manager{Directory: filepath.Join(root, "connections"), Discover: func(_ context.Context, cfg config.MySQLConfig) (sqlagent.Catalog, error) {
		name := "orders"
		if cfg.Database == "hr" {
			name = "employees"
		}
		if cfg.Database == "secret" {
			name = "private_secret_marker"
		}
		return sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: name, Description: cfg.Database, Columns: []sqlagent.Column{{Name: "id", Type: "bigint"}, {Name: "created_at", Type: "datetime"}}}}}, nil
	}}
	defer manager.Close()
	save := func(p identity.Principal, db string) datasource.Connection {
		item, err := manager.Save(context.Background(), p, "", datasource.Change{Name: db, Database: db, Host: "localhost", Username: "reader"})
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	commerce, hr := save(principal, "commerce"), save(principal, "hr")
	secret := save(identity.Principal{Subject: "bob", Role: "user"}, "secret")
	mode := "route"
	executions, routes, retrievals := 0, 0, 0
	var routedHistory []llm.Message
	manager.Open = func(cfg config.Config, catalog sqlagent.Catalog, store *service.Store) (*service.Service, func(), error) {
		svc := &service.Service{Store: store, Engine: func(context.Context) (sqlagent.Engine, error) {
			step := 0
			e := sqlagent.Engine{Catalog: catalog, DataSourceID: cfg.DataSourceFingerprint(), Loop: sqlagent.LoopLimits{MaxTokens: 256000}}
			e.Judge = func(_ context.Context, request llm.Request) (llm.Response, error) {
				tool := request.Tools[0].Function.Name
				var args []byte
				if tool == "route_question" {
					routes++
					var input struct {
						Sources      []sqlagent.RoutingSource `json:"sources"`
						Conversation []llm.Message            `json:"conversation"`
					}
					if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil {
						t.Fatal(err)
					}
					if len(input.Sources) != 2 || strings.Contains(request.Messages[1].Content, "private_secret_marker") || strings.Contains(request.Messages[1].Content, "system_only") {
						t.Fatal("unauthorized directory entered router")
					}
					routedHistory = input.Conversation
					decision, id, clarification := "route", commerce.ID, ""
					if mode == "forge" {
						id = secret.ID
					}
					if mode == "clarify" {
						decision, id, clarification = "clarify", "", "你指的是客户订单还是配送任务？"
					}
					if mode == "no_match" {
						decision, id = "no_match", ""
					}
					tables := []string{}
					if decision == "route" {
						tables = []string{"orders"}
					}
					if mode == "forge_table" {
						tables = []string{"private_secret_marker"}
					}
					args, _ = json.Marshal(map[string]any{"decision": decision, "source_id": id, "question": "查询最新一条订单号", "clarification": clarification, "tables": tables})
				} else {
					retrievals++
					var input struct {
						Candidates []struct {
							Kind string `json:"kind"`
							ID   string `json:"id"`
						} `json:"candidates"`
					}
					if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil {
						t.Fatal(err)
					}
					items := []map[string]any{}
					for _, c := range input.Candidates {
						items = append(items, map[string]any{"kind": c.Kind, "id": c.ID, "relevance": 100, "applicability": 100, "reason": "当前字段充分", "suitability": "usable"})
					}
					args, _ = json.Marshal(map[string]any{"overall_score": 100, "coverage_score": 100, "conflict": false, "items": items, "checks": fixtureAnswerChecks([]string{"business_object", "metric_definition", "filters", "time_scope", "joins", "aggregation_grain", "output_shape"}, "orders"), "missing_facts": []string{}, "decision": "proceed", "search_query": "", "clarification": ""})
				}
				return llm.Response{TotalTokens: 50, Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: "judge", Type: "function", Function: llm.FunctionCall{Name: tool, Arguments: string(args)}}}}}, nil
			}
			e.ReviewSQL = fixtureAnswerSQLReview
			e.Chat = func(context.Context, llm.Request) (llm.Response, error) {
				if cfg.MySQL.Database != "commerce" {
					t.Fatal("planned against wrong source")
				}
				actions := []struct{ name, args string }{{"select_schema", `{"tables":[{"table":"orders","columns":["id","created_at"],"purpose":"最近订单"}]}`}, {"check_sql", `{"sql":"SELECT id FROM orders ORDER BY created_at DESC LIMIT 1"}`}, {"explain_sql", `{}`}, {"request_approval", `{}`}}
				if step >= len(actions) {
					t.Fatal("unexpected planning call")
				}
				action := actions[step]
				step++
				return llm.Response{TotalTokens: 50, Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: fmt.Sprint("action-", step), Type: "function", Function: llm.FunctionCall{Name: action.name, Arguments: action.args}}}}}, nil
			}
			e.Inspect = func(context.Context, string) (sqlagent.Cost, error) { return sqlagent.Cost{EstimatedRows: 1}, nil }
			e.Executor = func(context.Context, string) (string, error) {
				if cfg.MySQL.Database != "commerce" {
					t.Fatal("executed wrong source")
				}
				executions++
				return `[{"id":1500}]`, nil
			}
			return e, nil
		}}
		return svc, func() {}, nil
	}
	routingStore, err := service.NewStore(filepath.Join(root, "routing"))
	if err != nil {
		t.Fatal(err)
	}
	defer routingStore.Close()
	handler := New(&service.Service{}, keyPath, Options{RoutingStore: routingStore, Connections: manager, CatalogFile: catalogPath, ModelConfigured: true, RequestsPerMinute: 200})
	call := func(method, path, body, source string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Data-Source", source)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	w := call("POST", "/api/answers", `{"question":"最近的订单号"}`, hr.ID)
	var answer response
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || answer.Status != "answered" || answer.SourceID != commerce.ID || executions != 1 || routes != 1 || retrievals != 1 || answer.Related != nil {
		t.Fatal("automatic routing failed", w.Body.String())
	}
	for _, word := range []string{`"confidence":`, `"sql":`, `"related":`, `选择库`, `确认库表`} {
		if strings.Contains(w.Body.String(), word) {
			t.Fatal("technical selection exposed", w.Body.String())
		}
	}
	w = call("POST", "/api/answers", fmt.Sprintf(`{"question":"只要最新一条","session_id":%q}`, answer.SessionID), commerce.ID)
	if w.Code != 200 || executions != 2 || len(routedHistory) != 1 || routedHistory[0].Content != "最近的订单号" {
		t.Fatal("follow-up lost authorized history", w.Body.String())
	}
	sessions := call("GET", "/api/answer-sessions", "", "default")
	if sessions.Code != 200 || !strings.Contains(sessions.Body.String(), commerce.ID) || strings.Contains(sessions.Body.String(), secret.ID) {
		t.Fatal("global history authorization failed", sessions.Body.String())
	}
	for _, scenario := range []struct{ mode, status string }{{"forge", "unavailable"}, {"forge_table", "unavailable"}, {"clarify", "need_clarification"}, {"no_match", "no_match"}} {
		mode = scenario.mode
		before := executions
		w = call("POST", "/api/answers", `{"question":"业务问题"}`, "default")
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || answer.Status != scenario.status || executions != before || answer.Related != nil || technicalSelection.MatchString(answer.Answer) {
			t.Fatal("unsafe source fallback", w.Body.String())
		}
	}
	mode = "clarify"
	w = call("POST", "/api/answers", `{"question":"最近的业务单号"}`, "default")
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.SessionID == "" {
		t.Fatal("routing clarification has no persistent session", w.Body.String())
	}
	pendingID := answer.SessionID
	if restored := call("GET", "/api/sessions/"+pendingID, "", "default"); restored.Code != 200 || !strings.Contains(restored.Body.String(), "最近的业务单号") {
		t.Fatal("routing history could not restore", restored.Body.String())
	}
	mode = "route"
	before := executions
	w = call("POST", "/api/answers", fmt.Sprintf(`{"question":"客户订单","session_id":%q}`, pendingID), "default")
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.Status != "answered" || executions != before+1 || len(routedHistory) != 2 || routedHistory[0].Content != "最近的业务单号" || routedHistory[1].Role != "assistant" {
		t.Fatal("routing clarification lost business dialogue", w.Body.String(), routedHistory)
	}
	if answer.SessionID == pendingID {
		t.Fatal("routing session reused as source-bound execution session")
	}
	if restored := call("GET", "/api/sessions/"+answer.SessionID, "", commerce.ID); restored.Code != 200 || !strings.Contains(restored.Body.String(), "最近的业务单号") || !strings.Contains(restored.Body.String(), "客户订单") {
		t.Fatal("original business requirements were not carried into the source session", restored.Body.String())
	}
	if sessions := call("GET", "/api/answer-sessions", "", "default"); strings.Contains(sessions.Body.String(), pendingID) {
		t.Fatal("resolved routing session still listed")
	}
}
