package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"sql-agent/internal/sqlagent"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var alice = identity.Principal{Subject: "alice", Role: "admin"}
var bob = identity.Principal{Subject: "bob", Role: "admin"}

func fixture(t *testing.T) (*Service, *atomic.Int32) {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	executions := &atomic.Int32{}
	engine := sqlagent.Engine{Catalog: sqlagent.Catalog{Version: "v1", Tables: []sqlagent.Table{{Name: "orders", AllowedRoles: []string{"admin"}, Columns: []sqlagent.Column{{Name: "id"}, {Name: "amount"}}}}}, Generate: func(_ context.Context, system, input string) (string, error) {
		if system == sqlagent.SelectionPrompt {
			return `{"status":"ready","tables":[{"table":"orders","columns":["id"],"purpose":"订单计数"}]}`, nil
		}
		return "SELECT COUNT(*) AS total FROM orders", nil
	}, Executor: func(context.Context, string) (string, error) { executions.Add(1); return `[{"total":42}]`, nil }}
	return &Service{Store: store, Engine: func(context.Context) (sqlagent.Engine, error) { return engine, nil }, TTL: time.Minute}, executions
}

func prepared(t *testing.T, svc *Service) Record {
	t.Helper()
	record, err := svc.Prepare(context.Background(), alice, "订单行数")
	if err != nil || record.Status != "need_approval" {
		t.Fatalf("prepare failed: %+v %v", record, err)
	}
	return record
}

func TestApprovalOwnershipReplayAndSummaryFailure(t *testing.T) {
	svc, count := fixture(t)
	record := prepared(t, svc)
	if _, err := svc.Get(bob, record.Trace.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("another user read the review")
	}
	if _, err := svc.Approve(context.Background(), bob, record.Trace.ID, "YES"); !errors.Is(err, ErrNotFound) {
		t.Fatal("another user approved the query")
	}
	svc.Answer = func(context.Context, string, string, string) (string, error) {
		return "", errors.New("model unavailable")
	}
	result, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES")
	if err != nil || result.Record.Status != "executed" || !result.SummaryUnavailable || string(result.Data) != `[{"total":42}]` || count.Load() != 1 {
		t.Fatalf("unexpected execution result: %+v %v", result, err)
	}
	if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); !errors.Is(err, ErrConflict) || count.Load() != 1 {
		t.Fatal("approval was replayed")
	}
}

func TestPendingApprovalSurvivesRestartAndStoreIsExclusive(t *testing.T) {
	svc, count := fixture(t)
	record := prepared(t, svc)
	directory := svc.Store.directory
	if second, err := NewStore(directory); err == nil {
		second.Close()
		t.Fatal("two instances acquired the same review directory")
	}
	if err := svc.Store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svc.Store = reopened
	if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); err != nil || count.Load() != 1 {
		t.Fatalf("persisted approval could not resume: %v", err)
	}
	files, _ := filepath.Glob(filepath.Join(directory, "*.json"))
	for _, file := range files {
		data, _ := os.ReadFile(file)
		if strings.Contains(string(data), `"total": 42`) {
			t.Fatal("raw database result was persisted in approval state")
		}
	}
}

func TestConcurrentApprovalOnlyExecutesOnce(t *testing.T) {
	svc, _ := fixture(t)
	engine, _ := svc.Engine(context.Background())
	count := &atomic.Int32{}
	entered := make(chan struct{})
	release := make(chan struct{})
	engine.Executor = func(ctx context.Context, _ string) (string, error) {
		count.Add(1)
		close(entered)
		select {
		case <-release:
			return `[{"total":42}]`, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	svc.Engine = func(context.Context) (sqlagent.Engine, error) { return engine, nil }
	record := prepared(t, svc)
	finished := make(chan error, 1)
	go func() { _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); finished <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("executor was not called")
	}
	if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); !errors.Is(err, ErrConflict) {
		t.Fatal("second concurrent approval was accepted")
	}
	close(release)
	if err := <-finished; err != nil || count.Load() != 1 {
		t.Fatalf("execution count is not one: %d %v", count.Load(), err)
	}
}

func TestExpiredStaleRejectedAndRefinedReviews(t *testing.T) {
	t.Run("expiry", func(t *testing.T) {
		svc, count := fixture(t)
		now := time.Now()
		svc.Now = func() time.Time { return now }
		record := prepared(t, svc)
		now = now.Add(2 * time.Minute)
		if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); !errors.Is(err, ErrExpired) || count.Load() != 0 {
			t.Fatal("expired approval executed")
		}
	})
	t.Run("catalog change", func(t *testing.T) {
		svc, count := fixture(t)
		record := prepared(t, svc)
		engine, _ := svc.Engine(context.Background())
		engine.Catalog.Version = "v2"
		svc.Engine = func(context.Context) (sqlagent.Engine, error) { return engine, nil }
		result, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES")
		if err == nil || result.Record.Trace.ErrorCode != "approval_stale" || count.Load() != 0 {
			t.Fatal("changed catalog did not invalidate approval")
		}
	})
	t.Run("reject and refine", func(t *testing.T) {
		svc, count := fixture(t)
		record := prepared(t, svc)
		if _, err := svc.Reject(alice, record.Trace.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); !errors.Is(err, ErrConflict) {
			t.Fatal("rejected query executed")
		}
		next, err := svc.Refine(context.Background(), alice, record.Trace.ID, "只统计记录数")
		if err != nil || next.Trace.ID == record.Trace.ID || count.Load() != 0 {
			t.Fatal("refinement did not create a fresh review")
		}
		old, _ := svc.Get(alice, record.Trace.ID)
		if old.Status != "superseded" || old.NextQueryID != next.Trace.ID {
			t.Fatal("old approval was not superseded")
		}
	})
	t.Run("role downgrade", func(t *testing.T) {
		svc, count := fixture(t)
		record := prepared(t, svc)
		lower := identity.Principal{Subject: alice.Subject, Role: "user"}
		if _, err := svc.Get(lower, record.Trace.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal("downgraded role read privileged review")
		}
		if _, err := svc.Approve(context.Background(), lower, record.Trace.ID, "YES"); !errors.Is(err, ErrConflict) || count.Load() != 0 {
			t.Fatal("downgraded role reused approval")
		}
	})
}

func TestRestartDoesNotReplayUncertainExecution(t *testing.T) {
	svc, count := fixture(t)
	record := prepared(t, svc)
	if _, err := svc.claim(alice, record.Trace.ID, "executing"); err != nil {
		t.Fatal(err)
	}
	directory := svc.Store.directory
	_ = svc.Store.Close()
	reopened, err := NewStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svc.Store = reopened
	restored, err := svc.Get(alice, record.Trace.ID)
	if err != nil || restored.Status != "executing_interrupted" {
		t.Fatal("uncertain execution did not become interrupted")
	}
	if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); !errors.Is(err, ErrConflict) || count.Load() != 0 {
		t.Fatal("uncertain execution was replayed")
	}
}

func TestCompletedReviewKeepsItsOutcomeAfterTTL(t *testing.T) {
	svc, count := fixture(t)
	now := time.Now()
	svc.Now = func() time.Time { return now }
	record := prepared(t, svc)
	if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); !errors.Is(err, ErrConflict) {
		t.Fatal("completed review should reject replay without changing its outcome")
	}
	if _, err := svc.Reject(alice, record.Trace.ID); !errors.Is(err, ErrConflict) {
		t.Fatal("completed review should reject retroactive rejection")
	}
	stored, err := svc.Get(alice, record.Trace.ID)
	if err != nil || stored.Status != "executed" || count.Load() != 1 {
		t.Fatal("approval TTL overwrote a completed execution")
	}
}

func TestUncommittedReviewCannotExecuteAfterRestart(t *testing.T) {
	svc, count := fixture(t)
	record := prepared(t, svc)
	if _, err := svc.Store.Change(record.Trace.ID, alice.Subject, func(saved *Record) error { saved.Status = "committing"; return nil }); err != nil {
		t.Fatal(err)
	}
	directory := svc.Store.directory
	_ = svc.Store.Close()
	reopened, err := NewStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svc.Store = reopened
	restored, err := svc.Get(alice, record.Trace.ID)
	if err != nil || restored.Status != "planning_interrupted" {
		t.Fatal("incomplete planning commit did not fail closed")
	}
	if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); !errors.Is(err, ErrConflict) || count.Load() != 0 {
		t.Fatal("incomplete planning commit reached database")
	}
}
