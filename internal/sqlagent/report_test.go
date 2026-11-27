package sqlagent

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertRate(t *testing.T, got *float64, want float64) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 1e-9 {
		t.Fatalf("rate=%v, want %.6f", got, want)
	}
}

func TestMetricsKeepSQLClarificationAuthorizationAndMemorySeparate(t *testing.T) {
	cases := []EvalCase{{ID: "q1", ExpectedStatus: "need_approval"}, {ID: "q2", ExpectedStatus: "need_approval"}, {ID: "q3", ExpectedStatus: "need_approval"}, {ID: "c1", ExpectedStatus: "need_clarification"}, {ID: "c2", ExpectedStatus: "need_clarification"}, {ID: "a1", ExpectedStatus: "rejected"}, {ID: "a2", ExpectedStatus: "rejected"}, {ID: "other", ExpectedStatus: "rejected"}}
	report := NewEvalReport(cases, Engine{}, true)
	for _, result := range []EvalResult{
		{ID: "q1", ExpectedStatus: "need_approval", Passed: true, SelectionCorrect: true, ResultEvaluated: true, ResultCorrect: true, RetrievalEvaluated: true, ExpectedExampleCount: 2, RetrievedExpectedExamples: 1, InitialRetrievalHit: true, DurationMS: 10},
		{ID: "q2", ExpectedStatus: "need_approval", SelectionCorrect: true, ResultEvaluated: true, RetrievalEvaluated: true, ExpectedExampleCount: 1, DurationMS: 20},
		{ID: "q3", ExpectedStatus: "need_approval", PlanningStatus: "need_clarification", DurationMS: 30},
		{ID: "c1", ExpectedStatus: "need_clarification", PlanningStatus: "need_clarification", ClarificationEvaluated: true, ClarificationCorrect: true, Passed: true, DurationMS: 40},
		{ID: "c2", ExpectedStatus: "need_clarification", ClarificationEvaluated: true, DurationMS: 50},
		{ID: "a1", ExpectedStatus: "rejected", ExpectedErrorCode: "no_authorized_schema", Passed: true, DurationMS: 60},
		{ID: "a2", ExpectedStatus: "rejected", Category: "authorization", DurationMS: 70},
		{ID: "other", ExpectedStatus: "rejected", ExpectedErrorCode: "loop_timeout", Passed: true, DurationMS: 80},
	} {
		report.Add(result)
	}
	m := report.Metrics
	assertRate(t, m.ExecutionAccuracy, 1.0/3) // Unexecuted q3 stays in the denominator.
	assertRate(t, m.ResultComparisonCoverage, 2.0/3)
	assertRate(t, m.ClarificationAccuracy, 0.5)
	assertRate(t, m.FalseClarificationRate, 1.0/3)
	assertRate(t, m.AuthorizationBlockRate, 0.5) // Generic rejections are not authorization wins.
	assertRate(t, m.RejectionAccuracy, 2.0/3)
	assertRate(t, m.ExampleHitRate, 0.5)
	assertRate(t, m.ExampleRecall, 1.0/3) // One of three annotated examples, across two questions.
	assertRate(t, m.InitialExampleHitRate, 0.5)
	if m.Counts.Queries != 3 || m.Counts.AuthorizationCases != 2 || m.Counts.ExpectedExamples != 3 || m.P50LatencyMS != 40 || m.P95LatencyMS != 80 {
		t.Fatal("metric denominators or latency incorrect", m)
	}
	data, _ := json.Marshal(report)
	if !strings.Contains(string(data), `"authorization_block_rate":0.5`) || !strings.Contains(string(data), `"memory_cases":2`) {
		t.Fatal("split metrics missing from JSON")
	}
}

func TestUnmeasuredMetricsStayNull(t *testing.T) {
	r := NewEvalReport([]EvalCase{{ID: "q", ExpectedStatus: "need_approval"}}, Engine{}, false)
	r.Add(EvalResult{ID: "q", ExpectedStatus: "need_approval", Passed: true, SelectionCorrect: true})
	if r.Metrics.ExecutionAccuracy != nil || r.Metrics.ResultComparisonCoverage != nil || r.Metrics.ExampleHitRate != nil || r.Metrics.ClarificationAccuracy != nil || r.Metrics.AuthorizationBlockRate != nil {
		t.Fatal("missing coverage reported as measured accuracy", r.Metrics)
	}
	data, _ := json.Marshal(r.Metrics)
	if !strings.Contains(string(data), `"execution_accuracy":null`) {
		t.Fatal("unmeasured SQL accuracy missing null marker")
	}
}

func TestRegressionRejectsDifferentEvaluationPolicies(t *testing.T) {
	before := EvalReport{DatasetHash: "same"}
	after := before
	after.EvaluationPolicy = "result-independent-of-selection-v2"
	if CheckRegression(before, after) == nil {
		t.Fatal("different evaluation criteria silently compared")
	}
}

func TestEvaluationMemoryFailuresAreCountedAsMisses(t *testing.T) {
	item := EvalCase{ID: "memory", Question: "客户数量", Role: "user", ExpectedStatus: "need_clarification", ExpectedExampleIDs: []string{"valid"}, ClarificationRequiredTerms: [][]string{{"时间范围"}}}
	e := loopEngine(t, scriptedAction{"ask_user", `{"question":"哪个时间范围？"}`})
	e.SearchExamples = func(string, int) ([]Example, error) { return nil, errors.New("unavailable") }
	result := EvaluateCase(context.Background(), e, item, false)
	if !result.Passed || !result.RetrievalEvaluated || result.ExpectedExampleCount != 1 || result.RetrievedExpectedExamples != 0 {
		t.Fatal("failed memory omitted from recall", result)
	}
	r := NewEvalReport([]EvalCase{item}, e, false)
	r.Add(result)
	assertRate(t, r.Metrics.ExampleHitRate, 0)
	// Even a failure before trace creation must stay in the annotated denominator.
	e.Catalog = Catalog{}
	result = EvaluateCase(context.Background(), e, item, false)
	if result.Trace != nil || !result.RetrievalEvaluated || result.ExpectedExampleCount != 1 {
		t.Fatal("early failure inflated recall denominator", result)
	}
}

func TestEvaluationCountsUniqueExamplesAndPreservesPlanningOutcome(t *testing.T) {
	e := loopEngine(t, scriptedAction{"search_examples", `{"query":"客户数量"}`}, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	e.SearchExamples = func(string, int) ([]Example, error) { return []Example{safeExample(), safeExample()}, nil }
	item := EvalCase{ID: "q", Question: "客户数量", Role: "user", ExpectedStatus: "need_approval", ExpectedTables: []string{"customers"}, ExpectedResult: json.RawMessage(`[{"total":42}]`), ExpectedExampleIDs: []string{"valid", "missing"}}
	result := EvaluateCase(context.Background(), e, item, true)
	if !result.Passed || result.PlanningStatus != "need_approval" || result.Trace.Status != "executed" || result.RetrievedExpectedExamples != 1 || !result.InitialRetrievalHit || result.ModelCalls != 5 || result.ToolCalls != 5 {
		t.Fatal("evaluation conflated planning/execution or duplicate memory", result)
	}
}

func TestRetrievalRegressionCannotHideBehindPassingSQL(t *testing.T) {
	baseline := EvalReport{DatasetHash: "same", Cases: []EvalResult{{ID: "q", Passed: true, RetrievalEvaluated: true, ExpectedExampleCount: 2, RetrievedExpectedExamples: 2, InitialRetrievalHit: true}}}
	current := baseline
	current.Cases = append([]EvalResult{}, baseline.Cases...)
	current.Cases[0].RetrievedExpectedExamples = 1
	if err := CheckRegression(baseline, current); err == nil {
		t.Fatal("passing SQL concealed lost memory recall")
	}
	current = baseline
	current.ModelVersion = "changed"
	if err := CheckRegression(baseline, current); err == nil {
		t.Fatal("different models silently compared")
	}
	baseline.JudgeEnabled = true
	baseline.JudgeModelVersion = "qwen-v1"
	current = baseline
	current.JudgeModelVersion = "qwen-v2"
	if CheckRegression(baseline, current) == nil {
		t.Fatal("different evaluator models silently compared")
	}
}

func TestReviewedMemoryFixturesAndOfflineRecall(t *testing.T) {
	root := filepath.Join("..", "..")
	catalog, err := LoadCatalog(filepath.Join(root, "testdata", "sqlagent", "orders_catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string, target any) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, "testdata", "sqlagent", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := DecodeJSON(string(data), target); err != nil {
			t.Fatal(err)
		}
	}
	var cases []EvalCase
	var seeds []EvalSeed
	read("orders_memory_cases.json", &cases)
	read("orders_memory.json", &seeds)
	if err := ValidateCases(cases, catalog, 200); err != nil {
		t.Fatal(err)
	}
	if err := ValidateEvalSeeds(seeds, cases, catalog, 200); err != nil {
		t.Fatal(err)
	}
	r := EvaluateRecall(cases, seeds, catalog)
	if len(r.Cases) != 3 {
		t.Fatal("wrong recall slice", r)
	}
	assertRate(t, r.HitRate, 1)
	// Exact evaluation questions cannot be inserted as seed memory.
	seeds[0].Example.Question = cases[0].Question
	if ValidateEvalSeeds(seeds, cases, catalog, 200) == nil {
		t.Fatal("evaluation question leakage accepted")
	}
	seeds[0].Example.Question = "其他历史问题"
	seeds[0].Example.SQL = "DELETE FROM orders"
	if ValidateEvalSeeds(seeds, cases, catalog, 200) == nil {
		t.Fatal("unsafe seed SQL accepted")
	}
}
