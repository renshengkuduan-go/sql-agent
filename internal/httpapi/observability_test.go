package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"sql-agent/internal/telemetry"
	"strings"
	"testing"
	"time"
)

func TestMonitoringRecordsValidationErrorsAndPreservesSSEFlush(t *testing.T) {
	root := t.TempDir()
	token := strings.Repeat("a", 64)
	hash := sha256.Sum256([]byte(token))
	keyPath := filepath.Join(root, "keys.json")
	data, _ := json.Marshal(identity.File{Keys: []identity.Key{{Subject: "alice", Role: "user", Hash: hex.EncodeToString(hash[:])}}})
	if err := os.WriteFile(keyPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	var runs []telemetry.Run
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch struct {
			Post []telemetry.Run `json:"post"`
		}
		_ = json.NewDecoder(r.Body).Decode(&batch)
		runs = append(runs, batch.Post...)
		w.WriteHeader(202)
	}))
	defer collector.Close()
	tracer := telemetry.New(telemetry.Config{Enabled: true, Endpoint: collector.URL, Key: "test"})
	handler := New(nil, keyPath, Options{Tracer: tracer})
	request := httptest.NewRequest(http.MethodPost, "/api/answers", strings.NewReader(`{"question":""}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := tracer.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if response.Code != 400 || len(runs) != 1 || runs[0].Error == "" || runs[0].Outputs["http_status"] != float64(400) {
		t.Fatal("validation failure was reported as success", response.Code, runs)
	}
	recorder := httptest.NewRecorder()
	wrapped := &monitoredWriter{ResponseWriter: recorder}
	if _, err := wrapped.Write([]byte("data: test\n\n")); err != nil {
		t.Fatal(err)
	}
	if err := http.NewResponseController(wrapped).Flush(); err != nil || !recorder.Flushed || wrapped.status != 200 {
		t.Fatal("monitoring broke event stream flush", err)
	}
}
