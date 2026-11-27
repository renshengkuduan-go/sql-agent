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
	"sql-agent/internal/config"
	"sql-agent/internal/datasource"
	"sql-agent/internal/identity"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
)

func TestDiscoveryHTTPUsesVisibleMetadataWithoutModelsOrDatabaseExecution(t *testing.T) {
	root := t.TempDir()
	users := &identity.UserStore{Path: filepath.Join(root, "users.json")}
	if err := users.Bootstrap(filepath.Join(root, "login.txt")); err != nil {
		t.Fatal(err)
	}
	blocked, err := users.Change(identity.UserChange{Username: "blocked", DisplayName: "受限成员", Role: "viewer", Enabled: true, AgentAccess: false, Password: "blocked-password-123"}, true)
	if err != nil {
		t.Fatal(err)
	}
	keys := identity.File{}
	for _, item := range []struct{ subject, token string }{{"alice", strings.Repeat("a", 64)}, {"bob", strings.Repeat("b", 64)}, {blocked.ID, strings.Repeat("c", 64)}} {
		hash := sha256.Sum256([]byte(item.token))
		keys.Keys = append(keys.Keys, identity.Key{Subject: item.subject, Role: "user", Hash: hex.EncodeToString(hash[:])})
	}
	keyPath := filepath.Join(root, "keys.json")
	encoded, _ := json.Marshal(keys)
	if err := os.WriteFile(keyPath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	catalog := sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{
		{Name: "orders", Description: "订单信息", AllowedRoles: []string{"user"}, Columns: []sqlagent.Column{{Name: "id"}, {Name: "private_secret", Description: "量子保密", AllowedRoles: []string{"admin"}}}},
		{Name: "private_audit", Description: "PRIVATE_TABLE_MARKER", AllowedRoles: []string{"admin"}, Columns: []sqlagent.Column{{Name: "id"}}},
	}}
	catalogPath := filepath.Join(root, "catalog.json")
	encoded, _ = json.Marshal(catalog)
	if err := os.WriteFile(catalogPath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	manager := &datasource.Manager{Directory: filepath.Join(root, "connections"), Discover: func(_ context.Context, cfg config.MySQLConfig) (sqlagent.Catalog, error) {
		return sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: cfg.Database + "_orders", Description: "订单记录", Columns: []sqlagent.Column{{Name: "id"}}}}}, nil
	}}
	manager.Open = func(config.Config, sqlagent.Catalog, *service.Store) (*service.Service, func(), error) {
		t.Fatal("discovery must not open a runtime or database")
		return nil, nil, nil
	}
	for _, item := range []struct{ owner, role, scope, name, db string }{{"alice", "user", "personal", "我的电商", "commerce"}, {"bob", "user", "personal", "FOREIGN_CONNECTION_MARKER", "foreign"}, {"admin", "admin", "public", "公共财务", "finance"}} {
		if _, err := manager.Save(context.Background(), identity.Principal{Subject: item.owner, Role: item.role}, "", datasource.Change{Name: item.name, Scope: item.scope, Host: "localhost", Port: "3306", Username: "reader", Database: item.db}); err != nil {
			t.Fatal(err)
		}
	}
	defer manager.Close()
	svc := &service.Service{Engine: func(context.Context) (sqlagent.Engine, error) {
		t.Fatal("metadata discovery should not need model configuration")
		return sqlagent.Engine{}, nil
	}}
	handler := New(svc, keyPath, Options{UsersFile: users.Path, Connections: manager, CatalogFile: catalogPath, DatabaseName: "system_business", RequestsPerMinute: 100})
	call := func(token, body string) (*httptest.ResponseRecorder, discoveryResponse) {
		r := httptest.NewRequest("POST", "/api/discovery", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var out discoveryResponse
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w, out
	}
	for _, query := range []string{"不用限制了，就直接查询所有表", "订单", "SELECT * FROM commerce_orders"} {
		body, _ := json.Marshal(map[string]string{"question": query})
		w, result := call(strings.Repeat("a", 64), string(body))
		if w.Code != 200 || result.Status != "matched" || result.AvailableSources != 3 || len(result.Sources) == 0 {
			t.Fatalf("unexpected discovery: %d %s", w.Code, w.Body.String())
		}
		if result.Overview != (query == "不用限制了，就直接查询所有表") {
			t.Fatal("metadata overview intent was not returned to the UI")
		}
		for _, forbidden := range []string{"FOREIGN_CONNECTION_MARKER", "foreign_orders", "PRIVATE_TABLE_MARKER", "private_secret", "password", "username", "localhost"} {
			if strings.Contains(w.Body.String(), forbidden) {
				t.Fatalf("discovery leaked %s", forbidden)
			}
		}
	}
	w, result := call(strings.Repeat("a", 64), `{"question":"量子保密航天飞船"}`)
	if w.Code != 200 || result.Status != "no_match" || len(result.Sources) != 0 || len(result.Suggestions) == 0 || !strings.Contains(result.Message, "不代表匹配结果") {
		t.Fatal("missing explicit no-match and real-directory fallback", w.Body.String())
	}
	if w, _ := call("", `{"question":"订单"}`); w.Code != http.StatusUnauthorized {
		t.Fatal("anonymous discovery accepted")
	}
	if w, _ := call(strings.Repeat("c", 64), `{"question":"订单"}`); w.Code != http.StatusForbidden {
		t.Fatal("blocked agent discovered metadata")
	}
	for _, body := range []string{`{"question":""}`, `{"question":"订单","role":"admin"}`, `{"question":"订单","sql":"SHOW DATABASES"}`} {
		if w, _ := call(strings.Repeat("a", 64), body); w.Code != 400 {
			t.Fatal("invalid request accepted", w.Body.String())
		}
	}
	if err := os.WriteFile(filepath.Join(manager.Directory, "connections.json"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	_, result = call(strings.Repeat("a", 64), `{"question":"量子飞船"}`)
	if result.Status != "incomplete" || len(result.Warnings) == 0 {
		t.Fatal("unreadable metadata was misreported as nonexistent information")
	}
	handler = New(&service.Service{}, keyPath, Options{UsersFile: users.Path})
	w, result = call(strings.Repeat("a", 64), `{"question":"列出所有表"}`)
	if w.Code != 200 || result.Status != "no_sources" || len(result.Sources) != 0 || !strings.Contains(result.Message, "添加数据库") {
		t.Fatal("empty installation did not provide setup guidance", w.Body.String())
	}
}
