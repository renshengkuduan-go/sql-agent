package httpapi

import (
	"context"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"sql-agent/internal/datasource"
	"sql-agent/internal/identity"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/telemetry"
	"strings"
	"sync"
	"time"
)

//go:embed web/*
var webFiles embed.FS

type API struct {
	Tracer                  *telemetry.Tracer
	Connections             *datasource.Manager
	SourceCatalog           *sqlagent.Catalog
	Service                 *service.Service
	RoutingStore            *service.Store
	AuthFile                string
	Limiter                 *limiter
	LoginLimiter            *limiter
	Users                   *identity.UserStore
	Browser                 *browserAuth
	CatalogFile, DataSource string
	DatabaseName            string
	ModelConfigured         bool
	policyMu                sync.Mutex
}
type response struct {
	Memory             *answerMemoryInfo    `json:"memory,omitempty"`
	MemoryUnavailable  bool                 `json:"memory_unavailable,omitempty"`
	SourceID           string               `json:"source_id,omitempty"`
	ConfidenceRoute    bool                 `json:"confidence_route,omitempty"`
	Related            *discoveryResponse   `json:"related,omitempty"`
	SourceName         string               `json:"source_name,omitempty"`
	DatabaseName       string               `json:"database_name,omitempty"`
	QueryID            string               `json:"query_id"`
	Status             string               `json:"status"`
	Question           string               `json:"question"`
	Clarification      string               `json:"clarification,omitempty"`
	SQL                string               `json:"sql,omitempty"`
	Plan               []sqlagent.Selection `json:"plan,omitempty"`
	TraceID            string               `json:"trace_id"`
	Steps              []sqlagent.Step      `json:"steps,omitempty"`
	ExpiresAt          time.Time            `json:"expires_at"`
	ErrorCode          string               `json:"error_code,omitempty"`
	NextQueryID        string               `json:"next_query_id,omitempty"`
	Data               json.RawMessage      `json:"data,omitempty"`
	Answer             string               `json:"answer,omitempty"`
	SummaryUnavailable bool                 `json:"summary_unavailable,omitempty"`
	SessionID          string               `json:"session_id,omitempty"`
	Actions            []sqlagent.Action    `json:"actions,omitempty"`
	TokenCharge        int                  `json:"token_charge,omitempty"`
	KnowledgeIDs       []string             `json:"knowledge_ids,omitempty"`
	ExampleCount       int                  `json:"example_count,omitempty"`
	Cost               *sqlagent.Cost       `json:"cost,omitempty"`
	Analysis           *sqlagent.Analysis   `json:"analysis,omitempty"`
}

func view(record service.Record) response {
	if record.Trace.ConfidenceRouting {
		status := "need_clarification"
		answer := businessClarification(record.Trace.Plan.Question)
		if record.Status == "executed" {
			status = "answered"
			answer = "该回答已完成。可再次提问；10 分钟内可能复用已保存的结果，也可以选择重新查询。"
		}
		return response{QueryID: record.Trace.ID, SessionID: record.SessionID, Question: record.Trace.Question, Status: status, Answer: answer, ConfidenceRoute: true}
	}
	return response{QueryID: record.Trace.ID, Status: record.Status, Question: record.Trace.Question, Clarification: record.Trace.Plan.Question,
		SQL: record.Trace.SQL, Plan: record.Trace.Plan.Tables, TraceID: record.Trace.ID, Steps: record.Trace.Steps, ExpiresAt: record.ExpiresAt, ErrorCode: record.Trace.ErrorCode, NextQueryID: record.NextQueryID, SessionID: record.SessionID, Actions: record.Trace.Actions, TokenCharge: record.Trace.TokenCharge, KnowledgeIDs: record.Trace.KnowledgeIDs, ExampleCount: record.Trace.ExampleCount, Cost: record.Trace.Cost}
}

func New(svc *service.Service, authFile string, options ...Options) http.Handler {
	var o Options
	if len(options) > 0 {
		o = options[0]
	}
	api := &API{Service: svc, AuthFile: authFile, Limiter: newLimiter(o), LoginLimiter: newLimiter(Options{RequestsPerMinute: 10, UserConcurrency: 1, GlobalConcurrency: 8}), Users: &identity.UserStore{Path: o.UsersFile}, Browser: &browserAuth{sessions: map[[32]byte]browserSession{}, secure: o.CookieSecure}, CatalogFile: o.CatalogFile, DataSource: o.DataSource, ModelConfigured: o.ModelConfigured}
	api.Connections = o.Connections
	api.RoutingStore = o.RoutingStore
	if api.RoutingStore == nil && svc != nil {
		api.RoutingStore = svc.Store
	}
	api.Tracer = o.Tracer
	api.DatabaseName = o.DatabaseName
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "sql-agent"})
	})
	mux.HandleFunc("POST /api/queries", api.auth((*API).prepare))
	mux.HandleFunc("POST /api/discovery", api.authorize((*API).discover, false, false))
	mux.HandleFunc("POST /api/answers", api.authorize((*API).answer, false, false))
	mux.HandleFunc("GET /api/answer-sessions", api.authorize((*API).answerSessions, false, false))
	mux.HandleFunc("POST /api/auth/login", api.login)
	mux.HandleFunc("POST /api/auth/register", api.register)
	mux.HandleFunc("GET /api/auth/me", api.me)
	mux.HandleFunc("POST /api/auth/logout", api.logout)
	mux.HandleFunc("GET /api/admin/users", api.admin((*API).users))
	mux.HandleFunc("POST /api/admin/users", api.admin((*API).saveUser))
	mux.HandleFunc("POST /api/admin/users/{username}", api.admin((*API).saveUser))
	mux.HandleFunc("GET /api/connections", api.authorize((*API).connections, false, false))
	mux.HandleFunc("POST /api/connections", api.authorize((*API).saveConnection, false, false))
	mux.HandleFunc("POST /api/connections/test", api.authorize((*API).testConnection, false, false))
	mux.HandleFunc("POST /api/connections/{connection}", api.authorize((*API).saveConnection, false, false))
	mux.HandleFunc("POST /api/connections/{connection}/test", api.authorize((*API).testConnection, false, false))
	mux.HandleFunc("POST /api/connections/{connection}/delete", api.authorize((*API).deleteConnection, false, false))
	mux.HandleFunc("GET /api/catalog", api.auth((*API).schema))
	mux.HandleFunc("GET /api/admin/catalog", api.admin((*API).adminSchema))
	mux.HandleFunc("POST /api/admin/catalog/{table}", api.admin((*API).saveSchema))
	mux.HandleFunc("GET /api/sessions", api.auth((*API).sessions))
	mux.HandleFunc("GET /api/queries/{id}", api.auth((*API).get))
	mux.HandleFunc("POST /api/queries/{id}/approve", api.auth((*API).approve))
	mux.HandleFunc("POST /api/queries/{id}/reject", api.auth((*API).reject))
	mux.HandleFunc("POST /api/queries/{id}/refine", api.auth((*API).refine))
	mux.HandleFunc("POST /api/queries/{id}/feedback", api.auth((*API).feedback))
	mux.HandleFunc("GET /api/sessions/{id}", api.authorize((*API).session, false, false))
	files, _ := fs.Sub(webFiles, "web")
	mux.Handle("GET /", http.FileServer(http.FS(files)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		mux.ServeHTTP(w, r)
	})
}

func (a *API) auth(next func(*API, http.ResponseWriter, *http.Request, identity.Principal)) http.HandlerFunc {
	return a.authorize(next, true, false)
}

func decode(w http.ResponseWriter, r *http.Request, target any) bool {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		apiError(w, http.StatusUnsupportedMediaType, "json_required", "请使用 application/json。", "")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 65536)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(new(any)) != io.EOF {
		apiError(w, http.StatusBadRequest, "invalid_request", "请求必须是单个合法 JSON 对象，且不能指定 SQL、角色或审批状态。", "")
		return false
	}
	return true
}

func (a *API) prepare(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	var input struct {
		Question  string `json:"question"`
		SessionID string `json:"session_id,omitempty"`
	}
	if !decode(w, r, &input) {
		return
	}
	if strings.TrimSpace(input.Question) == "" || len([]rune(input.Question)) > 16000 {
		apiError(w, 400, "invalid_question", "问题不能为空或超过 16000 个字符。", "")
		return
	}
	if input.SessionID != "" && len(input.SessionID) != 32 {
		apiError(w, 400, "invalid_session", "会话编号无效。", "")
		return
	}
	respond(w, r, http.StatusCreated, func(ctx context.Context) (response, error) {
		record, err := a.Service.PrepareInSession(ctx, p, input.SessionID, input.Question)
		if err != nil {
			return response{}, err
		}
		if record.Trace.ErrorCode == "no_authorized_schema" {
			return response{}, &publicError{Status: 403, Code: record.Trace.ErrorCode, Message: "当前角色没有授权的业务表。", TraceID: record.Trace.ID}
		}
		return view(record), nil
	})
}

func (a *API) session(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	actor, err := a.resolveIdentity(r)
	if err != nil || !actor.AgentAccess {
		apiError(w, 403, "agent_forbidden", "此账号尚未获得查询使用权限。", "")
		return
	}
	var session service.Session
	if a.RoutingStore != nil {
		session, err = a.RoutingStore.ReadSession(r.PathValue("id"), p, service.RoutingScope, time.Now())
		if err == nil && !session.Resolved {
			writeJSON(w, 200, session)
			return
		}
	}
	scoped, close, err := a.scope(r, p)
	if err != nil {
		handleError(w, err, "")
		return
	}
	defer close()
	if scoped.Service == nil || scoped.Service.Engine == nil {
		handleError(w, service.ErrNotFound, "")
		return
	}
	session, err = scoped.Service.Session(r.Context(), p, r.PathValue("id"))
	if err != nil {
		handleError(w, err, "")
		return
	}
	// Older snapshots may include internal evaluator scores. Keep them server-side.
	for i, message := range session.Messages {
		if message.Role != "assistant" {
			continue
		}
		var snapshot map[string]json.RawMessage
		if json.Unmarshal([]byte(message.Content), &snapshot) == nil && snapshot != nil {
			delete(snapshot, "confidence")
			content, _ := json.Marshal(snapshot)
			session.Messages[i].Content = string(content)
		}
	}
	writeJSON(w, 200, session)
}

func (a *API) get(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	record, err := a.Service.Get(p, r.PathValue("id"))
	if err != nil {
		handleError(w, err, "")
		return
	}
	writeJSON(w, 200, view(record))
}

func (a *API) approve(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	var input struct {
		Decision string `json:"decision"`
	}
	if !decode(w, r, &input) {
		return
	}
	if !sqlagent.IsApproval(input.Decision) {
		apiError(w, 400, "approval_required", "请明确批准当前 SQL。", "")
		return
	}
	respond(w, r, 200, func(ctx context.Context) (response, error) {
		execution, err := a.Service.Approve(ctx, p, r.PathValue("id"), input.Decision)
		if err != nil {
			if execution.Record.Trace != nil {
				status := http.StatusBadGateway
				if execution.Record.Trace.ErrorCode == "approval_stale" {
					status = http.StatusConflict
				}
				return response{}, &publicError{Status: status, Code: execution.Record.Trace.ErrorCode, Message: "执行失败或审批已失效，请查看轨迹并重新生成查询。", TraceID: execution.Record.Trace.ID}
			}
			return response{}, err
		}
		result := view(execution.Record)
		result.Data = browserSafeResult(execution.Data)
		result.Answer = execution.Answer
		result.SummaryUnavailable = execution.SummaryUnavailable
		result.Analysis = &execution.Analysis
		return result, nil
	})
}

func (a *API) reject(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	var input struct{}
	if !decode(w, r, &input) {
		return
	}
	record, err := a.Service.Reject(p, r.PathValue("id"))
	if err != nil {
		handleError(w, err, "")
		return
	}
	writeJSON(w, 200, view(record))
}

func (a *API) refine(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	var input struct {
		Question string `json:"question"`
	}
	if !decode(w, r, &input) {
		return
	}
	if strings.TrimSpace(input.Question) == "" || len([]rune(input.Question)) > 8000 {
		apiError(w, 400, "invalid_question", "补充说明不能为空或超过 8000 个字符。", "")
		return
	}
	respond(w, r, 201, func(ctx context.Context) (response, error) {
		record, err := a.Service.Refine(ctx, p, r.PathValue("id"), input.Question)
		if err != nil {
			return response{}, err
		}
		return view(record), nil
	})
}

func (a *API) feedback(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	var input struct {
		Correct *bool `json:"correct"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Correct == nil {
		apiError(w, 400, "feedback_required", "请明确指定结果是否正确。", "")
		return
	}
	if err := a.Service.Feedback(r.Context(), p, r.PathValue("id"), *input.Correct); err != nil {
		handleError(w, err, "")
		return
	}
	writeJSON(w, 200, map[string]bool{"saved": *input.Correct})
}

func handleError(w http.ResponseWriter, err error, id string) {
	status, data := errorResponse(err, id)
	writeJSON(w, status, data)
}

func apiError(w http.ResponseWriter, status int, code, message, id string) {
	writeJSON(w, status, map[string]string{"error": code, "message": message, "trace_id": id})
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
