package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
)

func TestStreamingNegotiationProgressAndFinalOutcome(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		req := httptest.NewRequest("POST", "/api/queries", strings.NewReader(`{}`))
		if streaming {
			req.Header.Set("Accept", "text/event-stream")
		}
		w := httptest.NewRecorder()
		respond(w, req, 201, func(ctx context.Context) (response, error) {
			sqlagent.Emit(ctx, sqlagent.Event{Stage: "tool", Tool: "check_sql", Status: "ok"})
			if streaming && !w.Flushed {
				t.Fatal("progress was buffered until completion")
			}
			return response{QueryID: "test-query", Status: "need_approval"}, nil
		})
		if streaming {
			if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
				t.Fatal("stream content type missing")
			}
			frames := strings.Split(strings.TrimSpace(w.Body.String()), "\n\n")
			if len(frames) != 3 {
				t.Fatalf("progress/final frames missing: %s", w.Body.String())
			}
			for i, frame := range frames {
				var event struct {
					Type string          `json:"type"`
					Data json.RawMessage `json:"data"`
				}
				if json.Unmarshal([]byte(strings.TrimPrefix(frame, "data: ")), &event) != nil {
					t.Fatal("invalid SSE JSON")
				}
				if i == 2 && (event.Type != "result" || !strings.Contains(string(event.Data), "need_approval")) {
					t.Fatal("final review missing")
				}
			}
		} else if w.Code != 201 || !strings.Contains(w.Body.String(), `"status":"need_approval"`) {
			t.Fatal("existing JSON contract changed")
		}
	}
}

func TestStreamingErrorsUseSafePublicMessages(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/queries", nil)
	req.Header.Set("Accept", "text/event-stream")
	w := httptest.NewRecorder()
	respond(w, req, 201, func(context.Context) (response, error) { return response{}, service.ErrConflict })
	if !strings.Contains(w.Body.String(), `"type":"error"`) || !strings.Contains(w.Body.String(), `"error":"state_conflict"`) {
		t.Fatal("streamed failure lost public error contract")
	}
}
