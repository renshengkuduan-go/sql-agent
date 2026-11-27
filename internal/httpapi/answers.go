package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sql-agent/internal/identity"
	"sql-agent/internal/llm"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"strings"
	"time"
)

var technicalSelection = regexp.MustCompile(`(?i)(选择|指定|确认|提供|哪[个些张]).{0,12}(数据库|库表|数据表|表名|字段|连接|SQL)|选择.{0,4}表`)

func businessClarification(text string) string {
	return sqlagent.BusinessClarification("", text)
}

// Only business dialogue crosses source boundaries, never old SQL or result rows.
func routingHistory(messages []llm.Message) []llm.Message {
	var history []llm.Message
	for _, message := range messages {
		if message.Role == "user" {
			history = append(history, llm.Message{Role: "user", Content: message.Content})
		} else if message.Role == "assistant" {
			var snapshot struct {
				Clarification string `json:"clarification"`
			}
			if err := json.Unmarshal([]byte(message.Content), &snapshot); err == nil && strings.TrimSpace(snapshot.Clarification) != "" {
				history = append(history, llm.Message{Role: "assistant", Content: snapshot.Clarification})
			} else if err != nil && strings.TrimSpace(message.Content) != "" {
				// Source sessions may have inherited already sanitized business dialogue.
				history = append(history, llm.Message{Role: "assistant", Content: sqlagent.BusinessClarification("", message.Content)})
			}
		}
	}
	return history
}

func (a *API) sourceScope(r *http.Request, p identity.Principal, id string) (*API, func(), error) {
	request := r.Clone(r.Context())
	request.Header = r.Header.Clone()
	request.Header.Set("X-Data-Source", id)
	return a.scope(request, p)
}

func (a *API) answer(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	actor, err := a.resolveIdentity(r)
	if err != nil {
		handleError(w, err, "")
		return
	}
	if !actor.AgentAccess {
		apiError(w, 403, "agent_forbidden", "此账号尚未获得查询使用权限。", "")
		return
	}
	var input struct {
		Question  string `json:"question"`
		SessionID string `json:"session_id,omitempty"`
		Refresh   bool   `json:"refresh,omitempty"`
	}
	if !decode(w, r, &input) {
		return
	}
	input.Question = strings.TrimSpace(input.Question)
	if input.Question == "" || len([]rune(input.Question)) > 16000 || input.SessionID != "" && len(input.SessionID) != 32 {
		apiError(w, 400, "invalid_question", "请检查问题及会话编号。", "")
		return
	}
	respond(w, r, http.StatusOK, func(ctx context.Context) (response, error) {
		fallback := func(status, message string) response {
			return response{Status: status, Question: input.Question, Answer: message, ConfidenceRoute: true}
		}
		request := r.WithContext(ctx)
		catalogs, warnings := a.authorizedCatalogs(request, p)
		if sqlagent.CatalogOverview(input.Question) {
			related := a.discoverResult(request, p, input.Question)
			return response{Status: "catalog", Question: input.Question, Answer: related.Message, ConfidenceRoute: true, Related: &related}, nil
		}
		if len(catalogs) == 0 {
			if len(warnings) > 0 {
				return fallback("unavailable", "数据目录暂时无法完整读取，请稍后重试。"), nil
			}
			return fallback("no_match", "当前没有可查询的授权数据。请先添加数据库连接或联系管理员开通访问权限。"), nil
		}
		if len(warnings) > 0 {
			return fallback("unavailable", "部分数据目录暂时无法读取，尚不能完成全部数据源检索，请稍后重试。"), nil
		}
		// This header identifies prior conversation state, never the search scope.
		previousSource := r.Header.Get("X-Data-Source")
		if previousSource == "" {
			previousSource = "default"
		}
		var history []llm.Message
		var pending *service.Session
		finishPending := func(record service.Record) error {
			if pending == nil {
				return nil
			}
			err := a.RoutingStore.FinishSession(*pending, input.Question, record, time.Now())
			pending = nil
			return err
		}
		defer func() { _ = finishPending(service.Record{}) }()
		if input.SessionID != "" && a.RoutingStore != nil {
			session, readErr := a.RoutingStore.ReadSession(input.SessionID, p, service.RoutingScope, time.Now())
			if readErr == nil && !session.Resolved {
				session, claimErr := a.RoutingStore.ClaimSession(input.SessionID, p, service.RoutingScope, time.Now())
				if claimErr != nil {
					return response{}, claimErr
				}
				pending = &session
				history = routingHistory(session.Messages)
			} else if readErr != nil && !errors.Is(readErr, service.ErrNotFound) {
				return response{}, readErr
			}
		}
		if input.SessionID != "" && pending == nil {
			previous, closePrevious, err := a.sourceScope(request, p, previousSource)
			if err != nil {
				return response{}, err
			}
			if previous.Service == nil || previous.Service.Engine == nil {
				closePrevious()
				return response{}, &publicError{Status: 404, Code: "not_found", Message: "会话不存在或已失效。"}
			}
			session, sessionErr := previous.Service.Session(ctx, p, input.SessionID)
			closePrevious()
			if sessionErr != nil {
				return response{}, sessionErr
			}
			history = routingHistory(session.Messages)
		}
		memoryScope, _ := a.answerMemoryScope(request, p, catalogs)
		memoryKey := service.ResultMemoryKey(input.Question, history)
		if memoryScope != "" {
			sqlagent.Emit(ctx, sqlagent.Event{Stage: "result_memory", Status: "started"})
			memory, memoryErr := a.RoutingStore.ReadResultMemory(p, memoryScope, memoryKey, time.Now())
			if memoryErr == nil && input.Refresh {
				_ = a.RoutingStore.ForgetResultMemory(p, memoryScope, memory.QueryID)
			}
			if memoryErr == nil && !input.Refresh {
				cached, closeCached, scopeErr := a.sourceScope(request, p, memory.SourceID)
				if scopeErr == nil {
					cachedSession := input.SessionID
					if memory.SourceID != previousSource || pending != nil {
						cachedSession = ""
					}
					if cached.Service != nil {
						record, replayErr := cached.Service.ReplayResult(ctx, p, cachedSession, input.Question, memory.QueryID, history)
						if replayErr == nil {
							if err := finishPending(service.Record{Status: "routing_resolved"}); err != nil {
								closeCached()
								return response{}, err
							}
							result := view(record)
							result.Status, result.Question, result.SourceID = "answered", input.Question, memory.SourceID
							result.Data, result.Answer, result.Analysis = browserSafeResult(memory.Data), memory.Answer, memory.Analysis
							result.Memory = memoryInfo(memory, true)
							a.saveAnswerMemory(request, p, memoryScope, memoryKey, cached.Service, result, memory)
							closeCached()
							sqlagent.Emit(ctx, sqlagent.Event{Stage: "result_memory", Status: "ok"})
							return result, nil
						}
						if errors.Is(replayErr, service.ErrConflict) {
							closeCached()
							return response{}, replayErr
						}
					}
					closeCached()
				}
			}
			sqlagent.Emit(ctx, sqlagent.Event{Stage: "result_memory", Status: "ok"})
		}
		if !a.ModelConfigured {
			return fallback("unavailable", "回答服务暂不可用，请稍后重试。"), nil
		}
		sources := make([]sqlagent.RoutingSource, 0, len(catalogs))
		for _, source := range catalogs {
			sources = append(sources, sqlagent.RoutingSource{ID: source.ID, Name: source.Name, Database: source.Database, Catalog: source.Catalog})
		}
		routing := sqlagent.SourceRouting{Decision: "route", SourceID: sources[0].ID, Question: input.Question}
		if len(sources) > 1 || pending != nil {
			found := false
			for _, candidate := range sources {
				scope, closeCandidate, err := a.sourceScope(request, p, candidate.ID)
				if err != nil {
					continue
				}
				var router sqlagent.Engine
				if scope.Service != nil && scope.Service.Engine != nil {
					factory := scope.Service.Router
					if factory == nil {
						factory = scope.Service.Engine
					}
					router, err = factory(ctx)
				}
				if err == nil && router.Judge != nil {
					routing, err = router.RouteSources(sqlagent.WithRole(ctx, p.Role), input.Question, history, sources)
					closeCandidate()
					if err != nil {
						return fallback("unavailable", "暂时无法完成数据检索，请稍后重试。"), nil
					}
					found = true
					break
				}
				closeCandidate()
			}
			if !found {
				return fallback("unavailable", "回答服务暂不可用，请稍后重试。"), nil
			}
		}
		if routing.Decision == "no_match" {
			return fallback("no_match", "已检索当前可访问的数据目录，暂未找到能支持这个问题的信息。请补充业务描述；这不代表业务数据为零。"), nil
		}
		if routing.Decision == "clarify" {
			if a.RoutingStore == nil {
				return fallback("unavailable", "对话服务暂不可用，请稍后重试。"), nil
			}
			if pending == nil {
				session, err := a.RoutingStore.ClaimSession("", p, service.RoutingScope, time.Now())
				if err != nil {
					return response{}, err
				}
				pending = &session
			}
			result := fallback("need_clarification", sqlagent.BusinessClarification(input.Question, routing.Clarification))
			result.SessionID, result.SourceID = pending.ID, "default"
			if err := finishPending(service.Record{Trace: &sqlagent.Trace{ConfidenceRouting: true, Plan: sqlagent.Plan{Question: result.Answer}}}); err != nil {
				return response{}, err
			}
			return result, nil
		}
		scoped, close, err := a.sourceScope(request, p, routing.SourceID)
		if err != nil {
			return fallback("unavailable", "相关数据源暂时不可用，请稍后重试。"), nil
		}
		defer close()
		if scoped.Service == nil || scoped.Service.Engine == nil {
			return fallback("unavailable", "回答服务暂不可用，请稍后重试。"), nil
		}
		svc := *scoped.Service
		factory := svc.Engine
		svc.Engine = func(ctx context.Context) (sqlagent.Engine, error) {
			engine, err := factory(ctx)
			engine.ConfidenceRouting = true
			engine.SourceRouting = &routing
			return engine, err
		}
		sessionID := input.SessionID
		if routing.SourceID != previousSource || pending != nil {
			sessionID = ""
		}
		question := input.Question
		if sessionID == "" && len(history) > 0 {
			// Preserve the original user requirements, independently of a router rewrite.
			svc.InitialHistory = history
		}
		record, prepareErr := svc.PrepareInSession(ctx, p, sessionID, question)
		if prepareErr != nil || record.Trace == nil {
			return fallback("unavailable", "本次未能完成回答，请稍后重试。"), nil
		}
		if err := finishPending(service.Record{Status: "routing_resolved"}); err != nil {
			return response{}, err
		}
		if record.Status != "need_approval" || !sqlagent.CanAnswerConfidently(record.Trace) {
			message := record.Trace.Plan.Question
			if len(record.Trace.Assessments) > 0 && message == "" {
				last := record.Trace.Assessments[len(record.Trace.Assessments)-1]
				message = last.Clarification
				if message == "" && len(last.MissingFacts) > 0 {
					message = "为准确回答，请补充：" + strings.Join(last.MissingFacts, "；")
				}
			}
			result := fallback("need_clarification", sqlagent.BusinessClarification(input.Question, message))
			if record.Trace.ErrorCode != "" || record.Trace.EvidenceDecision == nil || record.Trace.EvidenceDecision.State == "unavailable" {
				result.Status = "unavailable"
				result.Answer = "本次未能完成回答，请稍后重试。"
			}
			result.QueryID, result.SessionID, result.SourceID = record.Trace.ID, record.SessionID, routing.SourceID
			return result, nil
		}
		execution, executeErr := svc.AnswerConfidently(ctx, p, record.Trace.ID)
		if executeErr != nil {
			result := fallback("unavailable", "查询未能完成，请稍后重试。")
			result.QueryID, result.SessionID, result.SourceID = record.Trace.ID, record.SessionID, routing.SourceID
			return result, nil
		}
		result := view(execution.Record)
		result.Status, result.Question, result.SourceID = "answered", input.Question, routing.SourceID
		result.Data = browserSafeResult(execution.Data)
		result.Answer = sqlagent.FactualAnswer(string(execution.Data))
		result.Analysis = &execution.Analysis
		now := time.Now().UTC()
		memory := service.ResultMemory{Question: input.Question, SourceID: result.SourceID, QueryID: result.QueryID,
			Data: result.Data, Answer: result.Answer, Analysis: result.Analysis, SavedAt: now, ExpiresAt: now.Add(service.ResultMemoryTTL)}
		if a.saveAnswerMemory(request, p, memoryScope, memoryKey, &svc, result, memory) {
			result.Memory = memoryInfo(memory, false)
		} else {
			result.MemoryUnavailable = true
		}
		return result, nil
	})
}
