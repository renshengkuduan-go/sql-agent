package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
)

func registrationFixture(t *testing.T) (http.Handler, *identity.UserStore) {
	t.Helper()
	root := t.TempDir()
	users := &identity.UserStore{Path: filepath.Join(root, "users.json")}
	if err := users.Bootstrap(filepath.Join(root, "login.txt")); err != nil {
		t.Fatal(err)
	}
	catalog := sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: "orders", AllowedRoles: []string{"admin"}, Columns: []sqlagent.Column{{Name: "id"}}}}}
	data, _ := json.Marshal(catalog)
	catalogPath := filepath.Join(root, "catalog.json")
	if err := os.WriteFile(catalogPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	svc := &service.Service{Engine: func(context.Context) (sqlagent.Engine, error) { return sqlagent.Engine{Catalog: catalog}, nil }}
	return New(svc, "", Options{UsersFile: users.Path, CatalogFile: catalogPath, ModelConfigured: true}), users
}

func TestPublicRegistrationEnablesAgentWithoutGrantingSystemOrPublicDataAccess(t *testing.T) {
	handler, users := registrationFixture(t)
	password := "registration-password-123"
	valid := map[string]any{"username": "new-user", "display_name": "新用户", "password": password, "confirm_password": password}
	call := func(path string, body any, cookie *http.Cookie, csrf string) *httptest.ResponseRecorder {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", path, strings.NewReader(string(data)))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	for _, change := range []map[string]any{
		{"confirm_password": "different-password"},
		{"password": "short", "confirm_password": "short"},
		{"display_name": " "},
		{"username": "../invalid/name"},
		{"role": "admin", "agent_access": true, "enabled": true},
	} {
		input := map[string]any{}
		for key, value := range valid {
			input[key] = value
		}
		for key, value := range change {
			input[key] = value
		}
		if w := call("/api/auth/register", input, nil, ""); w.Code != 400 {
			t.Fatalf("invalid signup accepted: %d %s", w.Code, w.Body.String())
		}
	}
	before, _ := users.Read()
	if len(before) != 1 {
		t.Fatal("invalid signup changed account store")
	}
	w := call("/api/auth/register", valid, nil, "")
	if w.Code != 201 || len(w.Result().Cookies()) != 0 || strings.Contains(w.Body.String(), "password_hash") || strings.Contains(w.Body.String(), password) {
		t.Fatalf("unsafe signup response: %d %s", w.Code, w.Body.String())
	}
	var signup struct {
		User identity.User `json:"user"`
	}
	if json.Unmarshal(w.Body.Bytes(), &signup) != nil || signup.User.Role != "user" || !signup.User.AgentAccess || !signup.User.Enabled || signup.User.ID == "local-admin" {
		t.Fatal("public signup granted privileged identity")
	}
	stored, validLogin, err := users.Authenticate("new-user", password)
	if err != nil || !validLogin {
		t.Fatal("registered account cannot authenticate")
	}
	if w := call("/api/auth/register", valid, nil, ""); w.Code != 409 || !strings.Contains(w.Body.String(), "username_exists") {
		t.Fatal("duplicate signup did not return a conflict")
	}
	after, _, _ := users.Authenticate("new-user", password)
	if after.ID != stored.ID || after.PasswordHash != stored.PasswordHash {
		t.Fatal("duplicate signup replaced account credentials")
	}
	w = call("/api/auth/login", map[string]string{"username": "new-user", "password": password}, nil, "")
	if w.Code != 200 {
		t.Fatalf("registered account login failed: %s", w.Body.String())
	}
	var logged struct {
		CSRF        string          `json:"csrf_token"`
		Permissions map[string]bool `json:"permissions"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &logged)
	if logged.Permissions["use_agent"] || logged.Permissions["manage_users"] || logged.Permissions["manage_schema"] {
		t.Fatal("new account bypassed administrator grants")
	}
	cookie := w.Result().Cookies()[0]
	if w := call("/api/queries", map[string]string{"question": "订单数量"}, cookie, logged.CSRF); w.Code != 403 || !strings.Contains(w.Body.String(), "no_authorized_schema") {
		t.Fatal("registered account bypassed public schema authorization")
	}
	req := httptest.NewRequest("GET", "/api/admin/users", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal("registered account accessed account management")
	}
}

func TestRegistrationRejectsCrossOriginAndSharesAuthRateLimit(t *testing.T) {
	handler, _ := registrationFixture(t)
	request := func(origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://localhost:8081/api/auth/register", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	if w := request("https://attacker.example"); w.Code != 403 {
		t.Fatal("cross-origin signup accepted")
	}
	for i := 0; i < 10; i++ {
		if w := request(""); w.Code != 400 {
			t.Fatalf("unexpected registration validation response: %d", w.Code)
		}
	}
	w := request("")
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatal("registration attempts were not limited")
	}
}
