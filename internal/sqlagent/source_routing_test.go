package sqlagent

import (
	"context"
	"encoding/json"
	"sql-agent/internal/llm"
	"testing"
)

func routingResponse(args string) llm.Response {
	return llm.Response{TotalTokens: 20, Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: "route", Type: "function", Function: llm.FunctionCall{Name: "route_question", Arguments: args}}}}}
}

func TestSourceRoutingBoundedRepairAndDiagnostic(t *testing.T) {
	for _, item := range []struct {
		name, first, second, wantCode string
		calls                         int
	}{
		{"repair_clarify", `{"decision":"clarify","source_id":"authorized","question":"","clarification":"需要哪段时间？","tables":["customers"]}`, `{"decision":"clarify","source_id":"","question":"","clarification":"需要哪段时间？","tables":[]}`, "", 2},
		{"repair_truncated_json", `{"decision":"route","source_id":"authorized","question":"客户","clarification":"","tables":["customers"]`, `{"decision":"route","source_id":"authorized","question":"客户","clarification":"","tables":["customers"]}`, "", 2},
		{"repeated_bad_contract", `{}`, `{}`, "source_routing_decision", 2},
		{"unauthorized_source", `{"decision":"route","source_id":"secret","question":"客户","tables":["customers"]}`, "", "source_routing_unauthorized_source", 1},
		{"unauthorized_table", `{"decision":"route","source_id":"authorized","question":"客户","tables":["secret"]}`, "", "source_routing_unauthorized_table", 1},
	} {
		t.Run(item.name, func(t *testing.T) {
			calls := 0
			e := Engine{Loop: LoopLimits{MaxTokens: 256000}}
			e.Judge = func(_ context.Context, request llm.Request) (llm.Response, error) {
				calls++
				if calls == 1 {
					return routingResponse(item.first), nil
				}
				if calls != 2 || len(request.Messages) != 3 {
					t.Fatal("unbounded routing repair")
				}
				return routingResponse(item.second), nil
			}
			route, err := e.RouteSources(context.Background(), "客户查询", nil, []RoutingSource{{ID: "authorized", Catalog: testCatalog().ForRole("user")}})
			if calls != item.calls || route.Attempts != calls || route.ErrorCode != item.wantCode || (err != nil) != (item.wantCode != "") || route.TokenCharge != calls*20 {
				t.Fatalf("routing validation failed: %+v %v", route, err)
			}
			if calls == 2 && route.RepairCode == "" {
				t.Fatal("repair diagnostic missing")
			}
			if item.wantCode != "" && route.SourceID != "" {
				t.Fatal("invalid route became usable")
			}
			if _, err := json.Marshal(route); err != nil {
				t.Fatal(err)
			}
		})
	}
}
