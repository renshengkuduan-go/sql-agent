package sqlagent

import (
	"context"
	"strings"
	"testing"
)

func TestHybridMemoryRevalidatedBeforeEmbeddingAndScopedByPrincipal(t *testing.T) {
	catalog := Catalog{Version: "1", Tables: []Table{{Name: "orders", AllowedRoles: []string{"user"}, Columns: []Column{{Name: "id"}}}, {Name: "secret", AllowedRoles: []string{"admin"}, Columns: []Column{{Name: "id"}}}}}
	valid := Example{QueryID: "valid", Question: "订单数量", SQL: "SELECT COUNT(id) AS total FROM orders", Tables: []Selection{{Table: "orders", Columns: []string{"id"}, Purpose: "统计"}}}
	forbidden := Example{QueryID: "forbidden", Question: "秘密", SQL: "SELECT id FROM secret", Tables: []Selection{{Table: "secret", Columns: []string{"id"}, Purpose: "秘密"}}}
	unsafe := valid
	unsafe.QueryID = "unsafe"
	unsafe.SQL = "DELETE FROM orders"
	scopes := []string{}
	engine := Engine{Catalog: catalog, RetrievalOwner: "alice", SearchExamples: func(string, int) ([]Example, error) { return nil, nil }, ExampleCandidates: func() ([]Example, error) { return []Example{valid, forbidden, unsafe}, nil }}
	engine.Hybrid = func(_ context.Context, request HybridRequest) (HybridResponse, error) {
		scopes = append(scopes, request.Scope)
		if len(request.Documents) != 1 || request.Documents[0].ID != "valid" || strings.Contains(request.Documents[0].Text, "DELETE") {
			t.Fatal("unvalidated example sent to embedding")
		}
		return HybridResponse{Mode: "hybrid", IDs: []string{"forbidden", "valid"}, DenseIDs: []string{"valid"}, TokenCharge: 3}, nil
	}
	for _, owner := range []string{"alice", "bob"} {
		engine.RetrievalOwner = owner
		trace := &Trace{Role: "user"}
		items, err := engine.recallExamplesContext(context.Background(), trace, catalog, "有几笔交易", 2)
		if err != nil || len(items) != 1 || items[0].QueryID != "valid" || trace.ExampleCount != 1 || trace.TokenCharge != 3 {
			t.Fatal("safe hybrid memory not presented", items, trace, err)
		}
	}
	if scopes[0] == scopes[1] {
		t.Fatal("vector scope crossed principals")
	}
}
