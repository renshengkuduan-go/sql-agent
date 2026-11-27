package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"sql-agent/internal/llm"
	"sql-agent/internal/sqlagent"
	"testing"
	"time"
)

func TestSessionIndexDoesNotHideQuietUsersAndSurvivesRestart(t *testing.T) {
	directory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(directory, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	engine := sqlagent.Engine{DataSourceID: "fixture"}
	scope := engine.ContextScope("user")
	now := time.Now()
	for i := 0; i < 1001; i++ {
		id, owner, at := fmt.Sprintf("%032x", i+1), "active", now
		if i == 0 {
			owner, at = "quiet", now.Add(-time.Minute)
		}
		raw, _ := json.Marshal(storedSession{Session: Session{ID: id, UpdatedAt: at, Messages: []llm.Message{{Role: "user", Content: "count orders"}}}, Owner: owner, Role: "user", Scope: scope})
		if err := os.WriteFile(filepath.Join(directory, "sessions", id+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		store, err := NewStore(directory)
		if err != nil {
			t.Fatal(err)
		}
		p := identity.Principal{Subject: "quiet", Role: "user"}
		list, err := store.ListSessions(context.Background(), p, scope, now)
		if err != nil || len(list) != 1 || list[0].ID != fmt.Sprintf("%032x", 1) {
			t.Fatal("quiet user's history lost", list, err)
		}
		if list, err := store.ListSessions(context.Background(), p, "revoked-scope", now); err != nil || len(list) != 0 {
			t.Fatal("index crossed policy scope")
		}
		if list, err := store.ListSessions(context.Background(), p, scope, now.Add(25*time.Hour)); err != nil || len(list) != 0 {
			t.Fatal("expired history returned")
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecoveryQuarantinesCorruptionWithoutReplayingUncertainQueries(t *testing.T) {
	svc, executions := fixture(t)
	record := prepared(t, svc)
	if _, err := svc.Store.Change(record.Trace.ID, alice.Subject, func(saved *Record) error { saved.Status = "executing"; return nil }); err != nil {
		t.Fatal(err)
	}
	directory := svc.Store.directory
	if err := svc.Store.Close(); err != nil {
		t.Fatal(err)
	}
	badID := "00000000000000000000000000000001"
	for _, file := range []string{filepath.Join(directory, badID+".json"), filepath.Join(directory, "sessions", badID+".json")} {
		if err := os.WriteFile(file, []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := NewStore(directory)
	if err != nil {
		t.Fatal("one corrupt record blocked all state", err)
	}
	defer store.Close()
	svc.Store = store
	restored, err := store.Get(record.Trace.ID, alice.Subject)
	if err != nil || restored.Status != "executing_interrupted" {
		t.Fatal("uncertain execution was not preserved", restored, err)
	}
	if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); err == nil || executions.Load() != 0 {
		t.Fatal("uncertain query replayed")
	}
	files, err := os.ReadDir(filepath.Join(directory, "quarantine"))
	if err != nil || len(files) != 2 {
		t.Fatal("corrupt evidence not preserved", files, err)
	}
	if err := store.Create(record); err == nil {
		t.Fatal("atomic creation replaced existing record")
	}
	restored, err = store.Get(record.Trace.ID, alice.Subject)
	if err != nil || restored.Status != "executing_interrupted" {
		t.Fatal("failed creation modified existing record")
	}
}
