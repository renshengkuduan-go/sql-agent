package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/telemetry"
	"strings"
)

type publicError struct {
	Status                 int
	Code, Message, TraceID string
}

func (e *publicError) Error() string { return e.Code }

func errorResponse(err error, id string) (int, map[string]string) {
	status, code, message := 503, "service_unavailable", "服务暂时不可用，请检查配置与执行轨迹。"
	var public *publicError
	switch {
	case errors.As(err, &public):
		status, code, message, id = public.Status, public.Code, public.Message, public.TraceID
	case errors.Is(err, service.ErrNotFound):
		status, code, message = 404, "not_found", "查询不存在。"
	case errors.Is(err, service.ErrConflict):
		status, code, message = 409, "state_conflict", "当前状态无法执行此操作，请重新生成查询。"
	case errors.Is(err, service.ErrExpired):
		status, code, message = 410, "approval_expired", "审批已过期，请重新生成查询。"
	}
	return status, map[string]string{"error": code, "message": message, "trace_id": id}
}

// Existing JSON clients keep their contract. Streaming is negotiated per request
// and begins only after authentication, quotas and request validation succeed.
func respond(w http.ResponseWriter, r *http.Request, status int, operation func(context.Context) (response, error)) {
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		result, err := operation(r.Context())
		if err != nil {
			telemetry.Outcome(r.Context(), "error", "operation_failed")
		} else {
			telemetry.Outcome(r.Context(), result.Status, result.ErrorCode)
		}
		if err != nil {
			handleError(w, err, "")
			return
		}
		writeJSON(w, status, result)
		return
	}
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	send := func(kind string, data any) {
		encoded, err := json.Marshal(map[string]any{"type": kind, "data": data})
		if err == nil {
			_, err = fmt.Fprintf(w, "data: %s\n\n", encoded)
		}
		if err == nil {
			err = controller.Flush()
		}
		if err != nil {
			cancel()
		}
	}
	send("progress", sqlagent.Event{Stage: "request", Status: "started"})
	ctx = sqlagent.WithObserver(ctx, func(event sqlagent.Event) { send("progress", event) })
	result, err := operation(ctx)
	if err != nil {
		telemetry.Outcome(ctx, "error", "operation_failed")
	} else {
		telemetry.Outcome(ctx, result.Status, result.ErrorCode)
	}
	if err != nil {
		_, data := errorResponse(err, "")
		send("error", data)
		return
	}
	send("result", result)
}
