package httpapi

import (
	"context"
	"crypto/sha256"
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
	"time"
)

func TestBrowserLoginAuthorizationCSRFAndRevocation(t *testing.T) {
	directory := t.TempDir()
	users := &identity.UserStore{Path: filepath.Join(directory, "accounts", "users.json")}
	loginPath := filepath.Join(directory, "login.txt")
	if err := users.Bootstrap(loginPath); err != nil {
		t.Fatal(err)
	}
	note, _ := os.ReadFile(loginPath)
	password := strings.TrimSpace(strings.SplitN(string(note), "password=", 2)[1])
	for _, input := range []identity.UserChange{
		{Username: "analyst", DisplayName: "分析师", Role: "user", Enabled: true, AgentAccess: true, Password: "analyst-password-123"},
		{Username: "restricted", DisplayName: "受限成员", Role: "viewer", Enabled: true, AgentAccess: false, Password: "restricted-password-123"},
	} {
		if _, err := users.Change(input, true); err != nil {
			t.Fatal(err)
		}
	}
	catalog := sqlagent.Catalog{Version: "1", Tables: []sqlagent.Table{{Name: "orders", AllowedRoles: []string{"admin"}, Columns: []sqlagent.Column{{Name: "id"}}}}}
	catalogPath := filepath.Join(directory, "catalog.json")
	data, _ := json.Marshal(catalog)
	if err := os.WriteFile(catalogPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := service.NewStore(filepath.Join(directory, "reviews"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := &service.Service{Store: store, Engine: func(context.Context) (sqlagent.Engine, error) {
		current, err := sqlagent.LoadCatalog(catalogPath)
		return sqlagent.Engine{Catalog: current, Generate: func(_ context.Context, system, input string) (string, error) {
			if system == sqlagent.SelectionPrompt {
				return `{"status":"ready","tables":[{"table":"orders","columns":["id"],"purpose":"记录数"}]}`, nil
			}
			return "SELECT COUNT(id) AS total FROM orders", nil
		}, Executor: func(context.Context, string) (string, error) { return `[{"total":1}]`, nil }}, err
	}}
	handler := New(svc, filepath.Join(directory, "unused-keys.json"), Options{UsersFile: users.Path, CatalogFile: catalogPath, DataSource: "business", ModelConfigured: true, RequestsPerMinute: 100})
	call := func(method, path, body string, cookie *http.Cookie, csrf string) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var result map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &result)
		return w, result
	}
	login := func(username, password string) (*http.Cookie, string, map[string]any) {
		t.Helper()
		data, _ := json.Marshal(map[string]string{"username": username, "password": password})
		w, result := call("POST", "/api/auth/login", string(data), nil, "")
		if w.Code != 200 {
			t.Fatalf("login failed: %d %s", w.Code, w.Body.String())
		}
		cookie := w.Result().Cookies()[0]
		if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
			t.Fatal("login cookie is not protected")
		}
		return cookie, result["csrf_token"].(string), result
	}
	if w, _ := call("POST", "/api/queries", `{"question":"记录数"}`, nil, ""); w.Code != 401 {
		t.Fatal("anonymous query accepted")
	}
	if w, _ := call("POST", "/api/auth/login", `{"username":"admin","password":"wrong"}`, nil, ""); w.Code != 401 {
		t.Fatal("wrong password accepted")
	}
	adminCookie, adminCSRF, adminInfo := login("admin", password)
	if !adminInfo["permissions"].(map[string]any)["manage_users"].(bool) {
		t.Fatal("admin permissions missing")
	}
	if w, _ := call("POST", "/api/queries", `{"question":"记录数"}`, adminCookie, ""); w.Code != 403 {
		t.Fatal("cookie request skipped CSRF check")
	}
	readerCookie, readerCSRF, readerInfo := login("analyst", "analyst-password-123")
	if readerInfo["permissions"].(map[string]any)["use_agent"] != false {
		t.Fatal("unassigned table permission accepted")
	}
	if w, _ := call("GET", "/api/admin/users", "", readerCookie, ""); w.Code != 403 {
		t.Fatal("non-admin read account list")
	}
	if w, _ := call("POST", "/api/queries", `{"question":"记录数"}`, readerCookie, readerCSRF); w.Code != 403 {
		t.Fatal("reader queried an unauthorized schema")
	}
	if w, _ := call("POST", "/api/admin/catalog/orders", `{"allowed_roles":["admin","user"]}`, adminCookie, adminCSRF); w.Code != 200 {
		t.Fatal("admin could not assign table permissions")
	}
	if w, result := call("GET", "/api/auth/me", "", readerCookie, ""); w.Code != 200 || result["permissions"].(map[string]any)["use_agent"] != true {
		t.Fatal("grant was not effective for existing login")
	}
	w, review := call("POST", "/api/queries", `{"question":"记录数"}`, readerCookie, readerCSRF)
	if w.Code != 201 || review["status"] != "need_approval" {
		t.Fatal("authorized cookie query failed")
	}
	if w, _ := call("POST", "/api/admin/catalog/orders", `{"allowed_roles":["admin"]}`, adminCookie, adminCSRF); w.Code != 200 {
		t.Fatal("permission revocation failed")
	}
	if w, _ := call("POST", "/api/queries/"+review["query_id"].(string)+"/approve", `{"decision":"YES"}`, readerCookie, readerCSRF); w.Code != 403 {
		t.Fatal("revoked table permission reused approval")
	}
	restrictedCookie, restrictedCSRF, _ := login("restricted", "restricted-password-123")
	if w, _ := call("POST", "/api/queries", `{"question":"记录数"}`, restrictedCookie, restrictedCSRF); w.Code != 403 {
		t.Fatal("account without Agent grant used the Agent")
	}
	if w, result := call("GET", "/api/admin/users", "", adminCookie, ""); w.Code != 200 || strings.Contains(w.Body.String(), "password_hash") || result["users"] == nil {
		t.Fatal("account list leaked credential material")
	}
	if w, _ := call("POST", "/api/admin/users/analyst", `{"username":"analyst","display_name":"分析师","role":"user","enabled":false,"agent_access":true}`, adminCookie, adminCSRF); w.Code != 200 {
		t.Fatal("disable failed")
	}
	if w, _ := call("GET", "/api/auth/me", "", readerCookie, ""); w.Code != 401 {
		t.Fatal("disabled login remained active")
	}
	if w, _ := call("POST", "/api/admin/users/admin", `{"username":"admin","display_name":"管理员","role":"admin","enabled":false,"agent_access":true}`, adminCookie, adminCSRF); w.Code != 409 {
		t.Fatal("last admin could be disabled")
	}
	if _, err := users.Change(identity.UserChange{Username: "restricted", DisplayName: "受限成员", Role: "viewer", Enabled: true, AgentAccess: false, Password: "reset-restricted-456"}, false); err != nil {
		t.Fatal(err)
	}
	if w, _ := call("GET", "/api/auth/me", "", restrictedCookie, ""); w.Code != 401 {
		t.Fatal("password reset did not revoke existing session")
	}
	if w, _ := call("POST", "/api/auth/logout", `{}`, adminCookie, adminCSRF); w.Code != 200 {
		t.Fatal("logout failed")
	}
	if w, _ := call("GET", "/api/auth/me", "", adminCookie, ""); w.Code != 401 {
		t.Fatal("logged-out session could be replayed")
	}
}

func TestLoginOriginAndSessionExpiry(t *testing.T) {
	api := &API{Browser: &browserAuth{sessions: map[[32]byte]browserSession{}}, Users: &identity.UserStore{}}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "http://localhost:8081/api/auth/login", nil)
	r.Header.Set("Origin", "https://attacker.example")
	api.login(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin login accepted")
	}
	// An expired token is rejected before touching the credential file.
	token := strings.Repeat("a", 64)
	key := sha256.Sum256([]byte(token))
	api.Browser.sessions[key] = browserSession{Expires: time.Now().Add(-time.Second)}
	r = httptest.NewRequest("GET", "/api/auth/me", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	if _, err := api.resolveIdentity(r); err == nil {
		t.Fatal("expired browser session accepted")
	}
}
