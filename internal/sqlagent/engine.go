package sqlagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sql-agent/internal/llm"
	"sql-agent/internal/telemetry"
	"strings"
	"time"
)

const PromptVersion = "sql-agent-v14"

type GenerateFunc func(ctx context.Context, system, input string) (string, error)
type ExecuteFunc func(ctx context.Context, sql string) (string, error)

type Engine struct {
	Hybrid                           HybridSearch
	RetrievalOwner, RetrievalVersion string
	ExampleCandidates                func() ([]Example, error)
	SourceRouting                    *SourceRouting
	ConfidenceRouting                bool
	Catalog                          Catalog
	Generate                         GenerateFunc
	Chat                             llm.ChatFunc
	Judge                            llm.ChatFunc
	ReviewSQL                        llm.ChatFunc
	ProposeEvidence                  llm.ChatFunc
	JudgeModelVersion                string
	JudgeTimeout                     time.Duration
	Knowledge                        Knowledge
	SearchExamples                   ExampleSearch
	Loop                             LoopLimits
	DataSourceID                     string
	PolicyVersion                    string
	Inspect                          InspectFunc
	Executor                         ExecuteFunc
	Recorder                         Recorder
	MaxRows                          int
	QueryTimeout                     time.Duration
	ModelVersion                     string
	Location                         *time.Location
	Now                              func() time.Time
}

type roleContextKey struct{}

// WithRole must only be called by the authenticated server boundary, never using
// a role supplied in the user's JSON, question, or model response.
func WithRole(ctx context.Context, role string) context.Context {
	return context.WithValue(ctx, roleContextKey{}, role)
}

func RoleFromContext(ctx context.Context) string {
	role, _ := ctx.Value(roleContextKey{}).(string)
	return role
}

func IsApproval(text string) bool {
	switch strings.ToUpper(strings.TrimSpace(text)) {
	case "YES", "执行", "批准执行":
		return true
	default:
		return false
	}
}

func (e Engine) options() (int, time.Duration, *time.Location) {
	rows, timeout, location := e.MaxRows, e.QueryTimeout, e.Location
	if rows == 0 {
		rows = 200
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if location == nil {
		location = time.UTC
	}
	return rows, timeout, location
}

func (e Engine) configHash() string {
	rows, timeout, location := e.options()
	var judgeConfig any
	if e.Judge != nil && e.Chat != nil {
		judgeConfig = []any{e.JudgeModelVersion, e.judgeTimeout().String()}
	}
	data, _ := json.Marshal([]any{PromptVersion, e.ModelVersion, rows, timeout.String(), location.String(), e.DataSourceID, e.PolicyVersion, e.Loop.normalized(), e.Knowledge, e.Judge != nil && e.Chat != nil, JudgeVersion, judgeConfig, e.ConfidenceRouting, ConfidenceVersion, e.RetrievalVersion, e.ProposeEvidence != nil, evidencePlanVersion, e.ReviewSQL != nil, SQLReviewVersion})
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (e Engine) save(trace *Trace) error {
	if e.Recorder != nil {
		return e.Recorder.Save(trace)
	}
	return nil
}

func (e Engine) Prepare(ctx context.Context, question, role string) (trace *Trace, err error) {
	return e.PrepareWithHistory(ctx, question, role, nil)
}

// ContextScope binds conversation memory to the current data and authorization policy.
func (e Engine) ContextScope(role string) string {
	parts := []string{e.DataSourceID, e.PolicyVersion, e.Catalog.Fingerprint(), role}
	if len(e.Knowledge.Entries) > 0 {
		knowledge, _ := json.Marshal(e.Knowledge)
		hash := sha256.Sum256(knowledge)
		parts = append(parts, hex.EncodeToString(hash[:]))
	}
	data, _ := json.Marshal(parts)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (e Engine) PrepareWithHistory(ctx context.Context, question, role string, history []llm.Message) (trace *Trace, err error) {
	ctx, span := telemetry.Start(ctx, "sql_agent.prepare", "chain", map[string]any{"question_hash": telemetry.Hash(question), "history_messages": len(history), "catalog_version": e.Catalog.Version})
	defer func() {
		out := map[string]any{}
		if trace != nil {
			out["query_id"] = trace.ID
			out["status"] = trace.Status
			out["error_code"] = trace.ErrorCode
			out["token_charge"] = trace.TokenCharge
			out["memory_hits"] = trace.ExampleCount
			if trace.Confidence != nil {
				out["score"] = trace.Confidence.Score
				out["retried"] = trace.Confidence.Retried
			}
		}
		span.End(out, err)
	}()
	if err := e.Catalog.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(question) == "" || len([]rune(question)) > 16000 {
		return nil, errors.New("question is empty or too long")
	}
	id, err := newTraceID()
	if err != nil {
		return nil, err
	}
	configuredRows, configuredTimeout, configuredLocation := e.options()
	trace = &Trace{ID: id, StartedAt: time.Now().UTC(), Question: question, Role: role,
		MonitoringTraceID: telemetry.TraceID(ctx),
		SourceRouting:     e.SourceRouting,
		ConfidenceRouting: e.ConfidenceRouting,
		ContextScope:      e.ContextScope(role),
		CatalogHash:       e.Catalog.Fingerprint(), ConfigHash: e.configHash(),
		CatalogVersion: e.Catalog.Version, MaxRows: configuredRows, QueryTimeoutMS: configuredTimeout.Milliseconds(), Timezone: configuredLocation.String(),
		PromptVersion: PromptVersion, ModelVersion: e.ModelVersion, Status: "planning"}
	if e.SourceRouting != nil {
		trace.TokenCharge = e.SourceRouting.TokenCharge
	}
	if e.Judge != nil && e.Chat != nil {
		trace.JudgeModelVersion = e.JudgeModelVersion
	}
	defer func() {
		if saveErr := e.save(trace); saveErr != nil {
			err = errors.Join(err, fmt.Errorf("save SQL trace: %w", saveErr))
		}
	}()
	fail := func(code string, cause error) (*Trace, error) {
		trace.Status, trace.ErrorCode = "rejected", code
		return trace, cause
	}
	catalog := e.Catalog.ForRole(role)
	Emit(ctx, Event{Stage: "context", Status: "started"})
	if len(catalog.Tables) == 0 {
		return fail("no_authorized_schema", errors.New("current role has no authorized SQL schema"))
	}
	if unverifiableFutureRequest(question) {
		trace.Status = "need_clarification"
		trace.Plan = Plan{Status: PlanClarify, Question: "现有记录无法保证未来实际结果。你希望查询已记录的计划信息，还是历史实际表现？"}
		if e.ConfidenceRouting {
			setEvidenceDecision(trace, "needs_clarification", "事实查询不提供对未来实际事件的确定性保证。", false)
		}
		return trace, nil
	}
	if e.ConfidenceRouting && (e.Judge == nil || e.Chat == nil) {
		markConfidenceSelection(trace, ConfidenceDecision{State: "unavailable", Reason: "评测模型尚未就绪，请先确认相关库表。"})
		return trace, nil
	}
	if e.Generate == nil && e.Chat == nil {
		return fail("model_unavailable", errors.New("SQL planning model is not configured"))
	}
	_, _, location := e.options()
	now := time.Now()
	if e.Now != nil {
		now = e.Now()
	}
	promptCatalog := catalog
	if e.SourceRouting != nil && len(e.SourceRouting.Tables) > 0 {
		promptCatalog = Catalog{Version: catalog.Version, Rules: catalog.Rules}
		for _, name := range e.SourceRouting.Tables {
			if table, ok := catalog.FindTable(name); ok {
				promptCatalog.Tables = append(promptCatalog.Tables, table)
			} else {
				return fail("routing_schema_stale", errors.New("routed schema is no longer authorized"))
			}
		}
	}
	input := map[string]any{"question": question, "catalog": promptCatalog, "current_time": now.In(location).Format(time.RFC3339), "timezone": location.String(), "authorized_table_count": len(catalog.Tables)}
	if e.ConfidenceRouting {
		input["query_defaults"] = []string{
			"用户未指定条数时，‘最近/最新’的单项明细查询默认返回时间倒序的最新一条；用户明确要求多条但未指定数量时使用受控行数上限。用户明确的时间和条数优先。",
			"最近按真实业务事件时间排序，例如订单按下单时间；不自行添加日期过滤。同一时间可按真实主键倒序稳定排序。已有 Schema 和默认口径足够时，不要求用户指定数据库、表、字段或时间范围。",
		}
	}
	if e.Chat != nil {
		if e.Hybrid != nil {
			tables := e.searchSchema(ctx, trace, catalog, question, 8)
			seen := map[string]bool{}
			for _, table := range promptCatalog.Tables {
				seen[table.Name] = true
			}
			if e.SourceRouting == nil || len(e.SourceRouting.Tables) == 0 {
				promptCatalog = Catalog{Version: catalog.Version, Rules: catalog.Rules}
				seen = map[string]bool{}
			}
			for _, candidate := range tables {
				// Routing already evaluated all authorized sources and selected
				// the supporting tables. Keep that focused initial evidence;
				// other authorized tables remain discoverable when gaps arise.
				if e.SourceRouting != nil && len(e.SourceRouting.Tables) > 0 {
					continue
				}
				if !seen[candidate.Name] {
					if table, ok := catalog.FindTable(candidate.Name); ok {
						promptCatalog.Tables = append(promptCatalog.Tables, table)
						seen[table.Name] = true
					}
				}
			}
			if len(promptCatalog.Tables) == 0 {
				promptCatalog = catalog
			}
			input["catalog"] = promptCatalog
		}
		// Large schemas are discovered with tools. Authorization still uses the full catalog.
		data, _ := json.Marshal(promptCatalog)
		if len(promptCatalog.Tables) > 40 || len(data) > 40000 {
			input["catalog"] = Catalog{Version: catalog.Version, Rules: catalog.Rules}
			input["schema_candidates"] = catalog.Search(question, 8)
			input["authorized_table_count"] = len(catalog.Tables)
		}
		knowledge := e.searchKnowledge(ctx, trace, catalog, question, 3)
		input["domain_knowledge"] = knowledge
		for _, item := range knowledge {
			trace.KnowledgeIDs = append(trace.KnowledgeIDs, item.ID)
		}
		if e.SearchExamples != nil {
			examples, searchErr := e.recallExamplesContext(ctx, trace, catalog, question, 2)
			if searchErr != nil {
				input["example_memory_unavailable"] = true
			} else {
				input["confirmed_examples"] = examples
			}
		}
	}
	encoded, _ := json.Marshal(input)
	if e.Chat != nil && len(encoded) > 64000 {
		input["catalog"] = Catalog{Version: catalog.Version, Rules: catalog.Rules}
		input["schema_candidates"] = catalog.Search(question, 8)
		input["authorized_table_count"] = len(catalog.Tables)
		encoded, _ = json.Marshal(input)
	}
	if (e.Chat == nil && len(catalog.Tables) > 40) || len(encoded) > 64000 {
		return fail("catalog_too_large", errors.New("small-catalog SQL mode supports at most 40 authorized tables and 64 KB of model input; partition the catalog before use"))
	}
	if e.Chat != nil {
		Emit(ctx, Event{Stage: "context", Status: "ok"})
		return e.planLoop(ctx, trace, catalog, input, history)
	}
	if len(history) > 0 {
		input["conversation"] = history
		encoded, _ = json.Marshal(input)
	}
	started := time.Now()
	text, modelErr := e.Generate(ctx, SelectionPrompt, string(encoded))
	trace.Steps = append(trace.Steps, step("select_schema", started, modelErr))
	if modelErr != nil {
		return fail("selection_model_error", modelErr)
	}
	if len(text) > 64000 {
		return fail("invalid_plan_json", errors.New("selection plan exceeds 64 KB"))
	}
	if err := DecodeJSON(text, &trace.Plan); err != nil {
		return fail("invalid_plan_json", err)
	}
	if err := trace.Plan.Validate(catalog); err != nil {
		return fail("invalid_schema_selection", err)
	}
	if trace.Plan.Status == PlanClarify {
		trace.Status = "need_clarification"
		return trace, nil
	}
	input["catalog"] = trace.Plan.SelectedCatalog(catalog)
	input["plan"] = trace.Plan
	encoded, _ = json.Marshal(input)
	started = time.Now()
	rawSQL, modelErr := e.Generate(ctx, GenerationPrompt, string(encoded))
	trace.Steps = append(trace.Steps, step("generate_sql", started, modelErr))
	if modelErr != nil {
		return fail("generation_model_error", modelErr)
	}
	rows, _, _ := e.options()
	started = time.Now()
	trace.SQL, err = GuardSQL(rawSQL, catalog, trace.Plan, rows)
	if err == nil {
		err = ValidateQuestionScope(question, trace.SQL)
	}
	trace.Steps = append(trace.Steps, step("validate_sql", started, err))
	if err != nil {
		return fail("sql_guard_rejected", err)
	}
	if e.Inspect != nil {
		if _, err = e.Inspect(ctx, trace.SQL); err != nil {
			return fail("query_cost_rejected", err)
		}
	}
	trace.Status = "need_approval"
	return trace, nil
}

// Execute is called only after the application has resumed an approved checkpoint.
// Revalidation uses the current authenticated role and reloaded catalog, preventing
// old approvals from bypassing changed schema, policy or execution limits.
func (e Engine) Execute(ctx context.Context, trace *Trace, role string) (result string, err error) {
	if trace == nil || trace.Status != "need_approval" {
		return "", errors.New("SQL has no pending approval")
	}
	ctx, span := telemetry.Start(ctx, "sql_agent.execute", "tool", map[string]any{"query_id": trace.ID, "sql_hash": telemetry.Hash(trace.SQL), "read_only": true})
	defer func() {
		span.End(map[string]any{"status": trace.Status, "error_code": trace.ErrorCode, "result_bytes": len(result)}, err)
	}()
	defer func() {
		if saveErr := e.save(trace); saveErr != nil {
			err = errors.Join(err, fmt.Errorf("save SQL trace: %w", saveErr))
		}
	}()
	fail := func(code string, cause error) (string, error) {
		trace.Status, trace.ErrorCode = "rejected", code
		return "", cause
	}
	if err := e.Catalog.Validate(); err != nil {
		return fail("catalog_invalid", err)
	}
	if trace.Role != role || role == "" || trace.CatalogHash != e.Catalog.Fingerprint() || trace.ConfigHash != e.configHash() {
		return fail("approval_stale", errors.New("role, schema, policy or configuration changed; generate and approve SQL again"))
	}
	if trace.ConfidenceRouting && !CanAnswerConfidently(trace) {
		return fail("evidence_authorization_rejected", errors.New("current evidence and SQL-bound review do not authorize automatic execution"))
	}
	rows, timeout, _ := e.options()
	started := time.Now()
	sql, guardErr := GuardSQL(trace.SQL, e.Catalog.ForRole(role), trace.Plan, rows)
	if guardErr == nil {
		guardErr = ValidateQuestionScope(trace.Question, sql)
	}
	trace.Steps = append(trace.Steps, step("revalidate_before_execute", started, guardErr))
	if guardErr != nil || sql != trace.SQL {
		return fail("execution_guard_rejected", errors.New("approved SQL no longer passes validation"))
	}
	if e.Executor == nil {
		return fail("executor_unavailable", errors.New("SQL executor is not configured"))
	}
	if e.Inspect != nil {
		if _, inspectErr := e.Inspect(ctx, trace.SQL); inspectErr != nil {
			return fail("query_cost_rejected", inspectErr)
		}
	}
	// Persist the execution intent before invoking the database. Trace persistence
	// failures must not cause an unrecorded query to be executed.
	trace.Status = "executing"
	if err := e.save(trace); err != nil {
		return fail("trace_unavailable", err)
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started = time.Now()
	Emit(ctx, Event{Stage: "execution", Status: "started", Tool: "execute_sql"})
	result, err = e.Executor(execCtx, sql)
	trace.Steps = append(trace.Steps, step("execute_sql", started, err))
	Emit(ctx, Event{Stage: "execution", Status: trace.Steps[len(trace.Steps)-1].Status, Tool: "execute_sql", DurationMS: time.Since(started).Milliseconds()})
	if err != nil {
		trace.Status, trace.ErrorCode = "execution_error", "database_error"
		return "", err
	}
	if _, err := CanonicalResult(result, false); err != nil {
		trace.Status, trace.ErrorCode = "execution_error", "invalid_database_result"
		return "", err
	}
	result, _ = ExtractResult(result)
	hash := sha256.Sum256([]byte(result))
	trace.ResultHash = hex.EncodeToString(hash[:])
	trace.Status = "executed"
	return result, nil
}

func step(name string, started time.Time, err error) Step {
	status := "ok"
	if err != nil {
		status = "error"
	}
	return Step{Name: name, Status: status, DurationMS: time.Since(started).Milliseconds()}
}
