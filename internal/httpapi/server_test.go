package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPIndependentQueryLifecycleAndAuthBoundary(t *testing.T) {
	directory := t.TempDir()
	keysPath := filepath.Join(directory, "keys.json")
	tokens := []string{strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)}
	keys := identity.File{}
	for i, subject := range []string{"alice", "bob", "reader"} {
		hash := sha256.Sum256([]byte(tokens[i]))
		role := "admin"
		if subject == "reader" {
			role = "user"
		}
		keys.Keys = append(keys.Keys, identity.Key{Subject: subject, Role: role, Hash: hex.EncodeToString(hash[:])})
	}
	data, _ := json.Marshal(keys)
	if err := os.WriteFile(keysPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := service.NewStore(filepath.Join(directory, "reviews"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var calls atomic.Int32
	engine := sqlagent.Engine{Catalog: sqlagent.Catalog{Version: "v1", Tables: []sqlagent.Table{{Name: "orders", AllowedRoles: []string{"admin"}, Columns: []sqlagent.Column{{Name: "id"}}}}}, Generate: func(_ context.Context, system, input string) (string, error) {
		if system == sqlagent.SelectionPrompt {
			var inputData struct {
				Question string `json:"question"`
			}
			_ = json.Unmarshal([]byte(input), &inputData)
			if inputData.Question == "增长" {
				return `{"status":"clarify","question":"请明确增长口径。"}`, nil
			}
			return `{"status":"ready","tables":[{"table":"orders","columns":["id"],"purpose":"订单行数"}]}`, nil
		}
		return "SELECT COUNT(*) AS total FROM orders", nil
	}, Executor: func(context.Context, string) (string, error) { calls.Add(1); return `[{"total":42}]`, nil }}
	svc := &service.Service{Store: store, Engine: func(context.Context) (sqlagent.Engine, error) { return engine, nil }, TTL: time.Minute}
	server := httptest.NewServer(New(svc, keysPath))
	defer server.Close()
	request := func(method, path, token, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var result map[string]any
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, result
	}
	if status, _ := request("GET", "/health", "", ""); status != 200 {
		t.Fatal("health requires unrelated RAG dependencies")
	}
	if status, _ := request("POST", "/api/queries", "", `{"question":"订单数"}`); status != 401 {
		t.Fatal("unauthenticated query accepted")
	}
	for _, body := range []string{`{"question":"订单数","role":"admin"}`, `{"question":"订单数","sql":"DELETE FROM orders"}`, `{"question":"订单数"} {}`, `{"question":""}`} {
		if status, _ := request("POST", "/api/queries", tokens[0], body); status != 400 {
			t.Fatalf("invalid HTTP request accepted: %s", body)
		}
	}
	status, result := request("POST", "/api/queries", tokens[0], `{"question":"订单总行数"}`)
	if status != 201 || result["status"] != "need_approval" || calls.Load() != 0 {
		t.Fatalf("prepare executed before approval: %d %+v", status, result)
	}
	id := result["query_id"].(string)
	if status, _ := request("POST", "/api/queries/"+id+"/feedback", tokens[0], `{"correct":true}`); status != 409 {
		t.Fatal("pending query accepted as correct example")
	}
	if status, _ := request("GET", "/api/queries/"+id, tokens[1], ""); status != 404 {
		t.Fatal("review leaked to another identity")
	}
	if status, _ := request("POST", "/api/queries/"+id+"/approve", tokens[0], `{"decision":"not YES"}`); status != 400 {
		t.Fatal("substring approval accepted")
	}
	status, result = request("POST", "/api/queries/"+id+"/approve", tokens[0], `{"decision":"YES"}`)
	if status != 200 || result["status"] != "executed" || result["data"] == nil || calls.Load() != 1 {
		t.Fatalf("approved query failed: %d %+v", status, result)
	}
	if result["analysis"] == nil {
		t.Fatal("result analysis missing")
	}
	if status, _ := request("POST", "/api/queries/"+id+"/feedback", tokens[1], `{"correct":true}`); status != 404 {
		t.Fatal("another user saved query memory")
	}
	if status, _ := request("POST", "/api/queries/"+id+"/feedback", tokens[0], `{}`); status != 400 {
		t.Fatal("implicit feedback accepted")
	}
	if status, result := request("POST", "/api/queries/"+id+"/feedback", tokens[0], `{"correct":true}`); status != 200 || result["saved"] != true {
		t.Fatal("confirmed memory endpoint failed")
	}
	if status, _ := request("POST", "/api/queries/"+id+"/approve", tokens[0], `{"decision":"YES"}`); status != 409 || calls.Load() != 1 {
		t.Fatal("HTTP approval replayed")
	}
	if status, _ := request("POST", "/api/queries", tokens[2], `{"question":"订单数"}`); status != 403 {
		t.Fatal("role without schema access accepted")
	}
	status, result = request("POST", "/api/queries", tokens[0], `{"question":"增长"}`)
	if status != 201 || result["status"] != "need_clarification" || result["clarification"] != "请明确增长口径。" {
		t.Fatal("clarification lost at HTTP boundary")
	}
	id = result["query_id"].(string)
	status, result = request("POST", "/api/queries/"+id+"/refine", tokens[0], `{"question":"统计订单行数"}`)
	if status != 201 || result["status"] != "need_approval" || result["query_id"] == id {
		t.Fatal("refinement did not yield a new approval")
	}
	response, err := server.Client().Get(server.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	html, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || !strings.Contains(string(html), "SQL Agent") {
		t.Fatal("standalone UI not embedded")
	}
	keys.Keys = keys.Keys[1:]
	data, _ = json.Marshal(keys)
	_ = os.WriteFile(keysPath, data, 0600)
	if status, _ := request("GET", "/api/queries/"+id, tokens[0], ""); status != 401 {
		t.Fatal("credential revocation was not effective")
	}
}
