package sqlagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"sort"
	"sql-agent/internal/llm"
	"strings"
	"time"
)

// ExtractResult rejects MCP tool errors before the result reaches the answer model.
func ExtractResult(raw string) (string, error) {
	var envelope struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if json.Unmarshal([]byte(raw), &envelope) == nil {
		if envelope.IsError {
			return "", errors.New("database tool reported an error")
		}
		if len(envelope.Content) > 0 {
			var parts []string
			for _, item := range envelope.Content {
				if item.Type == "text" && strings.TrimSpace(item.Text) != "" {
					// mcp-server-mysql@1.0.42 adds timing as a second text block.
					if strings.HasPrefix(strings.TrimSpace(item.Text), "Query execution time:") {
						continue
					}
					parts = append(parts, item.Text)
				}
			}
			if len(parts) != 1 {
				return "", errors.New("expected one JSON database result")
			}
			return strings.TrimSpace(parts[0]), nil
		}
	}
	return strings.TrimSpace(raw), nil
}

// CanonicalResult compares complete JSON row multisets (duplicates preserved),
// optionally respecting row order. Column names and null/string distinctions
// are significant. Numeric spellings such as 1 and 1.0 compare equally.
func CanonicalResult(raw string, ordered bool) (string, error) {
	if len(raw) > 4<<20 {
		return "", errors.New("database result exceeds 4 MiB")
	}
	text, err := ExtractResult(raw)
	if err != nil {
		return "", err
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", errors.New("database result is not JSON")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return "", errors.New("database result contains trailing data")
	}
	if object, ok := value.(map[string]any); ok {
		value = object["rows"]
	}
	rows, ok := value.([]any)
	if !ok {
		return "", errors.New("database result must be a JSON row array or an object containing rows")
	}
	encodedRows := make([]string, 0, len(rows))
	for _, row := range rows {
		if _, ok := row.(map[string]any); !ok {
			return "", errors.New("each database row must be a JSON object")
		}
		encoded, err := canonicalValue(row)
		if err != nil {
			return "", err
		}
		encodedRows = append(encodedRows, encoded)
	}
	if !ordered {
		sort.Strings(encodedRows)
	}
	data, _ := json.Marshal(encodedRows)
	return string(data), nil
}

func canonicalValue(value any) (string, error) {
	switch value := value.(type) {
	case json.Number:
		if len(value) > 1000 {
			return "", errors.New("numeric result is too long")
		}
		// Avoid allocating an enormous power of ten for untrusted exponent text.
		if strings.ContainsAny(string(value), "eE") {
			return "number:" + string(value), nil
		}
		number, ok := new(big.Rat).SetString(string(value))
		if !ok {
			return "", errors.New("invalid numeric result")
		}
		return "number:" + number.RatString(), nil
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		var parts []string
		for _, key := range keys {
			encodedKey, _ := json.Marshal(key)
			encoded, err := canonicalValue(value[key])
			if err != nil {
				return "", err
			}
			parts = append(parts, string(encodedKey)+":"+encoded)
		}
		return "{" + strings.Join(parts, ",") + "}", nil
	default:
		encoded, err := json.Marshal(value)
		return string(encoded), err
	}
}

type EvalCase struct {
	ClarificationRequiredTerms  [][]string          `json:"clarification_required_terms,omitempty"`
	ClarificationForbiddenTerms []string            `json:"clarification_forbidden_terms,omitempty"`
	Category                    string              `json:"category,omitempty"`
	PriorQuestions              []string            `json:"prior_questions,omitempty"`
	ExpectedExampleIDs          []string            `json:"expected_example_ids,omitempty"`
	ID                          string              `json:"id"`
	Question                    string              `json:"question"`
	Role                        string              `json:"role"`
	ExpectedStatus              string              `json:"expected_status"`
	ExpectedErrorCode           string              `json:"expected_error_code,omitempty"`
	ExpectedTables              []string            `json:"expected_tables,omitempty"`
	ExpectedColumns             map[string][]string `json:"expected_columns,omitempty"`
	ReferenceSQL                string              `json:"reference_sql,omitempty"`
	ExpectedResult              json.RawMessage     `json:"expected_result,omitempty"`
	Ordered                     bool                `json:"ordered,omitempty"`
}

type EvalResult struct {
	ClarificationEvaluated    bool     `json:"clarification_evaluated"`
	ClarificationCorrect      bool     `json:"clarification_correct"`
	Category                  string   `json:"category,omitempty"`
	ExpectedStatus            string   `json:"expected_status,omitempty"`
	ExpectedErrorCode         string   `json:"expected_error_code,omitempty"`
	PlanningStatus            string   `json:"planning_status,omitempty"`
	PlanningErrorCode         string   `json:"planning_error_code,omitempty"`
	DurationMS                int64    `json:"duration_ms"`
	ModelCalls                int      `json:"model_calls"`
	ToolCalls                 int      `json:"tool_calls"`
	BudgetCharge              int      `json:"budget_charge"`
	PriorTraces               []*Trace `json:"prior_traces,omitempty"`
	RetrievalEvaluated        bool     `json:"retrieval_evaluated"`
	ExpectedExampleCount      int      `json:"expected_example_count,omitempty"`
	RetrievedExpectedExamples int      `json:"retrieved_expected_examples,omitempty"`
	InitialRetrievalHit       bool     `json:"initial_retrieval_hit"`
	ID                        string   `json:"id"`
	Passed                    bool     `json:"passed"`
	SelectionCorrect          bool     `json:"selection_correct"`
	ResultEvaluated           bool     `json:"result_evaluated"`
	ResultCorrect             bool     `json:"result_correct"`
	Error                     string   `json:"error,omitempty"`
	Trace                     *Trace   `json:"trace,omitempty"`
}

func ValidateCases(cases []EvalCase, catalog Catalog, maxRows int) error {
	if len(cases) == 0 {
		return errors.New("evaluation dataset is empty")
	}
	ids := make(map[string]bool)
	for _, item := range cases {
		if len(item.PriorQuestions) > 4 {
			return fmt.Errorf("case %s has too many prior turns", item.ID)
		}
		for _, question := range item.PriorQuestions {
			if strings.TrimSpace(question) == "" || len([]rune(question)) > 16000 {
				return fmt.Errorf("invalid prior question in case %s", item.ID)
			}
		}
		seenExamples := map[string]bool{}
		for _, id := range item.ExpectedExampleIDs {
			if id == "" || seenExamples[id] {
				return fmt.Errorf("invalid example oracle in case %s", item.ID)
			}
			seenExamples[id] = true
		}
		if item.ID == "" || ids[item.ID] || strings.TrimSpace(item.Question) == "" || item.Role == "" {
			return fmt.Errorf("invalid or duplicate evaluation case %q", item.ID)
		}
		ids[item.ID] = true
		switch item.ExpectedStatus {
		case "need_approval":
			if len(item.ExpectedTables) == 0 || (item.ReferenceSQL == "" && len(item.ExpectedResult) == 0) || (item.ReferenceSQL != "" && len(item.ExpectedResult) != 0) {
				return fmt.Errorf("case %s requires expected tables and exactly one result oracle", item.ID)
			}
			filtered := catalog.ForRole(item.Role)
			plan, err := referencePlan(item.ExpectedTables, filtered)
			if err != nil {
				return fmt.Errorf("case %s: %w", item.ID, err)
			}
			if item.ReferenceSQL != "" {
				if _, err := GuardSQL(item.ReferenceSQL, filtered, plan, maxRows); err != nil {
					return fmt.Errorf("case %s reference SQL: %w", item.ID, err)
				}
			} else if _, err := CanonicalResult(string(item.ExpectedResult), item.Ordered); err != nil {
				return fmt.Errorf("case %s expected result: %w", item.ID, err)
			}
		case "need_clarification":
			if len(item.ExpectedTables) != 0 || item.ReferenceSQL != "" || len(item.ExpectedResult) != 0 {
				return fmt.Errorf("clarification case %s must not contain a query oracle", item.ID)
			}
			for _, alternatives := range item.ClarificationRequiredTerms {
				if len(alternatives) == 0 {
					return fmt.Errorf("empty clarification oracle in case %s", item.ID)
				}
				for _, term := range alternatives {
					if strings.TrimSpace(term) == "" {
						return fmt.Errorf("empty clarification term in case %s", item.ID)
					}
				}
			}
		case "rejected":
			if item.ExpectedErrorCode == "" {
				return fmt.Errorf("rejection case %s requires a specific error code", item.ID)
			}
		default:
			return fmt.Errorf("unknown expected status for case %s", item.ID)
		}
	}
	return nil
}

// EvaluateCase uses the same planner and guard as production. With execute=false,
// result accuracy is explicitly left unevaluated rather than reported as a pass.
func EvaluateCase(ctx context.Context, engine Engine, item EvalCase, execute bool) (result EvalResult) {
	started := time.Now()
	result = EvalResult{ID: item.ID, Category: item.Category, ExpectedStatus: item.ExpectedStatus, ExpectedErrorCode: item.ExpectedErrorCode}
	result.ClarificationEvaluated = item.ExpectedStatus == "need_clarification" && len(item.ClarificationRequiredTerms) > 0
	// Count every annotated memory case, including failures before planning.
	// Otherwise unavailable memory or early errors would inflate recall.
	result.RetrievalEvaluated = engine.SearchExamples != nil && len(item.ExpectedExampleIDs) > 0
	if result.RetrievalEvaluated {
		result.ExpectedExampleCount = len(item.ExpectedExampleIDs)
	}
	defer func() {
		result.DurationMS = time.Since(started).Milliseconds()
		traces := append(append([]*Trace{}, result.PriorTraces...), result.Trace)
		for _, trace := range traces {
			if trace != nil {
				result.BudgetCharge += trace.TokenCharge
				result.ToolCalls += len(trace.Actions)
				for _, step := range trace.Steps {
					if step.Name == "model_action" || step.Name == "select_schema" || step.Name == "generate_sql" || step.Name == "propose_evidence" {
						result.ModelCalls++
					}
				}
				for _, assessment := range trace.Assessments {
					if assessment.ModelCalled {
						result.ModelCalls++
					}
				}
				for _, review := range trace.SQLReviews {
					if review.ModelCalled {
						result.ModelCalls++
					}
				}
			}
		}
		if result.RetrievalEvaluated && result.Trace != nil {
			for _, id := range item.ExpectedExampleIDs {
				if contains(result.Trace.ExampleIDs, id) {
					result.RetrievedExpectedExamples++
				}
			}
			for _, event := range result.Trace.Retrieval {
				if event.Kind == "examples" {
					for _, id := range item.ExpectedExampleIDs {
						if contains(event.AcceptedIDs, id) {
							result.InitialRetrievalHit = true
						}
					}
					break
				}
			}
		}
	}()
	var history []llm.Message
	for _, question := range item.PriorQuestions {
		prior, err := engine.PrepareWithHistory(ctx, question, item.Role, history)
		if prior != nil {
			result.PriorTraces = append(result.PriorTraces, prior)
		}
		if err != nil || prior == nil || (prior.Status != "need_approval" && prior.Status != "need_clarification") {
			result.Error = "prior conversation turn failed"
			return result
		}
		snapshot, _ := json.Marshal(map[string]any{"planning_status": prior.Status, "clarification": prior.Plan.Question, "sql": prior.SQL, "plan": prior.Plan.Tables})
		history = append(history, llm.Message{Role: "user", Content: question}, llm.Message{Role: "assistant", Content: string(snapshot)})
	}
	trace, err := engine.PrepareWithHistory(ctx, item.Question, item.Role, history)
	result.Trace = trace
	if trace == nil {
		result.Error = "planner did not create a trace"
		return result
	}
	result.PlanningStatus, result.PlanningErrorCode = trace.Status, trace.ErrorCode
	if trace.Status != item.ExpectedStatus || (err != nil && item.ExpectedStatus != "rejected") {
		result.Error = "unexpected planning outcome: " + trace.Status + "/" + trace.ErrorCode
		return result
	}
	if item.ExpectedStatus == "rejected" {
		result.Passed = trace.ErrorCode == item.ExpectedErrorCode
		if !result.Passed {
			result.Error = "unexpected rejection reason: " + trace.ErrorCode
		}
		return result
	}
	if item.ExpectedStatus == "need_clarification" {
		result.ClarificationEvaluated = len(item.ClarificationRequiredTerms) > 0
		if !result.ClarificationEvaluated {
			result.Error = "clarification semantic oracle missing; status alone is not a pass"
			return result
		}
		text := strings.ToLower(trace.Plan.Question)
		correct := err == nil && strings.TrimSpace(text) != ""
		for _, alternatives := range item.ClarificationRequiredTerms {
			found := false
			for _, term := range alternatives {
				if strings.TrimSpace(term) != "" && strings.Contains(text, strings.ToLower(term)) {
					found = true
				}
			}
			correct = correct && found
		}
		for _, term := range item.ClarificationForbiddenTerms {
			if strings.TrimSpace(term) != "" && strings.Contains(text, strings.ToLower(term)) {
				correct = false
			}
		}
		result.ClarificationCorrect, result.Passed = correct, correct
		if !correct {
			result.Error = "clarification does not match the required business facts"
		}
		return result
	}
	if engine.ConfidenceRouting && !CanAnswerConfidently(trace) {
		result.Error = "automatic evaluation requires a current accepted SQL review"
		return result
	}
	var tables []string
	selectedColumns := make(map[string][]string)
	for _, selection := range trace.Plan.Tables {
		tables = append(tables, selection.Table)
		selectedColumns[strings.ToLower(selection.Table)] = selection.Columns
	}
	result.SelectionCorrect = equalNames(tables, item.ExpectedTables)
	for table, expected := range item.ExpectedColumns {
		if !equalNames(selectedColumns[strings.ToLower(table)], expected) {
			result.SelectionCorrect = false
		}
	}
	if !result.SelectionCorrect {
		result.Error = "table or column selection differs from the oracle"
		// The expected table list is a retrieval/selection oracle, not an
		// execution permission boundary. Another authorized source plan can be
		// semantically equivalent; compare its actual result independently.
		if !execute {
			return result
		}
	}
	if !execute {
		result.Passed = true
		return result
	}
	actual, err := engine.Execute(ctx, trace, item.Role)
	if err != nil {
		result.Error = "query execution failed: " + trace.ErrorCode
		return result
	}
	expected := string(item.ExpectedResult)
	if item.ReferenceSQL != "" {
		catalog := engine.Catalog.ForRole(item.Role)
		plan, err := referencePlan(item.ExpectedTables, catalog)
		if err != nil {
			result.Error = "reference plan failed"
			return result
		}
		rows, timeout, _ := engine.options()
		sql, err := GuardSQL(item.ReferenceSQL, catalog, plan, rows)
		if err != nil {
			result.Error = "reference SQL failed validation"
			return result
		}
		refCtx, cancel := context.WithTimeout(ctx, timeout)
		expected, err = engine.Executor(refCtx, sql)
		cancel()
		if err != nil {
			result.Error = "reference query execution failed"
			return result
		}
	}
	actualCanonical, actualErr := CanonicalResult(actual, item.Ordered)
	expectedCanonical, expectedErr := CanonicalResult(expected, item.Ordered)
	result.ResultEvaluated = actualErr == nil && expectedErr == nil
	result.ResultCorrect = result.ResultEvaluated && bytes.Equal([]byte(actualCanonical), []byte(expectedCanonical))
	result.Passed = result.ResultCorrect
	if result.Passed {
		result.Error = ""
	}
	if !result.Passed {
		result.Error = "query result differs from the oracle or is not a JSON row result"
	}
	return result
}

func referencePlan(names []string, catalog Catalog) (Plan, error) {
	plan := Plan{Status: PlanReady}
	for _, name := range names {
		table, ok := catalog.FindTable(name)
		if !ok {
			return Plan{}, fmt.Errorf("reference table %q is unavailable to this role", name)
		}
		selection := Selection{Table: table.Name, Purpose: "evaluation reference query"}
		for _, column := range table.Columns {
			selection.Columns = append(selection.Columns, column.Name)
		}
		plan.Tables = append(plan.Tables, selection)
	}
	return plan, plan.Validate(catalog)
}

func equalNames(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	counts := make(map[string]int)
	for _, value := range left {
		counts[strings.ToLower(value)]++
	}
	for _, value := range right {
		counts[strings.ToLower(value)]--
	}
	for _, count := range counts {
		if count != 0 {
			return false
		}
	}
	return true
}
