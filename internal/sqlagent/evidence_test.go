package sqlagent

import (
	"context"
	"encoding/json"
	"errors"
	"sql-agent/internal/llm"
	"strings"
	"testing"
)

func safeExample() Example {
	return Example{QueryID: "valid", Question: "客户数量", SQL: "SELECT COUNT(id) AS total FROM customers", Tables: customerPlan().Tables}
}

func TestRecalledExamplesAreValidatedBeforeBothModelEntrypoints(t *testing.T) {
	// Keep the SQL and plan failure modes separate: a valid plan alone must not
	// allow SQL that reads an unselected or newly forbidden column.
	badTable := Example{QueryID: "bad-table", Question: "LEAK_TABLE", SQL: "SELECT secret FROM private_audit", Tables: []Selection{{Table: "private_audit", Columns: []string{"secret"}, Purpose: "LEAK_TABLE"}}}
	badColumn := Example{QueryID: "bad-column", Question: "LEAK_COLUMN", SQL: "SELECT email FROM customers", Tables: []Selection{{Table: "customers", Columns: []string{"email"}, Purpose: "LEAK_COLUMN"}}}
	badSQL := safeExample()
	badSQL.QueryID = "bad-sql"
	badSQL.Question = "LEAK_SQL"
	badSQL.SQL = "SELECT email FROM customers"
	writeSQL := safeExample()
	writeSQL.QueryID = "bad-write"
	writeSQL.Question = "LEAK_WRITE"
	writeSQL.SQL = "DELETE FROM customers"
	large := safeExample()
	large.QueryID = "large"
	large.Question = "LEAK_SIZE"
	large.Tables = []Selection{{Table: "customers", Columns: []string{"id"}, Purpose: strings.Repeat("x", 13000)}}
	valid := safeExample()
	e := loopEngine(t, scriptedAction{"search_examples", `{"query":"客户数量"}`}, scriptedAction{"ask_user", `{"question":"需要哪个时间范围？"}`})
	searchCalls := 0
	e.SearchExamples = func(string, int) ([]Example, error) {
		searchCalls++
		return []Example{badTable, badColumn, badSQL, writeSQL, large, valid, valid}, nil
	}
	executions := 0
	e.Executor = func(context.Context, string) (string, error) { executions++; return "[]", nil }
	chat := e.Chat
	turn := 0
	e.Chat = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		turn++
		encoded, _ := json.Marshal(request.Messages)
		if strings.Contains(string(encoded), "LEAK_") {
			t.Fatal("rejected memory reached model context")
		}
		if turn == 1 {
			var input struct {
				Examples []Example `json:"confirmed_examples"`
			}
			if err := json.Unmarshal([]byte(request.Messages[len(request.Messages)-1].Content), &input); err != nil || len(input.Examples) != 1 || input.Examples[0].QueryID != "valid" || !strings.Contains(input.Examples[0].SQL, "limit 200") {
				t.Fatal("initial memory not filtered/canonicalized", input, err)
			}
		}
		if turn == 2 {
			var observation struct {
				Examples []Example `json:"examples"`
			}
			if err := json.Unmarshal([]byte(request.Messages[len(request.Messages)-1].Content), &observation); err != nil || len(observation.Examples) != 1 || observation.Examples[0].QueryID != "valid" {
				t.Fatal("tool memory not filtered", observation, err)
			}
		}
		return chat(ctx, request)
	}
	trace, err := e.Prepare(context.Background(), "客户数量", "user")
	if err != nil || searchCalls != 2 || executions != 0 {
		t.Fatal("memory validation executed SQL or failed", err, searchCalls, executions)
	}
	if trace.ExampleCount != 1 || len(trace.ExampleIDs) != 1 || len(trace.Retrieval) != 2 {
		t.Fatal("duplicate retrieval inflated memory hits", trace)
	}
	for _, event := range trace.Retrieval {
		if event.Rejected != 5 || len(event.AcceptedIDs) != 1 {
			t.Fatal("validation provenance missing", event)
		}
	}
}

func TestRecallAppliesCurrentRoleEvenWithUnfilteredCatalog(t *testing.T) {
	e := Engine{Catalog: testCatalog(), SearchExamples: func(string, int) ([]Example, error) {
		return []Example{{QueryID: "revoked", Question: "客户邮箱", SQL: "SELECT email FROM customers", Tables: []Selection{{Table: "customers", Columns: []string{"email"}, Purpose: "邮箱"}}}}, nil
	}}
	trace := &Trace{Role: "user"}
	items, err := e.recallExamples(trace, e.Catalog, "邮箱", 2)
	if err != nil || len(items) != 0 || trace.Retrieval[0].Status != "no_valid_candidates" {
		t.Fatal("unfiltered catalog bypassed field permissions", items, err)
	}
}

func TestUnavailableExampleMemoryFallsBackWithoutLeakingProviderError(t *testing.T) {
	e := loopEngine(t, scriptedAction{"search_examples", `{"query":"客户"}`}, scriptedAction{"ask_user", `{"question":"请确认口径"}`})
	e.SearchExamples = func(string, int) ([]Example, error) {
		return []Example{safeExample()}, errors.New("PRIVATE_BACKEND_ERROR")
	}
	chat := e.Chat
	e.Chat = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		data, _ := json.Marshal(request)
		if strings.Contains(string(data), "PRIVATE_BACKEND_ERROR") || strings.Contains(string(data), `\"query_id\":\"valid\"`) {
			t.Fatal("failed provider content leaked")
		}
		return chat(ctx, request)
	}
	trace, err := e.Prepare(context.Background(), "客户", "user")
	if err != nil || trace.Status != "need_clarification" || trace.ExampleCount != 0 || len(trace.Retrieval) != 2 {
		t.Fatal("memory failure broke schema fallback", trace, err)
	}
	for _, event := range trace.Retrieval {
		if event.Status != "unavailable" {
			t.Fatal(event)
		}
	}
}

func TestExampleRetrievalBudgetAndEmptyCandidates(t *testing.T) {
	calls := 0
	e := Engine{SearchExamples: func(string, int) ([]Example, error) { calls++; return nil, nil }}
	trace := &Trace{Role: "user"}
	registry := e.planningRegistry(trace, testCatalog().ForRole("user"))
	for i := 0; i < 3; i++ {
		observation, err := registry.execute("search_examples", `{"query":"客户"}`)
		if err != nil || observation["evidence_status"] != "not_found" {
			t.Fatal(observation, err)
		}
	}
	if _, err := registry.execute("search_examples", `{"query":"改写客户"}`); err == nil || calls != 3 {
		t.Fatal("retrieval budget not enforced")
	}
}
