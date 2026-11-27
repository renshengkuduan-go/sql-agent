package sqlagent

import (
	"context"
	"encoding/json"
	"testing"
)

func TestResultComparisonIsIndependentOfAuthorizedAlternativeSelection(t *testing.T) {
	e := testEngine(customerPlan(), "SELECT COUNT(id) AS total FROM customers")
	caseData := EvalCase{ID: "equivalent_path", Question: "统计记录数量", Role: "user", ExpectedStatus: "need_approval", ExpectedTables: []string{"orders"}, ExpectedResult: json.RawMessage(`[{"total":42}]`)}
	executions := 0
	e.Executor = func(context.Context, string) (string, error) { executions++; return `[{"total":42}]`, nil }
	result := EvaluateCase(context.Background(), e, caseData, true)
	if result.SelectionCorrect || !result.ResultEvaluated || !result.ResultCorrect || !result.Passed || executions != 1 {
		t.Fatal("selection expectation blocked independent SQL result evaluation", result)
	}
	// An alternative plan is not a free pass: the result must still match.
	e.Executor = func(context.Context, string) (string, error) { return `[{"total":41}]`, nil }
	result = EvaluateCase(context.Background(), e, caseData, true)
	if result.ResultCorrect || result.Passed {
		t.Fatal("incorrect alternative accepted", result)
	}
}
