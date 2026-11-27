package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"sql-agent/internal/llm"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
	"time"
)

func TestAnswerRouteUsesEvidenceNotScoresAndHidesInternals(t *testing.T) {
	for _, item := range []struct {
		name     string
		scores   []int
		answered bool
		retry    bool
		overCost bool
		missing  bool
	}{{"low_supported", []int{0}, true, false, false, false}, {"at90_supported", []int{90}, true, false, false, false}, {"at95_supported", []int{95}, true, false, false, false}, {"high_supported", []int{100}, true, false, false, false}, {"missing_fact_at100", []int{100}, false, false, false, true}, {"costLimit", []int{100}, false, false, true, false}} {
		t.Run(item.name, func(t *testing.T) {
			root := t.TempDir()
			token := strings.Repeat("a", 64)
			hash := sha256.Sum256([]byte(token))
			keyPath := filepath.Join(root, "keys.json")
			b, _ := json.Marshal(identity.File{Keys: []identity.Key{{Subject: "alice", Role: "user", Hash: hex.EncodeToString(hash[:])}}})
			_ = os.WriteFile(keyPath, b, 0600)
			catalog := sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: "orders", Description: "订单记录", AllowedRoles: []string{"user"}, Columns: []sqlagent.Column{{Name: "id", Type: "bigint"}}}}}
			catalogPath := filepath.Join(root, "catalog.json")
			b, _ = json.Marshal(catalog)
			_ = os.WriteFile(catalogPath, b, 0600)
			store, err := service.NewStore(filepath.Join(root, "reviews"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			judgeCalls, plannerCalls, executions := 0, 0, 0
			engine := sqlagent.Engine{Catalog: catalog, DataSourceID: "lab", Loop: sqlagent.LoopLimits{MaxTokens: 256000}}
			engine.ReviewSQL = fixtureAnswerSQLReview
			engine.Judge = func(_ context.Context, request llm.Request) (llm.Response, error) {
				if judgeCalls >= len(item.scores) {
					t.Fatal("extra judge call")
				}
				score := item.scores[judgeCalls]
				judgeCalls++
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
					items = append(items, map[string]any{"kind": c.Kind, "id": c.ID, "relevance": score, "applicability": score, "reason": "依据当前字段", "suitability": "usable"})
				}
				checks := fixtureAnswerChecks([]string{"business_object", "metric_definition", "filters", "time_scope", "joins", "aggregation_grain", "output_shape"}, "orders")
				decision, clarification := "proceed", ""
				missing := []string{}
				if item.missing {
					decision, clarification = "clarify", "请补充实际采购成本和核算口径。"
					checks[1]["status"] = "needs_user"
					checks[1]["reason"] = "缺少实际采购成本"
					missing = []string{"实际采购成本"}
				}
				args, _ := json.Marshal(map[string]any{"overall_score": score, "coverage_score": score, "conflict": false, "items": items, "checks": checks, "missing_facts": missing, "decision": decision, "search_query": "订单数量", "clarification": clarification})
				return llm.Response{TotalTokens: 25, Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: fmt.Sprint("judge-", judgeCalls), Type: "function", Function: llm.FunctionCall{Name: "submit_retrieval_evaluation", Arguments: string(args)}}}}}, nil
			}
			engine.Chat = func(context.Context, llm.Request) (llm.Response, error) {
				actions := []struct{ name, args string }{{"select_schema", `{"tables":[{"table":"orders","columns":["id"],"purpose":"统计订单数量"}]}`}, {"check_sql", `{"sql":"SELECT COUNT(*) AS total FROM orders"}`}, {"explain_sql", `{}`}, {"request_approval", `{}`}}
				if plannerCalls >= len(actions) {
					t.Fatal("extra planner call")
				}
				action := actions[plannerCalls]
				plannerCalls++
				return llm.Response{TotalTokens: 25, Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: fmt.Sprint("tool-", plannerCalls), Type: "function", Function: llm.FunctionCall{Name: action.name, Arguments: action.args}}}}}, nil
			}
			engine.Inspect = func(context.Context, string) (sqlagent.Cost, error) {
				if item.overCost {
					return sqlagent.Cost{}, sqlagent.ErrQueryCostLimit
				}
				return sqlagent.Cost{EstimatedRows: 12, QueryCost: 1}, nil
			}
			engine.Executor = func(_ context.Context, query string) (string, error) {
				executions++
				if !strings.HasPrefix(strings.ToLower(query), "select") {
					t.Fatal("unsafe execution")
				}
				return `[{"total":12}]`, nil
			}
			engineUnavailable, factoryCalls := false, 0
			svc := &service.Service{Store: store, Metadata: func(context.Context) (sqlagent.Engine, error) { return engine, nil }, Engine: func(context.Context) (sqlagent.Engine, error) {
				factoryCalls++
				if engineUnavailable {
					return sqlagent.Engine{}, errors.New("database offline")
				}
				return engine, nil
			}}
			handler := New(svc, keyPath, Options{CatalogFile: catalogPath, DataSource: "测试库", DatabaseName: "lab", ModelConfigured: true})
			call := func(method, path, body string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w
			}
			w := call("POST", "/api/answers", `{"question":"统计订单数量"}`)
			if w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			var result response
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			record, err := store.Get(result.QueryID, "alice")
			if err != nil {
				t.Fatal(err)
			}
			if !result.ConfidenceRoute || record.Trace.Confidence == nil || record.Trace.Confidence.Retried != item.retry || judgeCalls != len(item.scores) {
				t.Fatal("wrong confidence contract", w.Body.String())
			}
			for _, forbidden := range []string{`"sql":`, `"plan":`, `"steps":`, `"confidence":`, `"score":`, `"retried":`, `"evidence_decision":`, `"sql_reviews":`, `"checks":`, `"suitability":`, `评测`, `SELECT`, `select COUNT`} {
				if strings.Contains(w.Body.String(), forbidden) {
					t.Fatal("answer exposed implementation details", w.Body.String())
				}
			}
			if item.answered {
				if result.Status != "answered" || !strings.Contains(result.Answer, "12") || executions != 1 || result.Related != nil {
					t.Fatal("high score did not return facts", w.Body.String())
				}
				confidenceStep, humanStep := false, false
				for _, step := range record.Trace.Steps {
					confidenceStep = confidenceStep || step.Name == "confidence_authorization"
					humanStep = humanStep || step.Name == "human_approval"
				}
				if !confidenceStep || humanStep {
					t.Fatal("automatic authorization mislabeled as a human approval")
				}
				if _, err := svc.AnswerConfidently(context.Background(), identity.Principal{Subject: "alice", Role: "user"}, result.QueryID); err == nil || executions != 1 {
					t.Fatal("automatic execution replayed")
				}
				if restored := call("GET", "/api/queries/"+result.QueryID, ""); strings.Contains(restored.Body.String(), `"sql":`) || strings.Contains(restored.Body.String(), `"confidence":`) {
					t.Fatal("history exposed SQL or internal scores")
				}
				session := call("GET", "/api/sessions/"+result.SessionID, "")
				if session.Code != 200 || strings.Contains(session.Body.String(), "COUNT(*)") || strings.Contains(session.Body.String(), `\"sql\"`) || strings.Contains(session.Body.String(), `\"confidence\"`) {
					t.Fatal("conversation exposed SQL or internal scores", session.Body.String())
				}
				if result.Memory == nil || result.Memory.Hit || result.MemoryUnavailable {
					t.Fatal("successful result was not remembered", w.Body.String())
				}
				// Persisted snapshots work after restart and with the DB/model offline.
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
				store, err = service.NewStore(filepath.Join(root, "reviews"))
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				svc.Store = store
				engineUnavailable = true
				beforeFactories := factoryCalls
				// Keep source metadata stable across the simulated restart.
				handler = New(svc, keyPath, Options{CatalogFile: catalogPath, DataSource: "测试库", DatabaseName: "lab", ModelConfigured: false})
				for _, sessionID := range []string{"", result.SessionID, result.SessionID} {
					body, _ := json.Marshal(map[string]any{"question": "统计订单数量", "session_id": sessionID})
					cached := call("POST", "/api/answers", string(body))
					var got response
					if err := json.Unmarshal(cached.Body.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
					if got.Status != "answered" || got.Memory == nil || !got.Memory.Hit || got.Memory.ExpiresAt != result.Memory.ExpiresAt || !strings.Contains(got.Answer, "12") || got.SessionID == "" || executions != 1 || factoryCalls != beforeFactories {
						t.Fatal("hit did not bypass model/DB", cached.Body.String())
					}
					if sessionID == "" && got.SessionID == result.SessionID {
						t.Fatal("new conversation reused the old session")
					}
				}
				streamRequest := httptest.NewRequest("POST", "/api/answers", strings.NewReader(`{"question":"统计订单数量"}`))
				streamRequest.Header.Set("Authorization", "Bearer "+token)
				streamRequest.Header.Set("Content-Type", "application/json")
				streamRequest.Header.Set("Accept", "text/event-stream")
				stream := httptest.NewRecorder()
				handler.ServeHTTP(stream, streamRequest)
				if !strings.Contains(stream.Body.String(), `"type":"result"`) || !strings.Contains(stream.Body.String(), `"hit":true`) || strings.Contains(stream.Body.String(), `"stage":"planning"`) || factoryCalls != beforeFactories {
					t.Fatal("streamed memory hit failed", stream.Body.String())
				}
				// A different business question and policy must not reuse this result.
				for _, body := range []string{`{"question":"那上个月呢"}`} {
					miss := call("POST", "/api/answers", body)
					var got response
					_ = json.Unmarshal(miss.Body.Bytes(), &got)
					if got.Status != "unavailable" || got.Memory != nil {
						t.Fatal("unsafe result reuse", miss.Body.String())
					}
				}
				engine.PolicyVersion = "new"
				miss := call("POST", "/api/answers", `{"question":"统计订单数量"}`)
				if strings.Contains(miss.Body.String(), `"status":"answered"`) {
					t.Fatal("policy change did not invalidate result")
				}
				engine.PolicyVersion = ""
				// Expiration must take the normal miss path at the HTTP boundary too.
				memoryPaths, err := filepath.Glob(filepath.Join(root, "reviews", "result-memory", "*", "*.json"))
				if err != nil || len(memoryPaths) == 0 {
					t.Fatal("no persisted result memory", err)
				}
				for _, path := range memoryPaths {
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					var memory service.ResultMemory
					if err := json.Unmarshal(data, &memory); err != nil {
						t.Fatal(err)
					}
					memory.SavedAt = time.Now().UTC().Add(-11 * time.Minute)
					memory.ExpiresAt = memory.SavedAt.Add(service.ResultMemoryTTL)
					data, _ = json.Marshal(memory)
					if err := os.WriteFile(path, data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				expired := call("POST", "/api/answers", `{"question":"统计订单数量"}`)
				if strings.Contains(expired.Body.String(), `"status":"answered"`) {
					t.Fatal("expired result returned", expired.Body.String())
				}
				// A forced refresh executes normally, then replaces the stored snapshot.
				engineUnavailable = false
				judgeCalls = 0
				plannerCalls = 0
				handler = New(svc, keyPath, Options{CatalogFile: catalogPath, DataSource: "测试库", DatabaseName: "lab", ModelConfigured: true})
				refreshed := call("POST", "/api/answers", `{"question":"统计订单数量","refresh":true}`)
				var fresh response
				_ = json.Unmarshal(refreshed.Body.Bytes(), &fresh)
				if fresh.Status != "answered" || fresh.Memory == nil || fresh.Memory.Hit || executions != 2 || fresh.QueryID == result.QueryID {
					t.Fatal("refresh failed", refreshed.Body.String())
				}
				// A result rejected by its owner cannot be replayed from any alias.
				if err := svc.Feedback(context.Background(), identity.Principal{Subject: "alice", Role: "user"}, fresh.QueryID, false); err != nil {
					t.Fatal(err)
				}
				engineUnavailable = true
				blocked := call("POST", "/api/answers", `{"question":"统计订单数量"}`)
				if strings.Contains(blocked.Body.String(), `"status":"answered"`) {
					t.Fatal("negative feedback reused a rejected result", blocked.Body.String())
				}
			} else {
				expectedCalls := 0
				if item.overCost {
					expectedCalls = 3
					if !strings.Contains(result.Answer, "资源限制") {
						t.Fatal("cost limit did not ask for explicit scope consent", w.Body.String())
					}
				}
				if result.Status != "need_clarification" || executions != 0 || plannerCalls != expectedCalls || result.Related != nil || technicalSelection.MatchString(result.Answer) {
					t.Fatal("blocked answer planned or executed SQL", w.Body.String())
				}
			}
			// Existing on-disk sessions from the previous UI must also be redacted.
			sessionPath := filepath.Join(root, "reviews", "sessions", result.SessionID+".json")
			saved, err := os.ReadFile(sessionPath)
			if err != nil {
				t.Fatal(err)
			}
			var legacy map[string]any
			if err := json.Unmarshal(saved, &legacy); err != nil {
				t.Fatal(err)
			}
			messages := legacy["messages"].([]any)
			messages[len(messages)-1].(map[string]any)["content"] = `{"confidence_route":true,"confidence":{"score":95,"retried":true,"reason":"内部评测"},"planning_status":"needs_selection"}`
			saved, _ = json.Marshal(legacy)
			if err := os.WriteFile(sessionPath, saved, 0600); err != nil {
				t.Fatal(err)
			}
			restored := call("GET", "/api/sessions/"+result.SessionID, "")
			if restored.Code != 200 || strings.Contains(restored.Body.String(), `\"confidence\"`) || strings.Contains(restored.Body.String(), `\"score\"`) || strings.Contains(restored.Body.String(), "内部评测") {
				t.Fatal("old session exposed evaluator internals", restored.Body.String())
			}
			before := executions
			for _, body := range []string{`{"question":"x","confidence":100}`, `{"question":"x","sql":"SELECT 1"}`, `{"question":"x","role":"admin"}`, `{"question":"x","evidence_decision":{"state":"ready"}}`, `{"question":"x","sql_reviews":[{"decision":"accept"}]}`} {
				if forged := call("POST", "/api/answers", body); forged.Code != 400 {
					t.Fatal("client controlled automatic authorization")
				}
			}
			if executions != before {
				t.Fatal("forged score executed")
			}
		})
	}
}

func fixtureAnswerChecks(aspects []string, table string) []map[string]any {
	checks := []map[string]any{}
	for _, aspect := range aspects {
		checks = append(checks, map[string]any{"aspect": aspect, "status": "supported", "reason": "当前真实字段支持该要求", "evidence": []map[string]any{{"kind": "schema", "id": table, "columns": []string{}}}})
	}
	return checks
}

func fixtureAnswerSQLReview(_ context.Context, request llm.Request) (llm.Response, error) {
	var input struct {
		Evidence []struct{ Kind, ID string } `json:"evidence"`
	}
	_ = json.Unmarshal([]byte(request.Messages[1].Content), &input)
	table := ""
	for _, item := range input.Evidence {
		if item.Kind == "schema" {
			table = item.ID
			break
		}
	}
	args, _ := json.Marshal(map[string]any{"decision": "accept", "checks": fixtureAnswerChecks([]string{"intent", "filters", "time_scope", "joins", "aggregation_grain", "output_shape", "null_units"}, table), "issues": []string{}, "clarification": ""})
	return llm.Response{TotalTokens: 25, Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: "review", Type: "function", Function: llm.FunctionCall{Name: "review_sql_rules", Arguments: string(args)}}}}}, nil
}
