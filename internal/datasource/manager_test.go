package datasource

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sql-agent/internal/config"
	"sql-agent/internal/identity"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T) (*Manager, Change) {
	t.Helper()
	password := "database-secret-123"
	m := &Manager{Directory: filepath.Join(t.TempDir(), "connections"), Discover: func(_ context.Context, cfg config.MySQLConfig) (sqlagent.Catalog, error) {
		if cfg.Password != password {
			return sqlagent.Catalog{}, errors.New("wrong password")
		}
		return sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: "orders", Columns: []sqlagent.Column{{Name: "id", Type: "bigint"}}}}}, nil
	}}
	t.Cleanup(func() { _ = m.Close() })
	return m, Change{Name: "个人数据库", Host: "localhost", Port: "3306", Username: "reader", Password: &password, Database: "business", TLS: "false"}
}

func TestOwnershipPublicAccessAndCredentialPreservation(t *testing.T) {
	m, input := fixture(t)
	ctx := context.Background()
	owner, other, admin := identity.Principal{Subject: "owner", Role: "user"}, identity.Principal{Subject: "other", Role: "user"}, identity.Principal{Subject: "admin", Role: "admin"}
	created, err := m.Save(ctx, owner, "", input)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(created)
	if strings.Contains(string(data), "password") || strings.Contains(string(data), *input.Password) {
		t.Fatal("connection response exposes credentials")
	}
	for _, p := range []identity.Principal{other, admin} {
		items, err := m.List(p)
		if err != nil || len(items) != 0 {
			t.Fatal("personal connection leaked to another account")
		}
		if _, err := m.Resolve(p, created.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal("another account resolved personal connection")
		}
		if _, err := m.Save(ctx, p, created.ID, input); !errors.Is(err, ErrNotFound) {
			t.Fatal("another account updated personal connection")
		}
		if _, err := m.Test(ctx, p, created.ID, input); !errors.Is(err, ErrNotFound) {
			t.Fatal("another account tested stored credentials")
		}
		if err := m.Delete(p, created.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal("another account deleted personal connection")
		}
	}
	input.Password = nil
	input.Name = "新名称"
	updated, err := m.Save(ctx, owner, created.ID, input)
	if err != nil || updated.Owner != owner.Subject || updated.ID != created.ID || updated.Revision == created.Revision {
		t.Fatal("edit failed to preserve credentials/owner or invalidate approvals", err)
	}
	if count, err := m.Test(ctx, owner, updated.ID, input); err != nil || count != 1 {
		t.Fatal("saved password unavailable to test", err)
	}
	input.Scope = "public"
	if _, err := m.Save(ctx, owner, created.ID, input); !errors.Is(err, ErrInvalid) {
		t.Fatal("member published a connection")
	}
	password := "database-secret-123"
	input.Password = &password
	public, err := m.Save(ctx, admin, "", input)
	if err != nil {
		t.Fatal(err)
	}
	items, _ := m.List(other)
	if len(items) != 1 || items[0].ID != public.ID || items[0].CanManage {
		t.Fatal("public connection visibility or management incorrect")
	}
	handle, err := m.Resolve(other, public.ID)
	if err != nil || len(handle.Catalog.ForRole(other.Role).Tables) != 1 {
		t.Fatal("public connection inaccessible", err)
	}
	handle.Close()
	if err := m.Delete(admin, public.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Resolve(other, public.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("deleted public connection remained accessible")
	}
}

func TestConnectionStateIsolationAndPersistence(t *testing.T) {
	m, input := fixture(t)
	p := identity.Principal{Subject: "owner", Role: "user"}
	first, err := m.Save(context.Background(), p, "", input)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Save(context.Background(), p, "", input)
	if err != nil {
		t.Fatal(err)
	}
	a, err := m.Resolve(p, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := m.Resolve(p, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	id := strings.Repeat("a", 32)
	if err := a.Service.Store.Create(service.Record{Owner: p.Subject, Status: "need_approval", ExpiresAt: time.Now().Add(time.Hour), Trace: &sqlagent.Trace{ID: id, Role: p.Role, Status: "need_approval"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Service.Get(p, id); !errors.Is(err, service.ErrNotFound) {
		t.Fatal("query crossed connection boundary")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := &Manager{Directory: m.Directory}
	defer reopened.Close()
	c, err := reopened.Resolve(p, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Service.Get(p, id); err != nil {
		t.Fatal("connection history lost after restart", err)
	}
	if _, err := reopened.Resolve(p, "../users.json"); !errors.Is(err, ErrNotFound) {
		t.Fatal("invalid path accepted")
	}
}

func TestFailedDiscoveryDoesNotReplaceSavedConnection(t *testing.T) {
	m, input := fixture(t)
	p := identity.Principal{Subject: "owner", Role: "user"}
	created, err := m.Save(context.Background(), p, "", input)
	if err != nil {
		t.Fatal(err)
	}
	wrong := "wrong-password"
	input.Password = &wrong
	if _, err := m.Save(context.Background(), p, created.ID, input); err == nil {
		t.Fatal("failed connection was saved")
	}
	items, err := m.List(p)
	if err != nil || len(items) != 1 || items[0].Revision != created.Revision {
		t.Fatal("failed test changed saved connection")
	}
}
