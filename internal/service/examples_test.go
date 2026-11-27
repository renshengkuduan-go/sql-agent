package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
)

func TestConfirmedExamplesArePrivateScopedPersistentAndRevocable(t *testing.T) {
	svc, count := fixture(t)
	ctx := context.Background()
	record := prepared(t, svc)
	if err := svc.Feedback(ctx, alice, record.Trace.ID, true); !errors.Is(err, ErrConflict) {
		t.Fatal("pending SQL became a confirmed example")
	}
	if _, err := svc.Approve(ctx, alice, record.Trace.ID, "YES"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Feedback(ctx, bob, record.Trace.ID, true); !errors.Is(err, ErrNotFound) {
		t.Fatal("another user confirmed the query")
	}
	for i := 0; i < 2; i++ {
		if err := svc.Feedback(ctx, alice, record.Trace.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	engine, _ := svc.Engine(ctx)
	scope := engine.ContextScope(alice.Role)
	examples, err := svc.Store.SearchExamples(alice, scope, "订单行数", 3)
	if err != nil || len(examples) != 1 || count.Load() != 1 {
		t.Fatalf("example was duplicated or SQL replayed: %+v %v", examples, err)
	}
	if examples, _ := svc.Store.SearchExamples(bob, scope, "订单行数", 3); len(examples) != 0 {
		t.Fatal("examples leaked across users")
	}
	newModel := engine
	newModel.ModelVersion = "another-model"
	if newModel.ContextScope(alice.Role) != scope {
		t.Fatal("model change invalidated business knowledge scope")
	}
	changed := engine
	changed.DataSourceID = "different-db"
	if examples, _ := svc.Store.SearchExamples(alice, changed.ContextScope(alice.Role), "订单行数", 3); len(examples) != 0 {
		t.Fatal("examples leaked across databases")
	}
	files, _ := filepath.Glob(filepath.Join(svc.Store.directory, "examples", "*.json"))
	for _, file := range files {
		data, _ := os.ReadFile(file)
		if strings.Contains(string(data), `"total":42`) {
			t.Fatal("result rows entered example memory")
		}
	}
	directory := svc.Store.directory
	svc.Store.Close()
	reopened, err := NewStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svc.Store = reopened
	if examples, _ := svc.Store.SearchExamples(alice, scope, "订单行数", 3); len(examples) != 1 {
		t.Fatal("confirmed example was not restored")
	}
	if err := svc.Feedback(ctx, alice, record.Trace.ID, false); err != nil {
		t.Fatal(err)
	}
	if examples, _ := svc.Store.SearchExamples(alice, scope, "订单行数", 3); len(examples) != 0 {
		t.Fatal("negative feedback did not revoke example")
	}
	svc.Engine = func(context.Context) (sqlagent.Engine, error) { return changed, nil }
	if err := svc.Feedback(ctx, alice, record.Trace.ID, true); !errors.Is(err, ErrConflict) {
		t.Fatal("old query was saved under a different database")
	}
}

func TestAnalysisFailureKeepsSuccessfulExecutionAndCannotReplay(t *testing.T) {
	svc, count := fixture(t)
	svc.Analyze = func(context.Context, *sqlagent.Trace, string) (sqlagent.Analysis, error) {
		return sqlagent.Analysis{Actions: []sqlagent.Action{{Tool: "inspect_result", Phase: "analysis", Status: "ok"}}, TokenCharge: 12}, errors.New("model failed")
	}
	record := prepared(t, svc)
	result, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES")
	if err != nil || !result.SummaryUnavailable || result.Record.Status != "executed" || result.Analysis.RowCount != 1 || string(result.Data) != `[{"total":42}]` || count.Load() != 1 {
		t.Fatalf("analysis failure lost successful data: %+v %v", result, err)
	}
	if _, err := svc.Approve(context.Background(), alice, record.Trace.ID, "YES"); !errors.Is(err, ErrConflict) || count.Load() != 1 {
		t.Fatal("analysis failure replayed SQL")
	}
	saved, err := svc.Get(alice, record.Trace.ID)
	if err != nil || saved.Trace.TokenCharge != 12 || saved.Trace.Actions[0].Tool != "inspect_result" {
		t.Fatal("analysis trace was lost")
	}
}
