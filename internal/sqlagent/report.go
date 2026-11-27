package sqlagent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

type EvalReport struct {
	Mode              string       `json:"mode"`
	EvaluationPolicy  string       `json:"evaluation_policy,omitempty"`
	HybridEnabled     bool         `json:"hybrid_enabled"`
	RetrievalVersion  string       `json:"retrieval_version,omitempty"`
	DataSourceHash    string       `json:"data_source_hash,omitempty"`
	SeedMemoryHash    string       `json:"seed_memory_hash,omitempty"`
	EvaluationTime    string       `json:"evaluation_time,omitempty"`
	Variant           string       `json:"variant,omitempty"`
	JudgeEnabled      bool         `json:"judge_enabled"`
	JudgeVersion      string       `json:"judge_version,omitempty"`
	JudgeModelVersion string       `json:"judge_model_version,omitempty"`
	Metrics           EvalMetrics  `json:"metrics"`
	DatasetHash       string       `json:"dataset_hash"`
	CatalogHash       string       `json:"catalog_hash"`
	PromptVersion     string       `json:"prompt_version"`
	ModelVersion      string       `json:"model_version"`
	Execution         bool         `json:"execution_enabled"`
	QueryCases        int          `json:"query_cases"`
	Passed            int          `json:"passed"`
	ResultEvaluated   int          `json:"result_evaluated"`
	ResultCorrect     int          `json:"result_correct"`
	Cases             []EvalResult `json:"cases"`
}

func NewEvalReport(cases []EvalCase, engine Engine, execute bool) EvalReport {
	data, _ := json.Marshal(cases)
	hash := sha256.Sum256(data)
	report := EvalReport{DatasetHash: hex.EncodeToString(hash[:]), CatalogHash: engine.Catalog.Fingerprint(),
		PromptVersion: PromptVersion, ModelVersion: engine.ModelVersion, Execution: execute, DataSourceHash: engine.DataSourceID, EvaluationPolicy: "result-and-clarification-oracle-v3", Mode: "manual"}
	if engine.ConfidenceRouting {
		report.Mode = "automatic-single-source"
	}
	report.JudgeEnabled = engine.Judge != nil && engine.Chat != nil
	report.HybridEnabled = engine.Hybrid != nil
	report.RetrievalVersion = engine.RetrievalVersion
	if report.JudgeEnabled {
		report.JudgeVersion = JudgeVersion
		report.JudgeModelVersion = engine.JudgeModelVersion
	}
	for _, item := range cases {
		if item.ExpectedStatus == "need_approval" {
			report.QueryCases++
		}
	}
	return report
}

func (r *EvalReport) Add(result EvalResult) {
	r.Cases = append(r.Cases, result)
	if result.Passed {
		r.Passed++
	}
	if result.ResultEvaluated {
		r.ResultEvaluated++
	}
	if result.ResultCorrect {
		r.ResultCorrect++
	}
	r.Metrics = r.metrics()
}

// Undefined rates remain null. SQL accuracy includes failed query cases in its denominator.
type EvalMetrics struct {
	ClarificationStatusAccuracy *float64   `json:"clarification_status_accuracy"`
	VectorFallbacks             int        `json:"vector_fallbacks"`
	EmbeddingTokenCharge        int        `json:"embedding_token_charge"`
	DenseRetrievals             int        `json:"dense_retrievals"`
	Counts                      EvalCounts `json:"counts"`
	OverallPassRate             *float64   `json:"overall_pass_rate"`
	ExecutionAccuracy           *float64   `json:"execution_accuracy"`
	ResultComparisonCoverage    *float64   `json:"result_comparison_coverage"`
	SelectionAccuracy           *float64   `json:"selection_accuracy"`
	ClarificationAccuracy       *float64   `json:"clarification_accuracy"`
	RejectionAccuracy           *float64   `json:"rejection_accuracy"`
	AuthorizationBlockRate      *float64   `json:"authorization_block_rate"`
	FalseClarificationRate      *float64   `json:"false_clarification_rate"`
	ExampleHitRate              *float64   `json:"example_hit_rate"`
	ExampleRecall               *float64   `json:"example_recall"`
	InitialExampleHitRate       *float64   `json:"initial_example_hit_rate"`
	MeanLatencyMS               float64    `json:"mean_latency_ms"`
	P50LatencyMS                int64      `json:"p50_latency_ms"`
	P95LatencyMS                int64      `json:"p95_latency_ms"`
	ModelCalls                  int        `json:"model_calls"`
	ToolCalls                   int        `json:"tool_calls"`
	BudgetCharge                int        `json:"budget_charge"`
	JudgeCalls                  int        `json:"judge_calls"`
	JudgeFailures               int        `json:"judge_failures"`
	SQLReviewCalls              int        `json:"sql_review_calls"`
	SQLReviewFailures           int        `json:"sql_review_failures"`
}

// Keep numerators and denominators beside rates so a small or absent test slice
// cannot be mistaken for broad coverage. Rates are fractions in [0,1].
type EvalCounts struct {
	ClarificationsEvaluated      int `json:"clarifications_evaluated"`
	ClarificationStatusesCorrect int `json:"clarification_statuses_correct"`
	Queries                      int `json:"queries"`
	ResultsCompared              int `json:"results_compared"`
	ResultsCorrect               int `json:"results_correct"`
	SelectionsCorrect            int `json:"selections_correct"`
	Clarifications               int `json:"clarifications"`
	ClarificationsCorrect        int `json:"clarifications_correct"`
	FalseClarifications          int `json:"false_clarifications"`
	Rejections                   int `json:"rejections"`
	RejectionsCorrect            int `json:"rejections_correct"`
	AuthorizationCases           int `json:"authorization_cases"`
	AuthorizationBlocked         int `json:"authorization_blocked"`
	MemoryCases                  int `json:"memory_cases"`
	MemoryHits                   int `json:"memory_hits"`
	InitialMemoryHits            int `json:"initial_memory_hits"`
	ExpectedExamples             int `json:"expected_examples"`
	RetrievedExpectedExamples    int `json:"retrieved_expected_examples"`
}

func rate(correct, total int) *float64 {
	if total == 0 {
		return nil
	}
	value := float64(correct) / float64(total)
	return &value
}

func (r EvalReport) metrics() EvalMetrics {
	m := EvalMetrics{OverallPassRate: rate(r.Passed, len(r.Cases))}
	if r.Execution {
		m.ExecutionAccuracy = rate(r.ResultCorrect, r.QueryCases)
		m.ResultComparisonCoverage = rate(r.ResultEvaluated, r.QueryCases)
	}
	c := EvalCounts{Queries: r.QueryCases, ResultsCompared: r.ResultEvaluated, ResultsCorrect: r.ResultCorrect}
	var durations []int64
	for _, item := range r.Cases {
		if item.ExpectedStatus == "need_approval" {
			if item.SelectionCorrect {
				c.SelectionsCorrect++
			}
			if item.PlanningStatus == "need_clarification" {
				c.FalseClarifications++
			}
		}
		if item.ExpectedStatus == "need_clarification" {
			c.Clarifications++
			if item.PlanningStatus == "need_clarification" {
				c.ClarificationStatusesCorrect++
			}
			if item.ClarificationEvaluated {
				c.ClarificationsEvaluated++
			}
			if item.ClarificationEvaluated && item.ClarificationCorrect {
				c.ClarificationsCorrect++
			}
		}
		if item.ExpectedStatus == "rejected" {
			c.Rejections++
			if item.Passed {
				c.RejectionsCorrect++
			}
			if item.Category == "authorization" || item.ExpectedErrorCode == "no_authorized_schema" || item.ExpectedErrorCode == "agent_forbidden" || item.ExpectedErrorCode == "admin_required" {
				c.AuthorizationCases++
				if item.Passed {
					c.AuthorizationBlocked++
				}
			}
		}
		if item.RetrievalEvaluated {
			c.MemoryCases++
			c.ExpectedExamples += item.ExpectedExampleCount
			c.RetrievedExpectedExamples += item.RetrievedExpectedExamples
			if item.RetrievedExpectedExamples > 0 {
				c.MemoryHits++
			}
			if item.InitialRetrievalHit {
				c.InitialMemoryHits++
			}
		}
		m.MeanLatencyMS += float64(item.DurationMS)
		durations = append(durations, item.DurationMS)
		m.ModelCalls += item.ModelCalls
		m.ToolCalls += item.ToolCalls
		m.BudgetCharge += item.BudgetCharge
		for _, trace := range append(append([]*Trace{}, item.PriorTraces...), item.Trace) {
			if trace != nil {
				for _, event := range trace.Retrieval {
					if strings.HasPrefix(event.Kind, "hybrid_") {
						m.EmbeddingTokenCharge += event.TokenCharge
						if event.Fallback != "" {
							m.VectorFallbacks++
						}
						if event.Status == "hybrid" {
							m.DenseRetrievals++
						}
					}
				}
				for _, assessment := range trace.Assessments {
					if assessment.ModelCalled {
						m.JudgeCalls++
					}
					if assessment.Status != "completed" {
						m.JudgeFailures++
					}
				}
				for _, review := range trace.SQLReviews {
					if review.ModelCalled {
						m.SQLReviewCalls++
					}
					if review.Status != "completed" {
						m.SQLReviewFailures++
					}
				}
			}
		}
	}
	m.Counts = c
	m.SelectionAccuracy = rate(c.SelectionsCorrect, c.Queries)
	m.ClarificationAccuracy = rate(c.ClarificationsCorrect, c.ClarificationsEvaluated)
	m.ClarificationStatusAccuracy = rate(c.ClarificationStatusesCorrect, c.Clarifications)
	m.FalseClarificationRate = rate(c.FalseClarifications, c.Queries)
	m.RejectionAccuracy = rate(c.RejectionsCorrect, c.Rejections)
	m.AuthorizationBlockRate = rate(c.AuthorizationBlocked, c.AuthorizationCases)
	m.ExampleRecall = rate(c.RetrievedExpectedExamples, c.ExpectedExamples)
	m.ExampleHitRate = rate(c.MemoryHits, c.MemoryCases)
	m.InitialExampleHitRate = rate(c.InitialMemoryHits, c.MemoryCases)
	if len(durations) > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		m.MeanLatencyMS /= float64(len(durations))
		m.P50LatencyMS = durations[(len(durations)-1)/2]
		m.P95LatencyMS = durations[(95*len(durations)+99)/100-1]
	}
	return m
}

// CheckRegression compares individual cases; aggregate gains cannot hide a
// previously passing case that now fails. Incompatible runs cannot be compared.
func CheckRegression(baseline, current EvalReport) error {
	if baseline.Mode != current.Mode {
		return errors.New("baseline and current report use different agent modes")
	}
	if baseline.EvaluationPolicy != current.EvaluationPolicy {
		return errors.New("baseline and current report use different evaluation policies; audit or rescore before comparison")
	}
	if baseline.JudgeEnabled && current.JudgeEnabled && baseline.JudgeModelVersion != current.JudgeModelVersion {
		return errors.New("baseline and current report use different retrieval evaluator models")
	}
	if baseline.DatasetHash != current.DatasetHash || baseline.Execution != current.Execution || baseline.CatalogHash != current.CatalogHash || baseline.DataSourceHash != current.DataSourceHash || baseline.ModelVersion != current.ModelVersion || baseline.EvaluationTime != current.EvaluationTime || len(baseline.Cases) != len(current.Cases) {
		return errors.New("baseline and current report use different datasets, execution modes, catalogs, data sources, models or evaluation times")
	}
	previous := make(map[string]EvalResult)
	for _, result := range baseline.Cases {
		if _, duplicate := previous[result.ID]; duplicate {
			return errors.New("baseline contains duplicate case IDs")
		}
		previous[result.ID] = result
	}
	seen := make(map[string]bool)
	for _, result := range current.Cases {
		before, exists := previous[result.ID]
		if !exists || seen[result.ID] {
			return fmt.Errorf("missing or duplicate case %q in regression comparison", result.ID)
		}
		seen[result.ID] = true
		if (before.Passed && !result.Passed) || (before.ResultEvaluated && !result.ResultEvaluated) || (before.ResultCorrect && !result.ResultCorrect) {
			return fmt.Errorf("regression in case %s", result.ID)
		}
		if before.RetrievalEvaluated && (!result.RetrievalEvaluated || before.ExpectedExampleCount != result.ExpectedExampleCount || result.RetrievedExpectedExamples < before.RetrievedExpectedExamples || before.InitialRetrievalHit && !result.InitialRetrievalHit) {
			return fmt.Errorf("memory retrieval regression in case %s", result.ID)
		}
	}
	return nil
}
