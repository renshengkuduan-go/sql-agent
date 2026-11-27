package service

import (
	"context"
	"encoding/json"
	"errors"
	"sql-agent/internal/identity"
	"sql-agent/internal/llm"
	"sql-agent/internal/sqlagent"
	"strings"
	"time"
)

type EngineFactory func(context.Context) (sqlagent.Engine, error)
type AnswerFunc func(context.Context, string, string, string) (string, error)
type AnalyzeFunc func(context.Context, *sqlagent.Trace, string) (sqlagent.Analysis, error)
type Service struct {
	Store    *Store
	Engine   EngineFactory
	Metadata EngineFactory
	Router   EngineFactory
	// InitialHistory is trusted business dialogue carried into a new source session.
	InitialHistory []llm.Message
	Answer         AnswerFunc
	Analyze        AnalyzeFunc
	Recorder       sqlagent.Recorder
	TTL            time.Duration
	Now            func() time.Time
}
type Execution struct {
	Record             Record
	Data               json.RawMessage
	Answer             string
	SummaryUnavailable bool
	Analysis           sqlagent.Analysis
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) Prepare(ctx context.Context, principal identity.Principal, question string) (Record, error) {
	return s.PrepareInSession(ctx, principal, "", question)
}

func (s *Service) PrepareInSession(ctx context.Context, principal identity.Principal, sessionID, question string) (record Record, err error) {
	question = strings.TrimSpace(question)
	if question == "" || len([]rune(question)) > 16000 {
		return Record{}, errors.New("question is empty or too long")
	}
	engine, err := s.Engine(ctx)
	if err != nil {
		return Record{}, errors.New("SQL configuration unavailable")
	}
	scope := engine.ContextScope(principal.Role)
	engine.RetrievalOwner = principal.Subject
	engine.ExampleCandidates = func() ([]sqlagent.Example, error) { return s.Store.ExampleCandidates(principal, scope) }
	engine.SearchExamples = func(query string, limit int) ([]sqlagent.Example, error) {
		return s.Store.SearchExamples(principal, scope, query, limit)
	}
	session, err := s.Store.claimSessionWithHistory(sessionID, principal, engine.ContextScope(principal.Role), s.now(), s.InitialHistory)
	if err != nil {
		return Record{}, err
	}
	defer func() {
		if memoryErr := s.Store.FinishSession(session, question, record, s.now()); memoryErr != nil {
			// A review whose conversation commit failed is never left executable.
			if record.Trace != nil {
				_, _ = s.Store.Change(record.Trace.ID, principal.Subject, func(saved *Record) error {
					saved.Status = "rejected"
					saved.Trace.Status = "rejected"
					saved.Trace.ErrorCode = "memory_unavailable"
					return nil
				})
			}
			record = Record{}
			err = errors.New("conversation state unavailable")
			return
		}
		if record.Trace != nil {
			_, commitErr := s.Store.Change(record.Trace.ID, principal.Subject, func(saved *Record) error {
				if saved.Status != "committing" {
					return ErrConflict
				}
				saved.Status = record.Status
				return nil
			})
			if commitErr != nil {
				record = Record{}
				err = errors.New("query state commit failed")
			}
		}
	}()
	history := append([]llm.Message(nil), session.Messages...)
	if session.LastQueryID != "" {
		if previous, readErr := s.Get(principal, session.LastQueryID); readErr == nil {
			history = append(history, llm.Message{Role: "assistant", Content: "上一任务当前状态：" + previous.Status + "。当前对话上下文未加载上次结果行，不得假定记住其中数值。"})
		}
	}
	trace, prepareErr := engine.PrepareWithHistory(ctx, question, principal.Role, history)
	if trace == nil {
		return Record{}, errors.New("SQL preparation failed")
	}
	if prepareErr != nil && trace.Status != "rejected" {
		trace.Status = "rejected"
		trace.ErrorCode = "trace_unavailable"
	}
	ttl := s.TTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	record = Record{Owner: principal.Subject, Status: trace.Status, ExpiresAt: s.now().Add(ttl), Trace: trace, SessionID: session.ID}
	pending := record
	pending.Status = "committing"
	if err := s.Store.Create(pending); err != nil {
		return Record{}, errors.New("review state unavailable")
	}
	return record, nil
}

func (s *Service) Session(ctx context.Context, p identity.Principal, id string) (Session, error) {
	engine, err := s.metadataEngine(ctx)
	if err != nil {
		return Session{}, err
	}
	return s.Store.ReadSession(id, p, engine.ContextScope(p.Role), s.now())
}

func (s *Service) metadataEngine(ctx context.Context) (sqlagent.Engine, error) {
	if s.Metadata != nil {
		return s.Metadata(ctx)
	}
	return s.Engine(ctx)
}

func (s *Service) Get(principal identity.Principal, id string) (Record, error) {
	record, err := s.Store.Get(id, principal.Subject)
	if err != nil {
		return Record{}, err
	}
	if record.Trace.Role != principal.Role {
		return Record{}, ErrNotFound
	}
	if !s.now().Before(record.ExpiresAt) && (record.Status == "need_approval" || record.Status == "need_clarification") {
		record.Status = "expired"
	}
	return record, nil
}

func (s *Service) claim(principal identity.Principal, id, operation string) (Record, error) {
	return s.Store.Change(id, principal.Subject, func(record *Record) error {
		if record.Trace.Role != principal.Role {
			return ErrConflict
		}
		if operation == "executing" && record.Status != "need_approval" {
			return ErrConflict
		}
		if operation == "refining" && record.Status != "need_approval" && record.Status != "need_clarification" && record.Status != "rejected" && record.Status != "execution_error" {
			return ErrConflict
		}
		if !s.now().Before(record.ExpiresAt) {
			record.Status = "expired"
			return ErrExpired
		}
		record.Status = operation
		return nil
	})
}

func (s *Service) Approve(ctx context.Context, principal identity.Principal, id, decision string) (Execution, error) {
	if !sqlagent.IsApproval(decision) {
		return Execution{}, errors.New("exact SQL approval is required")
	}
	return s.executeAuthorized(ctx, principal, id, false)
}

// AnswerConfidently is retained for API compatibility. Stored rule evidence and
// the SQL-bound review are revalidated before execution is atomically claimed.
func (s *Service) AnswerConfidently(ctx context.Context, principal identity.Principal, id string) (Execution, error) {
	record, err := s.Get(principal, id)
	if err != nil {
		return Execution{}, err
	}
	if !sqlagent.CanAnswerConfidently(record.Trace) {
		return Execution{}, ErrConflict
	}
	return s.executeAuthorized(ctx, principal, id, true)
}

func (s *Service) executeAuthorized(ctx context.Context, principal identity.Principal, id string, automatic bool) (Execution, error) {
	record, err := s.claim(principal, id, "executing")
	if err != nil {
		return Execution{}, err
	}
	engine, err := s.Engine(ctx)
	if automatic && !sqlagent.CanAnswerConfidently(record.Trace) {
		err = ErrConflict
	}
	if err != nil {
		record.Trace.Status = "rejected"
		record.Trace.ErrorCode = "configuration_unavailable"
	} else {
		stepName := "human_approval"
		if automatic {
			stepName = "confidence_authorization"
		}
		record.Trace.Steps = append(record.Trace.Steps, sqlagent.Step{Name: stepName, Status: "ok"})
	}
	var result string
	if err == nil {
		result, err = engine.Execute(ctx, record.Trace, principal.Role)
	}
	finished, saveErr := s.Store.Change(id, principal.Subject, func(current *Record) error {
		if current.Status != "executing" {
			return ErrConflict
		}
		current.Trace = record.Trace
		current.Status = record.Trace.Status
		return nil
	})
	if saveErr != nil {
		return Execution{}, errors.New("execution outcome could not be persisted; do not reuse this approval")
	}
	if err != nil {
		return Execution{Record: finished}, errors.New("approved SQL did not execute successfully")
	}
	execution := Execution{Record: finished, Data: json.RawMessage(result), Answer: "查询已完成，请查看数据库结果。"}
	execution.Analysis, _ = sqlagent.ProfileResult(record.Trace.SQL, result)
	if s.Analyze != nil {
		analysis, analyzeErr := s.Analyze(ctx, record.Trace, result)
		if analyzeErr == nil {
			execution.Analysis = analysis
			execution.Answer = analysis.Answer
		} else {
			execution.SummaryUnavailable = true
			execution.Answer = execution.Analysis.Answer
		}
		record.Trace.Actions = append(record.Trace.Actions, analysis.Actions...)
		record.Trace.TokenCharge += analysis.TokenCharge
		status := "ok"
		if analyzeErr != nil {
			status = "error"
		}
		record.Trace.Steps = append(record.Trace.Steps, sqlagent.Step{Name: "analyze_result", Status: status})
		updated, saveErr := s.Store.Change(id, principal.Subject, func(current *Record) error {
			if current.Status != "executed" {
				return ErrConflict
			}
			current.Trace = record.Trace
			return nil
		})
		if saveErr == nil {
			execution.Record = updated
			if s.Recorder != nil {
				saveErr = s.Recorder.Save(updated.Trace)
			}
		}
		if saveErr != nil {
			execution.Analysis.Warnings = append(execution.Analysis.Warnings, "SQL 已执行，结果分析轨迹未能完整保存。")
		}
	} else if s.Answer != nil {
		answer, answerErr := s.Answer(ctx, record.Trace.Question, record.Trace.SQL, result)
		if answerErr == nil && strings.TrimSpace(answer) != "" {
			execution.Answer = answer
		} else {
			execution.SummaryUnavailable = true
		}
	} else {
		execution.Answer = execution.Analysis.Answer
	}
	return execution, nil
}

func (s *Service) Reject(principal identity.Principal, id string) (Record, error) {
	record, err := s.Store.Change(id, principal.Subject, func(record *Record) error {
		if record.Trace.Role != principal.Role {
			return ErrNotFound
		}
		if record.Status != "need_approval" && record.Status != "need_clarification" {
			return ErrConflict
		}
		if !s.now().Before(record.ExpiresAt) {
			record.Status = "expired"
			return ErrExpired
		}
		record.Status = "rejected"
		record.Trace.Status = "rejected"
		record.Trace.ErrorCode = "user_rejected"
		record.Trace.Steps = append(record.Trace.Steps, sqlagent.Step{Name: "human_rejection", Status: "ok"})
		return nil
	})
	if err == nil && s.Recorder != nil {
		err = s.Recorder.Save(record.Trace)
	}
	return record, err
}

func (s *Service) Refine(ctx context.Context, principal identity.Principal, id, supplement string) (Record, error) {
	supplement = strings.TrimSpace(supplement)
	if supplement == "" || len([]rune(supplement)) > 8000 {
		return Record{}, errors.New("supplement is empty or too long")
	}
	previous, err := s.Store.Get(id, principal.Subject)
	if err != nil {
		return Record{}, err
	}
	question := supplement
	if previous.SessionID == "" {
		question = previous.Trace.Question + "\n助手澄清：" + previous.Trace.Plan.Question + "\n用户补充：" + supplement
	}
	if len([]rune(question)) > 16000 {
		return Record{}, errors.New("combined question is too long")
	}
	if _, err := s.claim(principal, id, "refining"); err != nil {
		return Record{}, err
	}
	record, prepareErr := s.PrepareInSession(ctx, principal, previous.SessionID, question)
	_, saveErr := s.Store.Change(id, principal.Subject, func(current *Record) error {
		if current.Status != "refining" {
			return ErrConflict
		}
		if prepareErr != nil {
			current.Status = "refinement_failed"
		} else {
			current.Status = "superseded"
		}
		if record.Trace != nil {
			current.NextQueryID = record.Trace.ID
		}
		return nil
	})
	if saveErr != nil {
		return Record{}, saveErr
	}
	return record, prepareErr
}
