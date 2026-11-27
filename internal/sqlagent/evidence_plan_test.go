package sqlagent

import (
	"context"
	"encoding/json"
	"sql-agent/internal/llm"
	"strings"
	"testing"
)

func proposalResponse(raw string) llm.Response {
	return llm.Response{TotalTokens: 20, Message: llm.Message{ToolCalls: []llm.ToolCall{{Type: "function", ID: "proposal", Function: llm.FunctionCall{Name: "propose_evidence_plan", Arguments: raw}}}}}
}

func TestEvidenceProposalCannotForgeSchemaAndIsIndependentOfJudge(t *testing.T) {
	for _, c := range []struct {
		name, table, column string
		valid               bool
	}{{"valid", "customers", "id", true}, {"forbidden_table", "private_audit", "id", false}, {"forbidden_column", "customers", "email", false}} {
		t.Run(c.name, func(t *testing.T) {
			e := testEngine(customerPlan(), "SELECT id FROM customers")
			trace := &Trace{Role: "user", Question: "客户"}
			catalog := e.Catalog.ForRole("user")
			input := map[string]any{"question": "客户", "catalog": catalog}
			evidence := newJudgeContext(input, nil)
			e.ProposeEvidence = func(_ context.Context, request llm.Request) (llm.Response, error) {
				if len(request.Tools) != 1 || request.Tools[0].Function.Name != "propose_evidence_plan" || request.Messages[0].Content != evidencePlanPrompt {
					t.Fatal("planner shares judge protocol")
				}
				raw, _ := json.Marshal(EvidencePlan{Status: "available", Tables: []Selection{{Table: c.table, Columns: []string{c.column}, Purpose: "客户计数"}}, Operations: []string{"COUNT行数"}})
				return proposalResponse(string(raw)), nil
			}
			e.proposeEvidence(context.Background(), trace, evidence, catalog, input)
			if (evidence.Proposal != nil) != c.valid || trace.TokenCharge != 20 || len(trace.Actions) != 1 {
				t.Fatal("proposal escaped validation", trace, evidence)
			}
			if c.valid && (len(evidence.Candidates) != 1 || evidence.Candidates[0].ID != "customers") {
				t.Fatal("context not focused")
			}
			if len(trace.Assessments) != 0 || CanAnswerConfidently(trace) || trace.SQL != "" {
				t.Fatal("proposal approved execution or fabricated judge")
			}
		})
	}
}

func TestEvidenceProposalCannotBypassMissingFactsAtAnyScore(t *testing.T) {
	e := loopEngine(t)
	e.ConfidenceRouting = true
	e.Loop.MaxTokens = 256000
	e.ProposeEvidence = func(context.Context, llm.Request) (llm.Response, error) {
		return proposalResponse(`{"status":"available","tables":[{"table":"customers","columns":["id"],"purpose":"计数"}],"operations":["COUNT rows"]}`), nil
	}
	calls := 0
	e.Judge = func(_ context.Context, request llm.Request) (llm.Response, error) {
		calls++
		if calls == 2 && !strings.Contains(request.Messages[1].Content, "candidate_evidence_plan") {
			t.Fatal("judge cannot independently review proposal")
		}
		return judgeResponse(t, request, "retrieve", func(w map[string]any) { w["overall_score"] = 100; w["coverage_score"] = 100 }), nil
	}
	trace, err := e.Prepare(context.Background(), "统计客户数量", "user")
	if err != nil || calls != 2 || trace.Status != "need_clarification" || trace.SQL != "" || CanAnswerConfidently(trace) {
		t.Fatal("proposal promoted insufficient score", trace, err)
	}
}
