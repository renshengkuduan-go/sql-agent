package sqlagent

import (
	"context"
	"encoding/json"
	"sql-agent/internal/llm"
	"testing"
)

func TestRoutedContextUsesCompleteSupportingTablesAndKeepsDiscovery(t *testing.T) {
	e := loopEngine(t, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	e.SourceRouting = &SourceRouting{Decision: "route", Tables: []string{"customers"}}
	e.Hybrid = func(_ context.Context, request HybridRequest) (HybridResponse, error) {
		return HybridResponse{Mode: "hybrid", IDs: []string{"orders", "customers"}}, nil
	}
	e.Judge = func(_ context.Context, request llm.Request) (llm.Response, error) {
		var input judgeContext
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil {
			t.Fatal(err)
		}
		if len(input.Candidates) != 1 || input.Candidates[0].ID != "customers" {
			t.Fatal("unselected sources diluted routed evidence")
		}
		return judgeResponse(t, request, "proceed", nil), nil
	}
	trace, err := e.Prepare(context.Background(), "统计全部客户", "user")
	if err != nil || trace.Status != "need_approval" {
		t.Fatalf("focused route failed: %+v %v", trace, err)
	}
	// Focusing prompt context must not narrow or widen the authorized catalog.
	if _, ok := e.Catalog.ForRole("user").FindTable("orders"); !ok {
		t.Fatal("other authorized evidence became undiscoverable")
	}
}
