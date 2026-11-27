package sqlagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sql-agent/internal/llm"
	"strings"
	"testing"
	"time"
)

func judgeResponse(t *testing.T, request llm.Request, decision string, change func(map[string]any)) llm.Response {
	t.Helper()
	if len(request.Tools) != 1 || request.Tools[0].Function.Name != "submit_retrieval_evaluation" || len(request.Messages) != 2 || request.Messages[0].Content != RetrievalJudgePrompt {
		t.Fatal("judge shares planner tools or transcript")
	}
	var input judgeContext
	if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil {
		t.Fatal(err)
	}
	items := []CandidateScore{}
	for _, item := range input.Candidates {
		items = append(items, CandidateScore{Kind: item.Kind, ID: item.ID, Relevance: 90, Applicability: 90, Reason: "当前问题可使用此依据", Suitability: "usable"})
	}
	wire := map[string]any{"overall_score": 90, "coverage_score": 90, "conflict": false, "items": items, "missing_facts": []string{}, "decision": decision, "search_query": "客户数量口径", "clarification": "请确认要统计的客户口径。"}
	if change != nil {
		change(wire)
	}
	if _, ok := wire["checks"]; !ok {
		checks := testRuleChecks(retrievalAspects, input.Candidates)
		status := "supported"
		if wire["decision"] == "retrieve" {
			status = "missing_evidence"
		}
		if wire["decision"] == "clarify" {
			status = "needs_user"
		}
		if wire["conflict"] == true {
			status = "conflict"
		}
		if facts, ok := wire["missing_facts"].([]string); ok && len(facts) > 0 && status == "supported" {
			status = "missing_evidence"
		}
		if status != "supported" {
			checks[1].Status = status
			checks[1].Reason = "需要补充当前指标口径"
		}
		wire["checks"] = checks
	}
	raw, _ := json.Marshal(wire)
	return llm.Response{Message: llm.Message{Content: "hidden-judge-reasoning", ToolCalls: []llm.ToolCall{{ID: "judge-call", Type: "function", Function: llm.FunctionCall{Name: "submit_retrieval_evaluation", Arguments: string(raw)}}}}}
}

func testRuleChecks(aspects []string, candidates []EvidenceCandidate) []RuleCheck {
	refs := []EvidenceReference{}
	for _, candidate := range candidates {
		if candidate.Kind == "schema" {
			refs = append(refs, EvidenceReference{Kind: "schema", ID: candidate.ID, Columns: []string{}})
			break
		}
	}
	checks := []RuleCheck{}
	for _, aspect := range aspects {
		checks = append(checks, RuleCheck{Aspect: aspect, Status: "supported", Reason: "当前真实证据支持此要求", Evidence: refs})
	}
	return checks
}

func testSQLReviewResponse(_ context.Context, request llm.Request) (llm.Response, error) {
	var input struct {
		Evidence []EvidenceCandidate `json:"evidence"`
	}
	_ = json.Unmarshal([]byte(request.Messages[1].Content), &input)
	// Round-trip contents decode as maps; only reference IDs are needed here.
	raw, _ := json.Marshal(map[string]any{"decision": "accept", "checks": testRuleChecks(sqlReviewAspects, input.Evidence), "issues": []string{}, "clarification": ""})
	return llm.Response{TotalTokens: 20, Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: "review", Type: "function", Function: llm.FunctionCall{Name: "review_sql_rules", Arguments: string(raw)}}}}}, nil
}

func TestJudgeRequiresAllCandidatesAndAccountsReportedUsage(t *testing.T) {
	e := loopEngine(t, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT id FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	e.Loop.MaxTokens = 20000
	chat := e.Chat
	e.Chat = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		response, err := chat(ctx, request)
		response.TotalTokens = 25
		return response, err
	}
	e.Judge = func(_ context.Context, request llm.Request) (llm.Response, error) {
		var input struct {
			CandidateCount int                 `json:"candidate_count"`
			Required       []string            `json:"required_candidates"`
			Candidates     []EvidenceCandidate `json:"candidates"`
		}
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil {
			t.Fatal(err)
		}
		items := request.Tools[0].Function.Parameters.(map[string]any)["properties"].(map[string]any)["items"].(map[string]any)
		if input.CandidateCount == 0 || input.CandidateCount != len(input.Candidates) || len(input.Required) != input.CandidateCount || items["minItems"] != input.CandidateCount || items["maxItems"] != input.CandidateCount {
			t.Fatal("judge contract does not require all candidates")
		}
		response := judgeResponse(t, request, "proceed", nil)
		response.TotalTokens = 20
		return response, nil
	}
	trace, err := e.Prepare(context.Background(), "客户数量", "user")
	if err != nil || trace.Status != "need_approval" || trace.TokenCharge != 120 {
		t.Fatalf("judge usage was replaced by a byte reservation: %+v %v", trace, err)
	}
}

func TestJudgeReceivesCombinedAuthorizedContextAndFiltersIrrelevantMemory(t *testing.T) {
	e := loopEngine(t, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers WHERE id > 500"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	e.Loop.MaxTokens = 256000
	e.SearchExamples = func(string, int) ([]Example, error) {
		bad := safeExample()
		bad.QueryID = "invalid"
		bad.Question = "FORBIDDEN_MEMORY"
		bad.SQL = "DELETE FROM customers"
		return []Example{bad, safeExample()}, nil
	}
	e.Knowledge = Knowledge{Version: "1", Entries: []KnowledgeItem{{ID: "customer_rule", Title: "客户数量", Content: "客户数量是 customers 行数", AllowedRoles: []string{"user"}, Tables: []string{"customers"}}}}
	e.Now = func() time.Time { return time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC) }
	history := []llm.Message{{Role: "user", Content: "统计编号大于 100 的客户"}, {Role: "assistant", Content: "请确认新阈值"}}
	calls := 0
	e.Judge = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		calls++
		text := request.Messages[1].Content
		for _, required := range []string{"customer_rule", `"query_id":"valid"`, "customers", "500", "100", "2026-11-26"} {
			if !strings.Contains(text, required) {
				t.Fatal("missing combined context", required)
			}
		}
		if strings.Contains(text, "FORBIDDEN_MEMORY") || strings.Contains(text, "private_audit") || strings.Contains(text, `"name":"email"`) {
			t.Fatal("unauthorized evidence reached judge")
		}
		return judgeResponse(t, request, "proceed", func(wire map[string]any) {
			items := wire["items"].([]CandidateScore)
			for i := range items {
				if items[i].Kind == "example" {
					items[i].Relevance = 10
					items[i].Applicability = 10
					items[i].Suitability = "irrelevant"
				}
			}
			wire["items"] = items
		}), nil
	}
	chat := e.Chat
	e.Chat = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		for _, message := range request.Messages {
			if strings.Contains(message.Content, "hidden-judge-reasoning") {
				t.Fatal("judge reasoning persisted")
			}
		}
		var input struct {
			Examples []Example `json:"confirmed_examples"`
		}
		if request.Messages[len(request.Messages)-1].Role == "user" {
			_ = json.Unmarshal([]byte(request.Messages[len(request.Messages)-1].Content), &input)
			if len(input.Examples) != 0 {
				t.Fatal("irrelevant example reached planner")
			}
		}
		return chat(ctx, request)
	}
	trace, err := e.PrepareWithHistory(context.Background(), "改成编号大于 500 的客户数量", "user", history)
	if err != nil || trace.Status != "need_approval" || calls != 1 || len(trace.Assessments) != 1 || trace.ExampleCount != 0 || len(trace.Retrieval[0].AcceptedIDs) != 0 {
		t.Fatal("combined judge/filter failed", trace, err)
	}
	// A score never substitutes for approval or the current execution policy.
	e.Judge = nil
	if _, err := e.Execute(context.Background(), trace, "user"); err == nil || trace.ErrorCode != "approval_stale" {
		t.Fatal("judge configuration change reused approval")
	}
}

func TestLowEvidenceBlocksPlanningThenReevaluatesNewRetrieval(t *testing.T) {
	e := loopEngine(t, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	e.Loop.MaxTokens = 256000
	e.Knowledge = Knowledge{Version: "1", Entries: []KnowledgeItem{{ID: "count_rule", Title: "会员口径", Content: "用编号计数", AllowedRoles: []string{"user"}}}}
	judged := 0
	e.Judge = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		judged++
		if judged == 1 {
			return judgeResponse(t, request, "retrieve", func(wire map[string]any) {
				wire["coverage_score"] = 30
				wire["missing_facts"] = []string{"需查找客户口径"}
			}), nil
		}
		if !strings.Contains(request.Messages[1].Content, "count_rule") {
			t.Fatal("newly recalled evidence absent from reevaluation")
		}
		return judgeResponse(t, request, "proceed", nil), nil
	}
	planner := e.Chat
	e.Chat = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		if judged != 2 {
			t.Fatal("planner called before supplemental evidence was evaluated")
		}
		return planner(ctx, request)
	}
	trace, err := e.Prepare(context.Background(), "统计客户", "user")
	if err != nil || trace.Status != "need_approval" || judged != 2 || trace.Actions[0].Tool != "evidence_retrieval" || trace.Assessments[0].ContextHash == trace.Assessments[1].ContextHash {
		t.Fatal("low evidence bypassed gate or new context not evaluated", trace, err)
	}
}

func TestJudgeUnresolvedSupplementTurnsIntoClarificationWithoutPlanner(t *testing.T) {
	e := loopEngine(t)
	e.Loop.MaxTokens = 256000
	calls := 0
	e.Judge = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		calls++
		return judgeResponse(t, request, "retrieve", func(wire map[string]any) {
			wire["coverage_score"] = 20
			wire["missing_facts"] = []string{"业务指标未定义"}
		}), nil
	}
	trace, err := e.Prepare(context.Background(), "业务增长", "user")
	if err != nil || calls != 2 || trace.Status != "need_clarification" || trace.SQL != "" || trace.Plan.Question != "请确认要统计的客户口径。" || trace.Assessments[1].Decision != "retrieve" {
		t.Fatal("retry limit did not stop and ask", trace, err)
	}
}

func TestJudgeFiltersToolMemoryBeforePlannerAndHitCounting(t *testing.T) {
	e := loopEngine(t, scriptedAction{"search_examples", `{"query":"客户数量"}`}, scriptedAction{"ask_user", `{"question":"需要哪个时间范围？"}`})
	e.Loop.MaxTokens = 256000
	searches := 0
	e.SearchExamples = func(string, int) ([]Example, error) {
		searches++
		if searches == 1 {
			return nil, nil
		}
		return []Example{safeExample()}, nil
	}
	e.Judge = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		return judgeResponse(t, request, "proceed", func(wire map[string]any) {
			items := wire["items"].([]CandidateScore)
			for i := range items {
				if items[i].Kind == "example" {
					items[i].Relevance = 10
					items[i].Suitability = "irrelevant"
				}
			}
			wire["items"] = items
		}), nil
	}
	chat := e.Chat
	turn := 0
	e.Chat = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		turn++
		if turn == 2 {
			var observation struct {
				Examples []Example `json:"examples"`
			}
			if err := json.Unmarshal([]byte(request.Messages[len(request.Messages)-1].Content), &observation); err != nil || len(observation.Examples) != 0 {
				t.Fatal("low-score tool memory reached planner", err)
			}
		}
		return chat(ctx, request)
	}
	trace, err := e.Prepare(context.Background(), "客户数量", "user")
	if err != nil || len(trace.Assessments) != 2 || trace.ExampleCount != 0 || len(trace.Retrieval[1].AcceptedIDs) != 0 {
		t.Fatal("tool filtering inflated hits", trace, err)
	}
}

func TestJudgeRequiresDescribedSchemaForLargeCatalog(t *testing.T) {
	e := loopEngine(t, selectCustomers(), scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	e.Loop.MaxTokens = 256000
	for i := 0; i < 60; i++ {
		e.Catalog.Tables = append(e.Catalog.Tables, Table{Name: fmt.Sprintf("extra_%d", i), AllowedRoles: []string{"user"}, Columns: []Column{{Name: "id"}}})
	}
	e.Judge = func(ctx context.Context, request llm.Request) (llm.Response, error) {
		return judgeResponse(t, request, "proceed", nil), nil
	}
	trace, err := e.Prepare(context.Background(), "customers 数量", "user")
	if err != nil || trace.Status != "need_approval" || trace.Actions[0].Tool != "evidence_retrieval" || trace.Assessments[0].Decision != "retrieve" || trace.Assessments[1].Decision != "proceed" || trace.Assessments[0].ContextHash == trace.Assessments[1].ContextHash {
		t.Fatal("large-catalog metadata treated as complete schema", trace, err)
	}
}

func TestJudgeHighScoreCannotOverrideMissingFactsOrConflicts(t *testing.T) {
	candidates := []EvidenceCandidate{{Kind: "schema", ID: "customers", Content: testCatalog().ForRole("user").Tables[0]}}
	ctx := &judgeContext{Candidates: candidates}
	data, _ := json.Marshal(ctx)
	request := llm.Request{Messages: []llm.Message{{Role: "system", Content: RetrievalJudgePrompt}, {Role: "user", Content: string(data)}}, Tools: []llm.Tool{judgeTool()}}
	for name, change := range map[string]func(map[string]any){
		"missing":  func(wire map[string]any) { wire["missing_facts"] = []string{"币种未定义"} },
		"conflict": func(wire map[string]any) { wire["conflict"] = true },
		"unusable schema": func(wire map[string]any) {
			items := wire["items"].([]CandidateScore)
			items[0].Applicability = 0
			items[0].Suitability = "incompatible"
			wire["items"] = items
		},
	} {
		t.Run(name, func(t *testing.T) {
			response := judgeResponse(t, request, "proceed", change)
			assessment, err := validateAssessment(response.Message.ToolCalls[0].Function.Arguments, candidates)
			if err != nil || assessment.Decision == "proceed" {
				t.Fatal("inconsistent high score bypassed server rules", assessment, err)
			}
		})
	}
}

func TestJudgeDoesNotPermitSelectingLowScoreOrUndescribedSchema(t *testing.T) {
	c := &judgeContext{Candidates: []EvidenceCandidate{{Kind: "schema", ID: "customers", Content: Table{Name: "customers"}}}, last: &RetrievalAssessment{Decision: "proceed", Items: []CandidateScore{{Kind: "schema", ID: "customers", Relevance: 90, Applicability: 90, Suitability: "usable"}}}}
	if c.validateSelection(customerPlan()) == nil {
		t.Fatal("undiscovered fields reached selection")
	}
	c.Candidates[0].Content = testCatalog().ForRole("user").Tables[0]
	c.last.Items[0].Relevance = 10
	c.last.Items[0].Suitability = "incompatible"
	if c.validateSelection(customerPlan()) == nil {
		t.Fatal("low relevance schema reached selection")
	}
	c.last.Items[0].Relevance = 90
	c.last.Items[0].Suitability = "usable"
	if err := c.validateSelection(customerPlan()); err != nil {
		t.Fatal(err)
	}
}

func TestJudgeInvalidOrUnavailableResponseCannotReachPlanner(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"out of range":  func(wire map[string]any) { wire["overall_score"] = 101 },
		"missing score": func(wire map[string]any) { delete(wire, "coverage_score") },
		"unknown id": func(wire map[string]any) {
			items := wire["items"].([]CandidateScore)
			items[0].ID = "invented"
			wire["items"] = items
		},
		"duplicate id": func(wire map[string]any) {
			items := wire["items"].([]CandidateScore)
			items[1] = items[0]
			wire["items"] = items
		},
		"missing candidates": func(wire map[string]any) { wire["items"] = []CandidateScore{} },
		"forged metadata":    func(wire map[string]any) { wire["status"] = "completed" },
		"invalid decision":   func(wire map[string]any) { wire["decision"] = "execute_sql" },
	} {
		t.Run(name, func(t *testing.T) {
			e := loopEngine(t)
			e.Judge = func(ctx context.Context, request llm.Request) (llm.Response, error) {
				return judgeResponse(t, request, "proceed", change), nil
			}
			trace, err := e.Prepare(context.Background(), "客户数量", "user")
			if err == nil || trace.ErrorCode != "retrieval_judge_unavailable" || trace.Assessments[0].Status != "invalid" {
				t.Fatal("invalid assessment reached planner", trace, err)
			}
		})
	}
	t.Run("transport", func(t *testing.T) {
		e := loopEngine(t)
		e.Judge = func(context.Context, llm.Request) (llm.Response, error) {
			return llm.Response{}, errors.New("PRIVATE_PROVIDER_ERROR")
		}
		trace, err := e.Prepare(context.Background(), "客户数量", "user")
		if err == nil || strings.Contains(err.Error(), "PRIVATE_PROVIDER_ERROR") || trace.Assessments[0].Status != "unavailable" {
			t.Fatal("judge failure passed or exposed provider content", trace, err)
		}
	})
	t.Run("budget", func(t *testing.T) {
		e := loopEngine(t)
		e.Loop.MaxTokens = 1
		e.Judge = func(context.Context, llm.Request) (llm.Response, error) {
			t.Fatal("budget exhausted but model called")
			return llm.Response{}, nil
		}
		trace, err := e.Prepare(context.Background(), "客户数量", "user")
		if err == nil || trace.Assessments[0].Status != "budget_exceeded" {
			t.Fatal("shared budget ignored", trace, err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		e := loopEngine(t)
		e.Loop.Timeout = time.Millisecond
		e.Judge = func(ctx context.Context, _ llm.Request) (llm.Response, error) {
			<-ctx.Done()
			return llm.Response{}, ctx.Err()
		}
		trace, err := e.Prepare(context.Background(), "客户数量", "user")
		if err == nil || trace.Status != "rejected" {
			t.Fatal("judge timeout bypassed gate", trace, err)
		}
	})
}
