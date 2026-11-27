package sqlagent

import (
	"context"
	"encoding/json"
	"errors"
	"sql-agent/internal/llm"
	"strings"
	"testing"
)

func automaticReviewEngine(t *testing.T, extra ...scriptedAction) Engine {
	t.Helper()
	actions := []scriptedAction{selectCustomers(), {"check_sql", `{"sql":"SELECT COUNT(*) AS total FROM customers"}`}, {"explain_sql", `{}`}, {"request_approval", `{}`}}
	e := loopEngine(t, append(actions, extra...)...)
	e.ConfidenceRouting = true
	e.Loop.MaxTokens = 512000
	e.Judge = func(_ context.Context, r llm.Request) (llm.Response, error) {
		return judgeResponse(t, r, "proceed", func(w map[string]any) { w["overall_score"], w["coverage_score"] = 100, 100 }), nil
	}
	return e
}

func changedSQLReview(ctx context.Context, r llm.Request, change func(map[string]any)) (llm.Response, error) {
	response, err := testSQLReviewResponse(ctx, r)
	var wire map[string]any
	_ = json.Unmarshal([]byte(response.Message.ToolCalls[0].Function.Arguments), &wire)
	change(wire)
	raw, _ := json.Marshal(wire)
	response.Message.ToolCalls[0].Function.Arguments = string(raw)
	return response, err
}

func TestSQLReviewFailureCannotExecuteEvenWithPerfectEvidenceScore(t *testing.T) {
	for _, name := range []string{"missing", "provider", "invalid", "business_gap"} {
		t.Run(name, func(t *testing.T) {
			e := automaticReviewEngine(t)
			switch name {
			case "missing":
				e.ReviewSQL = nil
			case "provider":
				e.ReviewSQL = func(context.Context, llm.Request) (llm.Response, error) {
					return llm.Response{}, errors.New("provider down")
				}
			case "invalid":
				e.ReviewSQL = func(ctx context.Context, r llm.Request) (llm.Response, error) {
					return changedSQLReview(ctx, r, func(w map[string]any) { w["decision"] = "revise" })
				}
			case "business_gap":
				e.ReviewSQL = func(ctx context.Context, r llm.Request) (llm.Response, error) {
					return changedSQLReview(ctx, r, func(w map[string]any) {
						w["checks"].([]any)[1].(map[string]any)["status"] = "needs_user"
						w["clarification"] = "请确认客户的统计口径。"
					})
				}
			}
			e.Executor = func(context.Context, string) (string, error) { t.Fatal("unreviewed SQL executed"); return "", nil }
			trace, err := e.Prepare(context.Background(), "统计客户数量", "user")
			if err != nil || trace.Status != "need_clarification" || trace.SQL != "" || CanAnswerConfidently(trace) {
				t.Fatalf("failed SQL review passed: %+v %v", trace, err)
			}
			if name == "business_gap" && (trace.Plan.Status != PlanClarify || trace.Plan.Question == "") {
				t.Fatal("actual business gap was not clarified")
			}
			trace.Status = "need_approval"
			if _, err := e.Execute(context.Background(), trace, "user"); err == nil {
				t.Fatal("direct execution bypassed independent review")
			}
		})
	}
}

func TestSQLReviewRepairRechecksSQLAndHasBoundedAttempts(t *testing.T) {
	for _, alwaysReject := range []bool{false, true} {
		e := automaticReviewEngine(t, scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
		calls, explains := 0, 0
		e.Inspect = func(context.Context, string) (Cost, error) { explains++; return Cost{EstimatedRows: 20}, nil }
		e.ReviewSQL = func(ctx context.Context, r llm.Request) (llm.Response, error) {
			calls++
			if explains != calls {
				t.Fatal("revised SQL was not checked and explained again")
			}
			if calls == 1 || alwaysReject {
				return changedSQLReview(ctx, r, func(w map[string]any) {
					w["checks"].([]any)[4].(map[string]any)["status"] = "violated"
					w["checks"].([]any)[4].(map[string]any)["reason"] = "应按客户编号计数"
					w["decision"], w["issues"] = "revise", []string{"请按客户编号计数"}
				})
			}
			return testSQLReviewResponse(ctx, r)
		}
		trace, err := e.Prepare(context.Background(), "统计客户数量", "user")
		if err != nil || calls != 2 || explains != 2 || len(trace.SQLReviews) != 2 {
			t.Fatalf("review repair budget/checks: %+v %v", trace, err)
		}
		if alwaysReject {
			if trace.SQL != "" || CanAnswerConfidently(trace) || trace.EvidenceDecision.State != "unavailable" {
				t.Fatal("repeatedly rejected SQL passed")
			}
		} else if !CanAnswerConfidently(trace) || trace.SQLReviews[0].Binding == trace.SQLReviews[1].Binding {
			t.Fatal("revised SQL did not obtain a fresh bound review")
		}
	}
}

func TestDefaultBudgetAllowsSQLRepairAndSecondReview(t *testing.T) {
	for _, reportUsage := range []bool{true, false} {
		name := "reported_usage"
		if !reportUsage {
			name = "byte_fallback"
		}
		t.Run(name, func(t *testing.T) {
			for _, budget := range []int{64000, 0} {
				e := automaticReviewEngine(t,
					scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM customers"}`},
					scriptedAction{"explain_sql", `{}`},
					scriptedAction{"request_approval", `{}`})
				e.Loop = LoopLimits{MaxTokens: budget}
				chat, judge := e.Chat, e.Judge
				e.Chat = func(ctx context.Context, request llm.Request) (llm.Response, error) {
					response, err := chat(ctx, request)
					if reportUsage {
						response.TotalTokens = 5000
					}
					return response, err
				}
				e.Judge = func(ctx context.Context, request llm.Request) (llm.Response, error) {
					response, err := judge(ctx, request)
					if reportUsage {
						response.TotalTokens = 8000
					}
					return response, err
				}
				reviews, explains := 0, 0
				e.Inspect = func(context.Context, string) (Cost, error) {
					explains++
					return Cost{EstimatedRows: 20}, nil
				}
				e.ReviewSQL = func(ctx context.Context, request llm.Request) (llm.Response, error) {
					reviews++
					if explains != reviews {
						t.Fatal("SQL revision skipped plan inspection")
					}
					response, err := changedSQLReview(ctx, request, func(w map[string]any) {
						if reviews == 1 {
							w["checks"].([]any)[4].(map[string]any)["status"] = "violated"
							w["decision"], w["issues"] = "revise", []string{"请按客户编号计数"}
						}
					})
					response.TotalTokens = 0
					if reportUsage {
						response.TotalTokens = 7000
					}
					return response, err
				}
				e.Executor = func(context.Context, string) (string, error) {
					t.Fatal("planning executed business SQL")
					return "", nil
				}
				history := []llm.Message{{Role: "user", Content: strings.Repeat("previous customer query; ", 250)}}
				trace, err := e.PrepareWithHistory(context.Background(), "统计客户数量", "user", history)
				if budget == 64000 {
					if CanAnswerConfidently(trace) {
						t.Fatal("regression fixture did not reproduce the old budget failure")
					}
					continue
				}
				if err != nil || !CanAnswerConfidently(trace) || reviews != 2 || explains != 2 || len(trace.Actions) != 7 {
					t.Fatalf("default budget stopped SQL repair: reviews=%d explains=%d trace=%+v err=%v", reviews, explains, trace, err)
				}
			}
		})
	}
}

func TestAutomaticReviewBindsAllSemanticInputsButNotDiagnosticScores(t *testing.T) {
	e := automaticReviewEngine(t)
	trace, err := e.Prepare(context.Background(), "统计客户数量", "user")
	if err != nil || !CanAnswerConfidently(trace) {
		t.Fatalf("setup: %+v %v", trace, err)
	}
	raw, _ := json.Marshal(trace)
	for name, mutate := range map[string]func(*Trace){
		"sql":          func(tr *Trace) { tr.SQL = "SELECT id FROM customers LIMIT 200" },
		"question":     func(tr *Trace) { tr.Question = "统计昨天客户数量" },
		"role":         func(tr *Trace) { tr.Role = "admin" },
		"catalog":      func(tr *Trace) { tr.CatalogHash = "changed" },
		"config":       func(tr *Trace) { tr.ConfigHash = "changed" },
		"plan":         func(tr *Trace) { tr.Plan.Tables[0].Purpose = "changed" },
		"cost":         func(tr *Trace) { tr.Cost.EstimatedRows++ },
		"evidence":     func(tr *Trace) { tr.Assessments[0].ContextHash = "changed" },
		"check":        func(tr *Trace) { tr.Assessments[0].Checks[0].Reason = "changed" },
		"suitability":  func(tr *Trace) { tr.Assessments[0].Items[0].Suitability = "incompatible" },
		"old_record":   func(tr *Trace) { tr.EvidenceDecision = nil; tr.SQLReviews = nil },
		"old_protocol": func(tr *Trace) { tr.Assessments[0].Version = "retrieval-judge-v7" },
	} {
		t.Run(name, func(t *testing.T) {
			var tr Trace
			_ = json.Unmarshal(raw, &tr)
			mutate(&tr)
			if CanAnswerConfidently(&tr) {
				t.Fatal("changed input reused old SQL review")
			}
			e.Executor = func(context.Context, string) (string, error) { t.Fatal("tampered SQL executed"); return "", nil }
			if _, err := e.Execute(context.Background(), &tr, "user"); err == nil {
				t.Fatal("direct execute accepted changed inputs")
			}
		})
	}
	trace.Assessments[0].OverallScore, trace.Assessments[0].CoverageScore = 0, 0
	for i := range trace.Assessments[0].Items {
		trace.Assessments[0].Items[i].Relevance, trace.Assessments[0].Items[i].Applicability = 0, 0
	}
	if !CanAnswerConfidently(trace) {
		t.Fatal("numeric monitoring scores still authorize execution")
	}
	executions := 0
	e.Executor = func(context.Context, string) (string, error) { executions++; return `[{"total":2}]`, nil }
	if _, err := e.Execute(context.Background(), trace, "user"); err != nil || executions != 1 {
		t.Fatalf("valid proof: %v", err)
	}
	if _, err := e.Execute(context.Background(), trace, "user"); err == nil || executions != 1 {
		t.Fatal("same trace executed twice")
	}
}

func TestRuleCheckRejectsInventedIncompleteOrDuplicateEvidence(t *testing.T) {
	candidates := []EvidenceCandidate{{Kind: "schema", ID: "customers", Content: testCatalog().ForRole("user").Tables[0]}}
	for name, mutate := range map[string]func([]RuleCheck) []RuleCheck{
		"missing_aspect":   func(c []RuleCheck) []RuleCheck { return c[1:] },
		"duplicate_aspect": func(c []RuleCheck) []RuleCheck { c[1] = c[0]; return c },
		"unknown_aspect":   func(c []RuleCheck) []RuleCheck { c[0].Aspect = "invented"; return c },
		"unknown_evidence": func(c []RuleCheck) []RuleCheck {
			c[0].Evidence = []EvidenceReference{{Kind: "schema", ID: "invented", Columns: []string{}}}
			return c
		},
		"unknown_column": func(c []RuleCheck) []RuleCheck {
			c[0].Evidence = []EvidenceReference{{Kind: "schema", ID: "customers", Columns: []string{"invented"}}}
			return c
		},
		"no_citation":         func(c []RuleCheck) []RuleCheck { c[0].Evidence = []EvidenceReference{}; return c },
		"core_not_applicable": func(c []RuleCheck) []RuleCheck { c[0].Status = "not_applicable"; return c },
	} {
		t.Run(name, func(t *testing.T) {
			if validateRuleChecks(mutate(testRuleChecks(retrievalAspects, candidates)), retrievalAspects, candidates) == nil {
				t.Fatal("invalid checklist accepted")
			}
		})
	}
}

func TestSupportedChecksCannotRelyOnRejectedCandidates(t *testing.T) {
	candidates := []EvidenceCandidate{{Kind: "schema", ID: "customers", Content: testCatalog().ForRole("user").Tables[0]}}
	checks := testRuleChecks(retrievalAspects, candidates)
	for _, suitability := range []string{"irrelevant", "incompatible", "needs_context"} {
		items := []CandidateScore{{Kind: "schema", ID: "customers", Suitability: suitability}}
		if validateSupportedReferences(checks, items) == nil {
			t.Fatal("unsupported reference was accepted", suitability)
		}
	}
}

func TestSQLReviewCanRepairOneInvalidContractWithinSameReviewBudget(t *testing.T) {
	e := automaticReviewEngine(t)
	calls, explains := 0, 0
	e.Inspect = func(context.Context, string) (Cost, error) { explains++; return Cost{EstimatedRows: 20}, nil }
	e.ReviewSQL = func(ctx context.Context, r llm.Request) (llm.Response, error) {
		calls++
		if calls == 1 {
			return changedSQLReview(ctx, r, func(w map[string]any) {
				w["checks"].([]any)[0].(map[string]any)["evidence"] = []any{map[string]any{"kind": "schema", "id": "invented", "columns": []string{}}}
			})
		}
		var input map[string]any
		_ = json.Unmarshal([]byte(r.Messages[1].Content), &input)
		if input["contract_repair"] == nil {
			t.Fatal("invalid contract was retried without corrective context")
		}
		return testSQLReviewResponse(ctx, r)
	}
	trace, err := e.Prepare(context.Background(), "统计客户数量", "user")
	if err != nil || calls != 2 || explains != 1 || !CanAnswerConfidently(trace) || trace.SQLReviews[0].Binding != trace.SQLReviews[1].Binding || trace.SQLReviews[0].FailureCode != "invalid_contract" {
		t.Fatalf("contract repair did not share the same SQL and budget: %+v %v", trace, err)
	}
}

func TestEvidenceIDConstraintDoesNotRestrictReasonsOrColumnNames(t *testing.T) {
	schema := ruleCheckSchemaForCandidates(sqlReviewAspects, []EvidenceCandidate{{Kind: "schema", ID: "customers"}})
	properties := schema["items"].(map[string]any)["properties"].(map[string]any)
	ref := properties["evidence"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	ids := ref["id"].(map[string]any)["enum"].([]string)
	if len(ids) != 1 || ids[0] != "customers" {
		t.Fatal("current candidate IDs were not constrained")
	}
	if _, ok := properties["reason"].(map[string]any)["enum"]; ok {
		t.Fatal("evidence IDs leaked into reason schema")
	}
	if _, ok := ref["columns"].(map[string]any)["items"].(map[string]any)["enum"]; ok {
		t.Fatal("evidence IDs leaked into column schema")
	}
}
