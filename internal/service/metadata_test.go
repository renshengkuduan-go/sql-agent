package service

import (
	"context"
	"sql-agent/internal/identity"
	"sql-agent/internal/sqlagent"
	"testing"
	"time"
)

func TestHistoryUsesMetadataWithoutOpeningDatabase(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := sqlagent.Engine{Catalog: sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: "orders", AllowedRoles: []string{"user"}, Columns: []sqlagent.Column{{Name: "id"}}}}}, DataSourceID: "owned"}
	p := identity.Principal{Subject: "alice", Role: "user"}
	now := time.Now()
	session, err := store.ClaimSession("", p, engine.ContextScope(p.Role), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishSession(session, "", Record{}, now); err != nil {
		t.Fatal(err)
	}
	svc := Service{Store: store, Metadata: func(context.Context) (sqlagent.Engine, error) { return engine, nil }, Engine: func(context.Context) (sqlagent.Engine, error) {
		t.Fatal("history opened a database runtime")
		return sqlagent.Engine{}, nil
	}}
	if _, err := svc.Session(context.Background(), p, session.ID); err != nil {
		t.Fatal(err)
	}
	if sessions, err := svc.Sessions(context.Background(), p); err != nil || len(sessions) != 1 {
		t.Fatal("metadata history unavailable", err)
	}
}
