package sqlagent

import (
	"context"
	"errors"
	"sql-agent/internal/llm"
	"strings"
	"testing"
)

func TestEvidenceRoutingIgnoresScoresAndRetriesOnlyRealGaps(t *testing.T) {
	for _, item := range []struct {
		name      string
		scores    []int
		status    string
		calls     int
		retry     bool
		decisions []string
	}{
		{"zero_but_supported", []int{0}, "need_approval", 1, false, []string{"proceed"}},
		{"below90_but_supported", []int{89}, "need_approval", 1, false, []string{"proceed"}},
		{"at90_supported", []int{90}, "need_approval", 1, false, []string{"proceed"}},
		{"at95_supported", []int{95}, "need_approval", 1, false, []string{"proceed"}},
		{"above95_supported", []int{100}, "need_approval", 1, false, []string{"proceed"}},
		{"high_but_missing_user_fact", []int{100}, "need_clarification", 1, false, []string{"clarify"}},
		{"high_but_missing_evidence", []int{100, 100}, "need_clarification", 2, true, []string{"retrieve", "retrieve"}},
		{"supplement_then_low_score_supported", []int{100, 0}, "need_approval", 2, true, []string{"retrieve", "proceed"}},
	} {
		t.Run(item.name, func(t *testing.T) {
			e := loopEngine(t, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT COUNT(*) AS total FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
			e.ConfidenceRouting = true
			e.Loop.MaxTokens = 256000
			calls := 0
			planner := e.Chat
			plannerCalls := 0
			e.Chat = func(ctx context.Context, r llm.Request) (llm.Response, error) { plannerCalls++; return planner(ctx, r) }
			e.Judge = func(_ context.Context, r llm.Request) (llm.Response, error) {
				if calls >= len(item.scores) {
					t.Fatal("unexpected extra confidence retry")
				}
				score := item.scores[calls]
				decision := item.decisions[calls]
				calls++
				return judgeResponse(t, r, decision, func(w map[string]any) {
					w["overall_score"] = score
					w["coverage_score"] = score
					items := w["items"].([]CandidateScore)
					for i := range items {
						items[i].Relevance = score
						items[i].Applicability = score
					}
					w["items"] = items
				}), nil
			}
			e.Executor = func(context.Context, string) (string, error) { t.Fatal("planning must not execute"); return "", nil }
			trace, err := e.Prepare(context.Background(), "统计客户数量", "user")
			if err != nil || trace.Status != item.status || calls != item.calls || trace.Confidence == nil || trace.Confidence.Retried != item.retry {
				t.Fatalf("unexpected routing: %+v %v", trace, err)
			}
			if item.status == "need_clarification" && (trace.SQL != "" || plannerCalls != 0 || CanAnswerConfidently(trace)) {
				t.Fatal("low confidence reached SQL planning or execution")
			}
			if item.status == "need_approval" && !CanAnswerConfidently(trace) {
				t.Fatal("high-confidence validated plan was not eligible")
			}
		})
	}
}

func TestConfidenceRoutingFailsClosedWithoutJudgeOrOnProviderFailure(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		e := loopEngine(t)
		e.ConfidenceRouting = true
		if unavailable {
			e.Judge = func(context.Context, llm.Request) (llm.Response, error) {
				return llm.Response{}, errors.New("provider unavailable")
			}
		}
		trace, err := e.Prepare(context.Background(), "客户数量", "user")
		if err != nil || trace.Status != "need_clarification" || trace.Confidence == nil || trace.Confidence.Score != nil || CanAnswerConfidently(trace) {
			t.Fatalf("missing judge became high confidence: %+v %v", trace, err)
		}
	}
}

func TestSelectedTableLowDiagnosticScoreDoesNotCauseRetry(t *testing.T) {
	actions := []scriptedAction{selectCustomers(), {"check_sql", `{"sql":"SELECT COUNT(*) AS total FROM customers"}`}, {"explain_sql", `{}`}, {"request_approval", `{}`}}
	e := loopEngine(t, actions...)
	e.ConfidenceRouting = true
	e.Loop.MaxTokens = 512000
	calls := 0
	e.Judge = func(_ context.Context, r llm.Request) (llm.Response, error) {
		calls++
		tableScore := 0
		return judgeResponse(t, r, "proceed", func(w map[string]any) {
			w["overall_score"] = 98
			w["coverage_score"] = 98
			items := w["items"].([]CandidateScore)
			for i := range items {
				items[i].Relevance = tableScore
				items[i].Applicability = tableScore
			}
			w["items"] = items
		}), nil
	}
	trace, err := e.Prepare(context.Background(), "统计客户数量", "user")
	if err != nil || trace.Status != "need_approval" || calls != 1 || trace.Confidence.Retried || !CanAnswerConfidently(trace) {
		t.Fatalf("selected evidence was not rechecked: %+v %v", trace, err)
	}
	checks := 0
	for _, action := range trace.Actions {
		if action.Tool == "check_sql" {
			checks++
		}
	}
	if checks != 1 {
		t.Fatal("new evidence reused an old checked SQL")
	}
}

func TestFactualAnswerPreservesValuesAndEmptyMeaning(t *testing.T) {
	for _, item := range []struct{ raw, want string }{{`[{"total":9007199254740993}]`, "9007199254740993"}, {`[{"total":0}]`, "结果：0"}, {`[{"total":null}]`, "不能据此视为 0"}, {`[]`, "没有找到记录"}, {`[{"id":1},{"id":2}]`, "返回 2 条记录"}} {
		if answer := FactualAnswer(item.raw); !strings.Contains(answer, item.want) {
			t.Errorf("unexpected answer %q", answer)
		}
	}
}
