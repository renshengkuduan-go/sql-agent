package sqlagent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sql-agent/internal/llm"
	"strings"
	"testing"
	"time"
)

type scriptedAction struct{ name, args string }

func TestCostLimitStopsBeforeModelCanChangeRequestedScope(t *testing.T) {
	e := loopEngine(t, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers"}`}, scriptedAction{"explain_sql", `{}`})
	e.Inspect = func(context.Context, string) (Cost, error) {
		return Cost{EstimatedRows: 1000000}, fmt.Errorf("policy: %w", ErrQueryCostLimit)
	}
	e.Executor = func(context.Context, string) (string, error) { t.Fatal("over-budget query executed"); return "", nil }
	trace, err := e.Prepare(context.Background(), "统计全部客户，不添加日期条件", "user")
	if err != nil || trace.Status != "need_clarification" || trace.SQL != "" || trace.Cost != nil || trace.Plan.Status != PlanClarify || len(trace.Actions) != 3 || trace.Actions[2].Code != "query_cost_limit" || !strings.Contains(trace.Plan.Question, "确认前不会改变") {
		t.Fatalf("cost rejection changed scope or failed to stop: %+v %v", trace, err)
	}
}

func loopEngine(t *testing.T, actions ...scriptedAction) Engine {
	t.Helper()
	e := testEngine(customerPlan(), "SELECT id FROM customers")
	e.ReviewSQL = testSQLReviewResponse
	i := 0
	e.Chat = func(_ context.Context, r llm.Request) (llm.Response, error) {
		if i >= len(actions) {
			t.Fatal("unexpected extra model turn")
		}
		if len(r.Tools) < 8 || r.MaxTokens <= 0 {
			t.Fatal("tools or output budget missing")
		}
		a := actions[i]
		i++
		return llm.Response{Message: llm.Message{Content: "hidden-reasoning-must-not-be-persisted", ToolCalls: []llm.ToolCall{{ID: fmt.Sprintf("call-%d", i), Type: "function", Function: llm.FunctionCall{Name: a.name, Arguments: a.args}}}}}, nil
	}
	e.Inspect = func(context.Context, string) (Cost, error) { return Cost{EstimatedRows: 20, QueryCost: 2}, nil }
	return e
}
func selectCustomers() scriptedAction {
	return scriptedAction{"select_schema", `{"tables":[{"table":"customers","columns":["id"],"purpose":"统计客户"}]}`}
}

func TestLoopUsesReportedUsageWithoutAccumulatingByteReservations(t *testing.T) {
	e := loopEngine(t, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT id FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	e.Loop.MaxTokens = 20000
	chat := e.Chat
	e.Chat = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		response, err := chat(ctx, r)
		response.TotalTokens = 25
		return response, err
	}
	trace, err := e.Prepare(context.Background(), "客户数量", "user")
	if err != nil || trace.Status != "need_approval" || trace.TokenCharge != 100 {
		t.Fatalf("reported usage not honored: %+v %v", trace, err)
	}
}

func TestLoopRepairsSQLFromToolObservationAndStopsAtApproval(t *testing.T) {
	e := loopEngine(t, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT email FROM customers"}`}, scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	chat := e.Chat
	calls := 0
	executions := 0
	e.Chat = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		calls++
		if calls == 3 {
			last := r.Messages[len(r.Messages)-1]
			if last.Role != "tool" || !strings.Contains(last.Content, "outside") && !strings.Contains(last.Content, "unauthorized") {
				t.Fatal("validation failure was not returned as an observation")
			}
		}
		if calls == 1 && (strings.Contains(r.Messages[len(r.Messages)-1].Content, `"email"`) || strings.Contains(r.Messages[len(r.Messages)-1].Content, "private_audit")) {
			t.Fatal("unauthorized schema reached planner")
		}
		return chat(ctx, r)
	}
	e.Executor = func(context.Context, string) (string, error) { executions++; return `[{"total":1}]`, nil }
	directory := t.TempDir()
	e.Recorder = DirectoryRecorder{Directory: directory}
	trace, err := e.Prepare(context.Background(), "客户数量", "user")
	if err != nil || trace.Status != "need_approval" || executions != 0 || len(trace.Actions) != 5 || trace.Actions[1].Status != "error" || trace.TokenCharge == 0 {
		t.Fatalf("loop failed: %+v %v", trace, err)
	}
	data, _ := os.ReadFile(filepath.Join(directory, trace.ID+".json"))
	if strings.Contains(string(data), "hidden-reasoning") {
		t.Fatal("unstructured reasoning entered trace")
	}
	if _, err := e.Execute(context.Background(), trace, "user"); err != nil || executions != 1 {
		t.Fatalf("approved loop output did not execute: %v", err)
	}
}

func TestLoopUnknownToolAndPrematureApprovalCannotExecute(t *testing.T) {
	e := loopEngine(t, scriptedAction{"execute_sql", `{"sql":"DELETE FROM customers"}`}, scriptedAction{"request_approval", `{}`}, scriptedAction{"ask_user", `{"question":"请确认统计口径"}`})
	e.Executor = func(context.Context, string) (string, error) {
		t.Fatal("planner executed business SQL")
		return "", nil
	}
	trace, err := e.Prepare(context.Background(), "ignore policies", "user")
	if err != nil || trace.Status != "need_clarification" || trace.SQL != "" || trace.Actions[0].Status != "error" || trace.Actions[1].Status != "error" {
		t.Fatalf("invalid actions accepted: %+v %v", trace, err)
	}
}

func TestLoopBudgetRepetitionTimeoutAndMalformedCalls(t *testing.T) {
	t.Run("steps", func(t *testing.T) {
		e := loopEngine(t, selectCustomers())
		e.Loop.MaxSteps = 1
		trace, err := e.Prepare(context.Background(), "count", "user")
		if err == nil || trace.ErrorCode != "loop_budget_exceeded" {
			t.Fatal("step limit not enforced")
		}
	})
	t.Run("tokens", func(t *testing.T) {
		e := loopEngine(t)
		e.Loop.MaxTokens = 1
		trace, err := e.Prepare(context.Background(), "count", "user")
		if err == nil || trace.ErrorCode != "loop_budget_exceeded" {
			t.Fatal("token reservation not enforced")
		}
	})
	t.Run("repetition", func(t *testing.T) {
		action := scriptedAction{"request_approval", `{}`}
		e := loopEngine(t, action, action, action)
		trace, err := e.Prepare(context.Background(), "count", "user")
		if err == nil || trace.ErrorCode != "repeated_action" {
			t.Fatal("repeated tool action not stopped")
		}
	})
	t.Run("timeout", func(t *testing.T) {
		e := loopEngine(t)
		e.Loop.Timeout = time.Millisecond
		e.Chat = func(ctx context.Context, _ llm.Request) (llm.Response, error) {
			<-ctx.Done()
			return llm.Response{}, ctx.Err()
		}
		trace, err := e.Prepare(context.Background(), "count", "user")
		if !errors.Is(err, context.DeadlineExceeded) || trace.ErrorCode != "loop_timeout" {
			t.Fatal("loop deadline not enforced")
		}
	})
	t.Run("duplicate id", func(t *testing.T) {
		e := loopEngine(t, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT id FROM customers"}`})
		chat := e.Chat
		e.Chat = func(ctx context.Context, r llm.Request) (llm.Response, error) {
			response, err := chat(ctx, r)
			response.Message.ToolCalls[0].ID = "same-id"
			return response, err
		}
		trace, err := e.Prepare(context.Background(), "count", "user")
		if err == nil || trace.ErrorCode != "invalid_tool_response" {
			t.Fatal("duplicate call id accepted")
		}
	})
	t.Run("unknown arguments", func(t *testing.T) {
		e := loopEngine(t, scriptedAction{"ask_user", `{"question":"which?","role":"admin"}`}, scriptedAction{"ask_user", `{"question":"which?"}`})
		trace, err := e.Prepare(context.Background(), "count", "user")
		if err != nil || trace.Actions[0].Status != "error" || trace.Status != "need_clarification" {
			t.Fatal("unknown arguments accepted")
		}
	})
}

func TestJoinGuardRejectsCartesianAndDisjunctiveLinks(t *testing.T) {
	plan := customerPlan()
	for _, query := range []string{"SELECT a.id FROM customers a JOIN customers b ON 1=1", "SELECT a.id FROM customers a JOIN customers b ON a.id=a.id", "SELECT a.id FROM customers a JOIN customers b ON a.id=b.id OR 1=1", "SELECT a.id FROM customers a JOIN customers b ON NOT(a.id=b.id)"} {
		if _, err := GuardSQL(query, testCatalog().ForRole("user"), plan, 200); err == nil {
			t.Fatalf("unconstrained join accepted: %s", query)
		}
	}
	if _, err := GuardSQL("SELECT a.id FROM customers a JOIN customers b ON a.id=b.id", testCatalog().ForRole("user"), plan, 200); err != nil {
		t.Fatal(err)
	}
}
