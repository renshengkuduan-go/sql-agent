package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"sql-agent/internal/llm"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
	"time"
)

func TestResultMemoryPersistenceIsolationAndFixedExpiry(t *testing.T) {
	directory := t.TempDir()
	store, err := NewStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	p := identity.Principal{Subject: "alice", Role: "user"}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	key := ResultMemoryKey("订单总数", nil)
	memory := ResultMemory{Question: "订单总数", SourceID: "default", QueryID: strings.Repeat("a", 32), Data: json.RawMessage(`[{"total":12}]`), Answer: "12", SavedAt: now, ExpiresAt: now.Add(ResultMemoryTTL)}
	if err := store.SaveResultMemory(p, "source-policy", key, memory); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	got, err := store.ReadResultMemory(p, "source-policy", key, now.Add(9*time.Minute))
	if err != nil || string(got.Data) != string(memory.Data) || !got.SavedAt.Equal(now) {
		t.Fatal(got, err)
	}
	// Saving an alias for another session must preserve the original deadline.
	alias := ResultMemoryKey(memory.Question, []llm.Message{{Role: "user", Content: memory.Question}})
	if err := store.SaveResultMemory(p, "source-policy", alias, got); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{key, alias} {
		if _, err := store.ReadResultMemory(p, "source-policy", k, now.Add(ResultMemoryTTL)); !errors.Is(err, ErrExpired) {
			t.Fatal("expiry slid on hit", err)
		}
		if _, err := store.ReadResultMemory(p, "source-policy", k, now.Add(-time.Second)); !errors.Is(err, ErrExpired) {
			t.Fatal("future snapshot accepted", err)
		}
	}
	for _, c := range []struct {
		p          identity.Principal
		scope, key string
	}{
		{identity.Principal{Subject: "bob", Role: "user"}, "source-policy", key},
		{identity.Principal{Subject: "alice", Role: "admin"}, "source-policy", key},
		{p, "other-source", key}, {p, "source-policy", ResultMemoryKey("订单总数", []llm.Message{{Role: "user", Content: "仅北京"}})},
	} {
		if _, err := store.ReadResultMemory(c.p, c.scope, c.key, now); !errors.Is(err, ErrNotFound) {
			t.Fatal("memory boundary crossed", err)
		}
	}
	path := store.resultMemoryPath(p, "source-policy", key)
	if err := os.WriteFile(path, []byte(`{"broken":`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadResultMemory(p, "source-policy", key, now); !errors.Is(err, errInvalidState) {
		t.Fatal(err)
	}
	memory.Data = json.RawMessage(`"` + strings.Repeat("x", maxResultMemoryBytes) + `"`)
	if err := store.SaveResultMemory(p, "source-policy", key, memory); err == nil {
		t.Fatal("oversized result accepted")
	}
}

func TestReplayResultMaintainsSessionAndRejectsWithdrawnResults(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	p := identity.Principal{Subject: "alice", Role: "user"}
	engine := sqlagent.Engine{DataSourceID: "a"}
	svc := Service{Store: store, Metadata: func(context.Context) (sqlagent.Engine, error) { return engine, nil }, Engine: func(context.Context) (sqlagent.Engine, error) {
		t.Fatal("replay connected to DB")
		return sqlagent.Engine{}, nil
	}}
	ctx := context.Background()
	id := strings.Repeat("a", 32)
	record := Record{Owner: p.Subject, Status: "executed", ExpiresAt: time.Now().Add(time.Hour), Trace: &sqlagent.Trace{ID: id, Role: p.Role, Status: "executed", ConfidenceRouting: true, ContextScope: engine.ContextScope(p.Role)}}
	if err := store.Create(record); err != nil {
		t.Fatal(err)
	}
	got, err := svc.ReplayResult(ctx, p, "", "订单总数", id, nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := svc.Session(ctx, p, got.SessionID)
	if err != nil || session.Busy || len(session.Messages) != 2 || session.LastQueryID != id {
		t.Fatal(session, err)
	}
	if _, err := svc.ReplayResult(ctx, p, got.SessionID, "订单总数", id, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReplayResult(ctx, identity.Principal{Subject: "bob", Role: "user"}, "", "订单总数", id, nil); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	engine.PolicyVersion = "changed"
	if _, err := svc.ReplayResult(ctx, p, "", "订单总数", id, nil); !errors.Is(err, ErrNotFound) {
		t.Fatal("scope change reused result", err)
	}
	engine.PolicyVersion = ""
	if _, err := store.Change(id, p.Subject, func(r *Record) error { r.ResultMemoryRejected = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReplayResult(ctx, p, "", "订单总数", id, nil); !errors.Is(err, ErrNotFound) {
		t.Fatal("withdrawn result reused", err)
	}
}
