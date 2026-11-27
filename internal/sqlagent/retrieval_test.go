package sqlagent

import (
	"context"
	"encoding/json"
	"fmt"
	"sql-agent/internal/llm"
	"strings"
	"testing"
)

func TestKnowledgeRetrievalRequiresRoleAndAllReferencedTables(t *testing.T) {
	knowledge := Knowledge{Version: "1", Entries: []KnowledgeItem{
		{ID: "orders", Title: "订单金额", Content: "订单金额采用 amount 字段", Tables: []string{"orders"}, AllowedRoles: []string{"user"}},
		{ID: "private", Title: "订单金额", Content: "private-business-rule", Tables: []string{"private_audit"}, AllowedRoles: []string{"user"}},
		{ID: "admin", Title: "订单金额", Content: "admin-business-rule", AllowedRoles: []string{"admin"}},
		{ID: "denied", Title: "订单金额", Content: "unassigned-business-rule"},
	}}
	items := knowledge.Search("订单金额", "user", testCatalog().ForRole("user"), 3)
	if len(items) != 1 || items[0].ID != "orders" {
		t.Fatalf("knowledge leaked or Chinese retrieval failed: %+v", items)
	}
}

func TestLargeCatalogDiscoveryAndToolAuthorization(t *testing.T) {
	e := loopEngine(t, scriptedAction{"search_schema", `{"query":"customers"}`}, scriptedAction{"describe_schema", `{"tables":["private_audit"]}`}, scriptedAction{"describe_schema", `{"tables":["customers"]}`}, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	for i := 0; i < 60; i++ {
		e.Catalog.Tables = append(e.Catalog.Tables, Table{Name: fmt.Sprintf("extra_%d", i), AllowedRoles: []string{"user"}, Columns: []Column{{Name: "id"}}})
	}
	e.Loop.MaxTokens = 200000
	chat := e.Chat
	turn := 0
	e.Chat = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		turn++
		if turn == 1 {
			var input map[string]json.RawMessage
			if json.Unmarshal([]byte(r.Messages[len(r.Messages)-1].Content), &input) != nil || input["authorized_table_count"] == nil {
				t.Fatal("large schema did not use discovery")
			}
			if strings.Contains(string(input["catalog"]), "extra_59") {
				t.Fatal("full schema sent unnecessarily")
			}
		}
		if turn == 4 {
			last := r.Messages[len(r.Messages)-1]
			if strings.Contains(last.Content, `"email"`) || !strings.Contains(last.Content, `"registered_at"`) {
				t.Fatal("describe_schema did not apply column permissions")
			}
		}
		return chat(ctx, r)
	}
	trace, err := e.Prepare(context.Background(), "customers 数量", "user")
	if err != nil || trace.Status != "need_approval" || trace.Actions[1].Status != "error" || trace.Cost == nil {
		t.Fatalf("discovery did not reach approval: %+v %v", trace, err)
	}
}

func TestFailedSchemaReselectionCannotReusePreviousPlan(t *testing.T) {
	e := loopEngine(t, selectCustomers(), scriptedAction{"select_schema", `{"tables":[{"table":"private_audit","columns":["secret"],"purpose":"bad"}]}`}, scriptedAction{"check_sql", `{"sql":"SELECT id FROM customers"}`}, scriptedAction{"ask_user", `{"question":"请确认需要的业务表"}`})
	trace, err := e.Prepare(context.Background(), "客户", "user")
	if err != nil || trace.Actions[2].Status != "error" || trace.SQL != "" {
		t.Fatal("invalid schema replacement reused old selection")
	}
}
