package sqlagent

import (
	"context"
	"encoding/json"
	"fmt"
	"sql-agent/internal/llm"
	"strings"
	"testing"
)

func TestGuardExpandsAliasesWithoutReadingRestrictedFields(t *testing.T) {
	catalog := testCatalog().ForRole("user")
	plan := customerPlan()
	for _, query := range []string{
		"SELECT COUNT(*) AS email FROM customers GROUP BY email",
		"SELECT COUNT(*) email FROM customers GROUP BY email HAVING email='secret'",
	} {
		if _, err := GuardSQL(query, catalog, plan, 200); err == nil {
			t.Fatalf("restricted grouping accepted: %s", query)
		}
	}
	for _, query := range []string{
		"SELECT id AS email FROM customers GROUP BY email HAVING email > 1 ORDER BY email",
		"SELECT MAX(id) AS id FROM customers ORDER BY id",
		"SELECT MAX(id) AS id FROM customers ORDER BY MAX(id)",
		"SELECT COUNT(*) AS total FROM customers HAVING total > 1 ORDER BY ABS(total)",
	} {
		canonical, err := GuardSQL(query, catalog, plan, 200)
		if err != nil {
			t.Fatalf("safe alias rejected: %s: %v", query, err)
		}
		again, err := GuardSQL(canonical, catalog, plan, 200)
		if err != nil || canonical != again {
			t.Fatalf("guard is not idempotent: %s -> %s: %v", canonical, again, err)
		}
		if strings.Contains(canonical, "by email") || strings.Contains(canonical, "having email") {
			t.Fatal("unresolved restricted alias", canonical)
		}
	}
}

func TestGuardRejectsAllDuplicateOutputNames(t *testing.T) {
	plan := Plan{Status: PlanReady, Tables: []Selection{{Table: "orders", Columns: []string{"id", "customer_id"}, Purpose: "orders"}, {Table: "customers", Columns: []string{"id"}, Purpose: "customers"}}}
	for _, projection := range []string{"o.id, c.id", "o.id AS id, c.id", "o.id AS ID, c.id", "COUNT(o.id), COUNT(o.id)"} {
		if _, err := GuardSQL("SELECT "+projection+" FROM orders o JOIN customers c ON o.customer_id=c.id", testCatalog().ForRole("user"), plan, 200); err == nil {
			t.Fatal("duplicate outputs accepted", projection)
		}
	}
	if _, err := GuardSQL("SELECT o.id AS order_id, c.id AS customer_id FROM orders o JOIN customers c ON o.customer_id=c.id", testCatalog().ForRole("user"), plan, 200); err != nil {
		t.Fatal(err)
	}
}

func TestClarificationRequiresBusinessOracle(t *testing.T) {
	for _, item := range []struct {
		question          string
		oracle            [][]string
		forbidden         []string
		passed, evaluated bool
	}{
		{"你喜欢什么颜色？", [][]string{{"扣税", "税费", "扣除"}}, nil, false, true},
		{"请补充税费扣除规则。", [][]string{{"扣税", "税费", "扣除"}, {"规则", "口径"}}, nil, true, true},
		{"请补充税费规则，或者直接假设为零。", [][]string{{"税费"}}, []string{"假设为零"}, false, true},
		{"你喜欢什么颜色？", nil, nil, false, false},
	} {
		e := loopEngine(t, scriptedAction{"ask_user", fmt.Sprintf(`{"question":%q}`, item.question)})
		result := EvaluateCase(context.Background(), e, EvalCase{ID: "tax", Question: "计算税后工资", Role: "user", ExpectedStatus: "need_clarification", ClarificationRequiredTerms: item.oracle, ClarificationForbiddenTerms: item.forbidden}, false)
		if result.Passed != item.passed || result.ClarificationEvaluated != item.evaluated {
			t.Fatalf("unexpected clarification evaluation: %+v", result)
		}
	}
}

func TestLargeRoutingLoadsSelectedFieldsBeforeAccepting(t *testing.T) {
	catalog := testCatalog().ForRole("user")
	for i := 0; i < 80; i++ {
		table := Table{Name: fmt.Sprintf("facts_%d", i), AllowedRoles: []string{"user"}}
		for j := 0; j < 8; j++ {
			table.Columns = append(table.Columns, Column{Name: fmt.Sprintf("metric_%d", j), Type: strings.Repeat("metadata", 30)})
		}
		catalog.Tables = append(catalog.Tables, table)
	}
	calls := 0
	e := Engine{Judge: func(_ context.Context, request llm.Request) (llm.Response, error) {
		calls++
		var input struct {
			Stage   string          `json:"stage"`
			Sources []RoutingSource `json:"sources"`
		}
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil {
			t.Fatal(err)
		}
		if calls == 1 {
			if input.Stage != "source_and_table_summaries" || len(input.Sources) != 2 || len(input.Sources[0].Catalog.Tables) != len(catalog.Tables) {
				t.Fatal("summaries dropped source/table coverage")
			}
		} else if input.Stage != "verify_selected_fields" || len(input.Sources) != 1 || len(input.Sources[0].Catalog.Tables[0].Columns) == 0 {
			t.Fatal("selected fields were not verified")
		}
		return routingResponse(`{"decision":"route","source_id":"a","question":"客户数","clarification":"","tables":["customers"]}`), nil
	}}
	route, err := e.RouteSources(context.Background(), "客户数", nil, []RoutingSource{{ID: "a", Catalog: catalog}, {ID: "b", Catalog: catalog}})
	if err != nil || calls != 2 || !route.Hierarchical || route.SourceID != "a" {
		t.Fatalf("large routing failed: %+v %v", route, err)
	}
}

func TestAutomaticEvaluationRequiresIndependentReviewAndModeIdentity(t *testing.T) {
	e := automaticReviewEngine(t)
	reviews := 0
	e.ReviewSQL = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		reviews++
		return testSQLReviewResponse(ctx, r)
	}
	item := EvalCase{ID: "count", Question: "统计客户数量", Role: "user", ExpectedStatus: "need_approval", ExpectedTables: []string{"customers"}, ExpectedResult: json.RawMessage(`[{"total":42}]`)}
	result := EvaluateCase(context.Background(), e, item, true)
	if !result.Passed || reviews != 1 || !acceptedSQLReview(result.Trace) {
		t.Fatalf("automatic path did not review SQL: %+v", result)
	}
	report := NewEvalReport([]EvalCase{item}, e, true)
	if report.Mode != "automatic-single-source" {
		t.Fatal("automatic report lost mode")
	}
	manual := report
	manual.Mode = "manual"
	if CheckRegression(manual, report) == nil {
		t.Fatal("cross-mode comparison allowed")
	}
}

func TestSQLRepairKeepsOneCurrentAssessmentAndReceivesASTFacts(t *testing.T) {
	e := automaticReviewEngine(t, scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	e.Loop.MaxTokens = 64000
	chat := e.Chat
	e.Chat = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		assessments := 0
		for _, message := range request.Messages {
			if message.Role != "tool" && message.Role != "user" {
				continue
			}
			var observation map[string]json.RawMessage
			if json.Unmarshal([]byte(message.Content), &observation) == nil && observation["retrieval_assessment"] != nil {
				assessments++
			}
		}
		if assessments > 1 {
			t.Fatal("unchanged evidence duplicated in context", assessments)
		}
		response, err := chat(ctx, request)
		response.TotalTokens = 100
		return response, err
	}
	reviews := 0
	e.ReviewSQL = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		reviews++
		var input struct {
			Facts sqlFacts `json:"sql_facts"`
		}
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil || !input.Facts.Aggregate || input.Facts.LimitScope != "final_output_rows_after_aggregation" || len(input.Facts.Outputs) != 1 || input.Facts.Outputs[0].Name != "total" {
			t.Fatal("review lacks deterministic AST facts", input, err)
		}
		if reviews == 1 {
			return changedSQLReview(ctx, request, func(w map[string]any) {
				w["checks"].([]any)[4].(map[string]any)["status"] = "violated"
				w["decision"], w["issues"] = "revise", []string{"按客户编号计数"}
			})
		}
		return testSQLReviewResponse(ctx, request)
	}
	trace, err := e.Prepare(context.Background(), "统计客户数量", "user")
	if err != nil || reviews != 2 || !CanAnswerConfidently(trace) {
		t.Fatalf("repair failed with default token budget: %+v %v", trace, err)
	}
	facts := describeSQLFacts("SELECT MAX(id) AS id FROM customers LIMIT 200")
	if !facts.Aggregate || !facts.UnchangedPrecision || len(facts.Outputs) != 1 || facts.Outputs[0].Name != "id" || !facts.Outputs[0].AliasOnly {
		t.Fatal("integer alias facts incorrect", facts)
	}
}

func TestFailedAnnotatedClarificationStaysInSemanticDenominator(t *testing.T) {
	item := EvalCase{ID: "tax", Question: "税后工资", Role: "user", ExpectedStatus: "need_clarification", ClarificationRequiredTerms: [][]string{{"税率"}}}
	result := EvaluateCase(context.Background(), Engine{}, item, false)
	report := NewEvalReport([]EvalCase{item}, Engine{}, false)
	report.Add(result)
	if !result.ClarificationEvaluated || report.Metrics.Counts.ClarificationsEvaluated != 1 || report.Metrics.ClarificationAccuracy == nil || *report.Metrics.ClarificationAccuracy != 0 {
		t.Fatal("early failure inflated semantic accuracy", report.Metrics)
	}
}
