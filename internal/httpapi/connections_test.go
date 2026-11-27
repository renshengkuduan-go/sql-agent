package httpapi

import (
	"context"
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

func TestMemberConnectionHTTPPermissionsAndScopedQueries(t *testing.T) {
	root := t.TempDir()
	users := &identity.UserStore{Path: filepath.Join(root, "users.json")}
	if err := users.Bootstrap(filepath.Join(root, "login.txt")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "bob"} {
		if _, err := users.Register(name, name, "member-password-123"); err != nil {
			t.Fatal(err)
		}
	}
	catalog := sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: "private_orders", Columns: []sqlagent.Column{{Name: "id"}}}}}
	m := &datasource.Manager{Directory: filepath.Join(root, "connections"), Discover: func(context.Context, config.MySQLConfig) (sqlagent.Catalog, error) {
		data, _ := json.Marshal(catalog)
		var result sqlagent.Catalog
		_ = json.Unmarshal(data, &result)
		return result, nil
	}}
	defer m.Close()
	m.Open = func(cfg config.Config, c sqlagent.Catalog, store *service.Store) (*service.Service, func(), error) {
		return &service.Service{Store: store, Engine: func(context.Context) (sqlagent.Engine, error) {
			return sqlagent.Engine{Catalog: c, DataSourceID: cfg.DataSourceFingerprint(), Generate: func(_ context.Context, system, input string) (string, error) {
				if system == sqlagent.SelectionPrompt {
					return `{"status":"ready","tables":[{"table":"private_orders","columns":["id"],"purpose":"统计"}]}`, nil
				}
				return "SELECT COUNT(id) AS total FROM private_orders", nil
			}, Executor: func(context.Context, string) (string, error) { return `[{"total":1}]`, nil }}, nil
		}}, func() {}, nil
	}
	defaultCatalog := sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: "system_orders", AllowedRoles: []string{"admin"}, Columns: []sqlagent.Column{{Name: "id"}}}}}
	data, _ := json.Marshal(defaultCatalog)
	catalogPath := filepath.Join(root, "catalog.json")
	if err := os.WriteFile(catalogPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	handler := New(&service.Service{}, "", Options{Connections: m, UsersFile: users.Path, CatalogFile: catalogPath, ModelConfigured: true, RequestsPerMinute: 200})
	call := func(method, path string, body any, cookie *http.Cookie, csrf, source string) *httptest.ResponseRecorder {
		var text string
		if body != nil {
			encoded, _ := json.Marshal(body)
			text = string(encoded)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(text))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("X-Data-Source", source)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	login := func(name string) (*http.Cookie, string) {
		w := call("POST", "/api/auth/login", map[string]string{"username": name, "password": "member-password-123"}, nil, "", "")
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		var result struct {
			CSRF string `json:"csrf_token"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &result)
		return w.Result().Cookies()[0], result.CSRF
	}
	alice, csrf := login("alice")
	bob, bobCSRF := login("bob")
	input := map[string]any{"name": "个人连接", "host": "localhost", "username": "reader", "database": "business", "password": "never-return-this-secret"}
	if w := call("POST", "/api/connections", input, nil, "", ""); w.Code != 401 {
		t.Fatal("anonymous created connection")
	}
	if w := call("POST", "/api/connections", input, alice, "", ""); w.Code != 403 {
		t.Fatal("connection write skipped CSRF")
	}
	w := call("POST", "/api/connections", input, alice, csrf, "")
	if w.Code != 200 || strings.Contains(w.Body.String(), "never-return-this-secret") {
		t.Fatal("member could not create safe personal connection", w.Body.String())
	}
	var saved struct {
		Connection datasource.Connection `json:"connection"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &saved)
	id := saved.Connection.ID
	if w := call("GET", "/api/connections", nil, bob, "", ""); w.Code != 200 || strings.Contains(w.Body.String(), id) {
		t.Fatal("connection leaked to other member")
	}
	for _, path := range []string{"/api/auth/me", "/api/catalog", "/api/sessions"} {
		if w := call("GET", path, nil, bob, "", id); w.Code != 404 {
			t.Fatal("member accessed another connection", path, w.Body.String())
		}
	}
	if w := call("POST", "/api/connections/"+id+"/delete", map[string]any{}, bob, bobCSRF, ""); w.Code != 404 {
		t.Fatal("member deleted another connection")
	}
	if w := call("POST", "/api/connections/"+id, input, bob, bobCSRF, ""); w.Code != 404 {
		t.Fatal("member edited another connection")
	}
	w = call("GET", "/api/auth/me", nil, alice, "", id)
	var info struct {
		Permissions map[string]bool `json:"permissions"`
		Count       int             `json:"authorized_tables"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &info)
	if w.Code != 200 || !info.Permissions["use_agent"] || !info.Permissions["manage_connections"] || info.Permissions["manage_users"] || info.Count != 1 {
		t.Fatal("personal connection privileges incorrect", w.Body.String())
	}
	w = call("GET", "/api/catalog", nil, alice, "", id)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "private_orders") || strings.Contains(w.Body.String(), "system_orders") {
		t.Fatal("wrong catalog selected", w.Body.String())
	}
	w = call("POST", "/api/queries", map[string]string{"question": "统计记录数量"}, alice, csrf, id)
	var query response
	_ = json.Unmarshal(w.Body.Bytes(), &query)
	if w.Code != 201 || query.Status != "need_approval" {
		t.Fatal("member could not plan against personal connection", w.Body.String())
	}
	// Editing a saved connection invalidates the approval even if the target is unchanged.
	delete(input, "password")
	if w := call("POST", "/api/connections/"+id, input, alice, csrf, ""); w.Code != 200 {
		t.Fatal("edit could not retain password", w.Body.String())
	}
	w = call("POST", "/api/queries/"+query.QueryID+"/approve", map[string]string{"decision": "YES"}, alice, csrf, id)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "approval_stale") {
		t.Fatal("connection edit did not invalidate pending approval", w.Body.String())
	}
	input["scope"] = "public"
	if w := call("POST", "/api/connections", input, alice, csrf, ""); w.Code != 400 {
		t.Fatal("member published a connection")
	}
	if w := call("GET", "/api/admin/users", nil, alice, "", id); w.Code != 403 {
		t.Fatal("personal connection granted administrator role")
	}
	if w := call("POST", "/api/connections/"+id+"/delete", map[string]any{}, alice, csrf, ""); w.Code != 200 {
		t.Fatal("owner could not delete connection")
	}
	if w := call("GET", "/api/catalog", nil, alice, "", id); w.Code != 404 {
		t.Fatal("deleted connection stayed queryable")
	}
}
