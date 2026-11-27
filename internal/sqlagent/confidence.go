package sqlagent

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

const ConfidenceVersion = "evidence-answer-v1"

type ConfidenceDecision struct {
	Score   *int   `json:"score"`
	State   string `json:"state"`
	Retried bool   `json:"retried"`
	Reason  string `json:"reason"`
}

type EvidenceDecision struct {
	PolicyVersion string `json:"policy_version"`
	State         string `json:"state"`
	Retried       bool   `json:"retried"`
	Reason        string `json:"reason"`
}

func assessmentConfidence(a RetrievalAssessment, plan Plan) int {
	score := min(a.OverallScore, a.CoverageScore)
	if len(plan.Tables) > 0 {
		for _, table := range plan.Tables {
			found := false
			for _, item := range a.Items {
				if item.Kind == "schema" && item.ID == table.Table {
					score = min(score, item.Relevance, item.Applicability)
					found = true
				}
			}
			if !found {
				return 0
			}
		}
	}
	return score
}

func acceptedEvidence(a RetrievalAssessment) bool {
	return a.Version == JudgeVersion && a.Status == "completed" && a.ModelCalled && a.Decision == "proceed" && !a.Conflict && len(a.MissingFacts) == 0 && checksSupported(a.Checks, retrievalAspects) && validateSupportedReferences(a.Checks, a.Items) == nil
}

// CanAnswerConfidently is retained for compatibility. Authorization uses the
// stored checklist and SQL-bound independent review, never numeric scores.
func CanAnswerConfidently(trace *Trace) bool {
	if trace == nil || !trace.ConfidenceRouting || trace.EvidenceDecision == nil || trace.EvidenceDecision.PolicyVersion != ConfidenceVersion || trace.EvidenceDecision.State != "ready" || trace.SQL == "" || trace.Plan.Status != PlanReady || trace.Cost == nil || trace.ErrorCode != "" || len(trace.Assessments) == 0 {
		return false
	}
	a := trace.Assessments[len(trace.Assessments)-1]
	if !acceptedEvidence(a) || !selectionSupported(a, trace.Plan) {
		return false
	}
	return acceptedSQLReview(trace)
}

func selectionSupported(a RetrievalAssessment, plan Plan) bool {
	for _, table := range plan.Tables {
		found := false
		for _, item := range a.Items {
			if item.Kind == "schema" && item.ID == table.Table && item.Suitability == "usable" {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func setEvidenceDecision(trace *Trace, state, reason string, retried bool) {
	trace.EvidenceDecision = &EvidenceDecision{PolicyVersion: ConfidenceVersion, State: state, Retried: retried, Reason: reason}
	trace.Confidence = &ConfidenceDecision{State: state, Retried: retried, Reason: reason}
	if len(trace.Assessments) > 0 {
		a := trace.Assessments[len(trace.Assessments)-1]
		if a.ModelCalled && a.Status == "completed" {
			score := assessmentConfidence(a, trace.Plan)
			trace.Confidence.Score = &score
		}
	}
}

func markConfidenceSelection(trace *Trace, decision ConfidenceDecision) {
	setEvidenceDecision(trace, decision.State, decision.Reason, decision.Retried)
	trace.Status = "need_clarification"
	trace.SQL, trace.Cost = "", nil
	trace.Plan = Plan{}
}

func (e Engine) enforceConfidence(ctx context.Context, trace *Trace, c *judgeContext, catalog Catalog, input map[string]any) (bool, error) {
	if c.last == nil {
		markConfidenceSelection(trace, ConfidenceDecision{State: "unavailable", Reason: "证据评测尚未完成。"})
		return false, nil
	}
	if acceptedEvidence(*c.last) {
		setEvidenceDecision(trace, "supported", "所需证据与业务规则检查通过，等待SQL复核。", c.confidenceRetried)
		return true, nil
	}
	if c.last.Decision == "retrieve" && !c.confidenceRetried && c.rounds < maxJudgeRounds {
		c.confidenceRetried = true
		e.supplementEvidence(ctx, trace, c, catalog, input)
		if _, err := e.assessRetrieval(ctx, trace, c); err != nil {
			markConfidenceSelection(trace, ConfidenceDecision{State: "unavailable", Retried: true, Reason: "补充检索后的证据评测未完成。"})
			return false, nil
		}
		c.filter(input)
		recordPresentedExamples(trace, input)
		if acceptedEvidence(*c.last) {
			setEvidenceDecision(trace, "supported", "补检后证据和业务规则完整，等待SQL复核。", true)
			return true, nil
		}
	}
	question := c.last.Clarification
	if question == "" {
		question = BusinessClarification(trace.Question, strings.Join(c.last.MissingFacts, "；"))
	}
	markConfidenceSelection(trace, ConfidenceDecision{State: "needs_clarification", Retried: c.confidenceRetried, Reason: "业务事实、口径或证据存在未解决缺口。"})
	trace.Plan = Plan{Status: PlanClarify, Question: question}
	return false, nil
}

// FactualAnswer formats returned values without inventing a business interpretation.
func FactualAnswer(raw string) string {
	rows, err := resultRows(raw)
	if err != nil {
		return "查询已完成，请查看返回的数据。"
	}
	if len(rows) == 0 {
		return "当前筛选条件下没有找到记录。可检查时间范围、状态或关键词。"
	}
	if len(rows) == 1 {
		keys := []string{}
		for key := range rows[0] {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if len(keys) == 1 {
			value := rows[0][keys[0]]
			if value == nil {
				return "查询结果为空值（NULL），不能据此视为 0。"
			}
			return "查询结果：" + boundedText(fmt.Sprint(value), 2000) + "。"
		}
		parts := []string{}
		for _, key := range keys {
			value := rows[0][key]
			text := "空值（NULL）"
			if value != nil {
				text = fmt.Sprint(value)
			}
			parts = append(parts, key+"："+boundedText(text, 300))
			if len(parts) == 8 {
				break
			}
		}
		return strings.Join(parts, "\n")
	}
	return fmt.Sprintf("本次返回 %d 条记录，结果如下。", len(rows))
}
