package service

import (
	"context"
	"encoding/json"
	"errors"
	"sql-agent/internal/identity"
	"sql-agent/internal/llm"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
	"time"
)

func TestMemoryKeepsClarificationAndFollowsIdentityAndPolicy(t *testing.T) {
	svc, _ := fixture(t)
	engine, _ := svc.Engine(context.Background())
	var historySeen bool
	generate := engine.Generate
	engine.Generate = func(ctx context.Context, system, input string) (string, error) {
		if system == sqlagent.SelectionPrompt {
			var body struct {
				Question     string          `json:"question"`
				Conversation json.RawMessage `json:"conversation"`
			}
			_ = json.Unmarshal([]byte(input), &body)
			if body.Question == "看增长" {
				return `{"status":"clarify","question":"订单行数还是金额总和？"}`, nil
			}
			historySeen = strings.Contains(string(body.Conversation), "订单行数还是金额总和") && strings.Contains(string(body.Conversation), "看增长")
		}
		return generate(ctx, system, input)
	}
	svc.Engine = func(context.Context) (sqlagent.Engine, error) { return engine, nil }
	first, err := svc.Prepare(context.Background(), alice, "看增长")
	if err != nil || first.Status != "need_clarification" {
		t.Fatal(err)
	}
	second, err := svc.Refine(context.Background(), alice, first.Trace.ID, "前一个")
	if err != nil || !historySeen || second.SessionID != first.SessionID {
		t.Fatal("clarification context was lost")
	}
	if _, err := svc.Session(context.Background(), bob, first.SessionID); !errors.Is(err, ErrNotFound) {
		t.Fatal("other user read conversation")
	}
	if _, err := svc.Session(context.Background(), identity.Principal{Subject: alice.Subject, Role: "user"}, first.SessionID); !errors.Is(err, ErrNotFound) {
		t.Fatal("downgraded role read conversation")
	}
	engine.DataSourceID = "another-database"
	if _, err := svc.Session(context.Background(), alice, first.SessionID); !errors.Is(err, ErrNotFound) {
		t.Fatal("memory crossed database boundary")
	}
}

func TestMemorySurvivesRestartAndSerializesTurns(t *testing.T) {
	svc, _ := fixture(t)
	record := prepared(t, svc)
	engine, _ := svc.Engine(context.Background())
	scope := engine.ContextScope(alice.Role)
	session, err := svc.Store.ClaimSession(record.SessionID, alice, scope, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store.ClaimSession(record.SessionID, alice, scope, time.Now()); !errors.Is(err, ErrConflict) {
		t.Fatal("concurrent session turn accepted")
	}
	_ = session
	directory := svc.Store.directory
	_ = svc.Store.Close()
	restored, err := NewStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	svc.Store = restored
	recovered, err := svc.Session(context.Background(), alice, record.SessionID)
	if err != nil || recovered.Busy || len(recovered.Messages) != 2 {
		t.Fatal("conversation did not recover after interrupted planning")
	}
	if _, err := svc.Store.ReadSession(record.SessionID, alice, scope, time.Now().Add(25*time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatal("conversation TTL not enforced")
	}
}
func TestMemoryIsBoundedAndDoesNotPersistRows(t *testing.T) {
	svc, _ := fixture(t)
	record := prepared(t, svc)
	if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); err != nil {
		t.Fatal(err)
	}
	session, err := svc.Session(context.Background(), alice, record.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(session)
	if strings.Contains(string(encoded), `"total":42`) || strings.Contains(string(encoded), `"owner"`) {
		t.Fatal("database rows or private ownership fields leaked into memory response")
	}
	for i := 0; i < 20; i++ {
		record, err = svc.PrepareInSession(context.Background(), alice, record.SessionID, strings.Repeat("长问题", 1000))
		if err != nil {
			t.Fatal(err)
		}
	}
	session, err = svc.Session(context.Background(), alice, record.SessionID)
	encoded, _ = json.Marshal(session.Messages)
	if err != nil || len(session.Messages) > 24 || len(encoded) > 16000 {
		t.Fatal("memory window is not bounded")
	}
}

func TestMemoryByteBudgetIncludesJSONEscaping(t *testing.T) {
	messages := []llm.Message{{Role: "user", Content: strings.Repeat("\\\"", 7000)}, {Role: "assistant", Content: strings.Repeat("\\\"", 7000)}}
	encoded, err := json.Marshal(compactHistory(messages))
	if err != nil || len(encoded) > 16000 {
		t.Fatal("escaped content exceeded persisted context budget")
	}
}
