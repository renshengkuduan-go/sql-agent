package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sql-agent/internal/identity"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/telemetry"
	"strings"
	"sync"
	"time"
)

const sessionCookie = "sql_agent_session"

type browserSession struct {
	UserID       string
	PasswordHash string
	CSRF         string
	Expires      time.Time
}

type browserAuth struct {
	mu       sync.Mutex
	sessions map[[32]byte]browserSession
	secure   bool
}

type actor struct {
	Principal   identity.Principal
	User        identity.User
	AgentAccess bool
	CSRF        string
}

func (a *API) resolveIdentity(r *http.Request) (actor, error) {
	if authorization := r.Header.Get("Authorization"); authorization != "" {
		fields := strings.Fields(authorization)
		if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
			return actor{}, &publicError{Status: 401, Code: "unauthorized", Message: "请先登录。"}
		}
		keys, err := identity.Read(a.AuthFile)
		if err != nil {
			return actor{}, &publicError{Status: 503, Code: "auth_unavailable", Message: "身份服务配置不可用。"}
		}
		p, ok := keys.Authenticate(fields[1])
		if !ok {
			return actor{}, &publicError{Status: 401, Code: "unauthorized", Message: "API 令牌无效。"}
		}
		user := identity.User{ID: p.Subject, Username: p.Subject, DisplayName: p.Subject, Role: p.Role, Enabled: true, AgentAccess: true}
		if a.Users.Path != "" {
			users, err := a.Users.Read()
			if err != nil {
				return actor{}, &publicError{Status: 503, Code: "auth_unavailable", Message: "账号服务配置不可用。"}
			}
			for _, account := range users {
				if account.ID == p.Subject {
					if !account.Enabled {
						return actor{}, &publicError{Status: 401, Code: "unauthorized", Message: "账号已停用。"}
					}
					user, p = account.User, account.Principal()
					break
				}
			}
		}
		return actor{Principal: p, User: user, AgentAccess: user.AgentAccess}, nil
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || len(cookie.Value) != 64 {
		return actor{}, &publicError{Status: 401, Code: "unauthorized", Message: "请先登录。"}
	}
	hash := sha256.Sum256([]byte(cookie.Value))
	a.Browser.mu.Lock()
	session, ok := a.Browser.sessions[hash]
	if ok && !time.Now().Before(session.Expires) {
		delete(a.Browser.sessions, hash)
		ok = false
	}
	a.Browser.mu.Unlock()
	if !ok {
		return actor{}, &publicError{Status: 401, Code: "session_expired", Message: "登录已过期，请重新登录。"}
	}
	users, err := a.Users.Read()
	if err != nil {
		return actor{}, &publicError{Status: 503, Code: "auth_unavailable", Message: "账号服务暂时不可用。"}
	}
	for _, user := range users {
		if user.ID != session.UserID {
			continue
		}
		if !user.Enabled || user.PasswordHash != session.PasswordHash {
			break
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			if !sameOrigin(r) || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(session.CSRF)) != 1 {
				return actor{}, &publicError{Status: 403, Code: "csrf_failed", Message: "请求校验失败，请刷新页面后重试。"}
			}
		}
		return actor{Principal: user.Principal(), User: user.User, AgentAccess: user.AgentAccess, CSRF: session.CSRF}, nil
	}
	return actor{}, &publicError{Status: 401, Code: "session_revoked", Message: "账号或登录凭证已变更，请重新登录。"}
}

func sameOrigin(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host == r.Host
}

func (a *API) issueSession(w http.ResponseWriter, user identity.StoredUser) (string, error) {
	token, err := identity.RandomToken()
	if err != nil {
		return "", err
	}
	csrf, err := identity.RandomToken()
	if err != nil {
		return "", err
	}
	expires := time.Now().Add(12 * time.Hour)
	a.Browser.mu.Lock()
	defer a.Browser.mu.Unlock()
	for key, session := range a.Browser.sessions {
		if !time.Now().Before(session.Expires) {
			delete(a.Browser.sessions, key)
		}
	}
	if len(a.Browser.sessions) >= 2000 {
		return "", errors.New("browser session capacity reached")
	}
	a.Browser.sessions[sha256.Sum256([]byte(token))] = browserSession{UserID: user.ID, PasswordHash: user.PasswordHash, CSRF: csrf, Expires: expires}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: a.Browser.secure, SameSite: http.SameSiteStrictMode, Expires: expires, MaxAge: 12 * 60 * 60})
	return csrf, nil
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	release, ok := a.limitAuthAttempt(w, r, "login_limit")
	if !ok {
		return
	}
	defer release()
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decode(w, r, &input) {
		return
	}
	if len(input.Username) > 128 || len(input.Password) > 72 || len(input.Password) < 1 {
		apiError(w, 401, "login_failed", "用户名或密码错误。", "")
		return
	}
	user, valid, err := a.Users.Authenticate(strings.TrimSpace(input.Username), input.Password)
	if err != nil {
		apiError(w, 503, "auth_unavailable", "账号尚未初始化，请联系管理员。", "")
		return
	}
	if !valid {
		apiError(w, 401, "login_failed", "用户名或密码错误，或账号已停用。", "")
		return
	}
	csrf, err := a.issueSession(w, user)
	if err != nil {
		apiError(w, 503, "auth_unavailable", "登录服务暂时不可用。", "")
		return
	}
	writeJSON(w, 200, a.accountView(r.Context(), actor{User: user.User, Principal: user.Principal(), AgentAccess: user.AgentAccess, CSRF: csrf}))
}

func (a *API) limitAuthAttempt(w http.ResponseWriter, r *http.Request, code string) (func(), bool) {
	if !sameOrigin(r) {
		apiError(w, 403, "origin_rejected", "请求来源不受支持。", "")
		return nil, false
	}
	address, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		address = r.RemoteAddr
	}
	release, ok := a.LoginLimiter.acquire(address)
	if !ok {
		w.Header().Set("Retry-After", "60")
		apiError(w, 429, code, "尝试次数过多，请稍后重试。", "")
		return nil, false
	}
	return release, true
}

func (a *API) register(w http.ResponseWriter, r *http.Request) {
	release, ok := a.limitAuthAttempt(w, r, "registration_limit")
	if !ok {
		return
	}
	defer release()
	var input struct {
		Username        string `json:"username"`
		DisplayName     string `json:"display_name"`
		Password        string `json:"password"`
		ConfirmPassword string `json:"confirm_password"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Password != input.ConfirmPassword {
		apiError(w, 400, "password_mismatch", "两次输入的密码不一致。", "")
		return
	}
	if len([]rune(input.Password)) < 12 || len(input.Password) > 72 {
		apiError(w, 400, "invalid_password", "密码至少需要 12 个字符，且总长度不能超过 72 字节。", "")
		return
	}
	user, err := a.Users.Register(strings.TrimSpace(input.Username), strings.TrimSpace(input.DisplayName), input.Password)
	if err != nil {
		switch {
		case errors.Is(err, identity.ErrUserExists):
			apiError(w, 409, "username_exists", "该用户名已被使用，请换一个用户名。", "")
		case errors.Is(err, identity.ErrUserCapacity):
			apiError(w, 503, "registration_unavailable", "暂时无法注册，请联系管理员。", "")
		case errors.Is(err, identity.ErrInvalidUser):
			apiError(w, 400, "invalid_account", "请填写有效的用户名、显示名称和密码。", "")
		default:
			apiError(w, 503, "auth_unavailable", "账号服务暂时不可用，请联系管理员。", "")
		}
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user": user, "message": "注册成功，请登录并添加你的数据库连接。"})
}

func (a *API) accountView(ctx context.Context, actor actor) map[string]any {
	catalog, err := a.catalog(ctx)
	tables := catalog.ForRole(actor.Principal.Role).Tables
	canUse := actor.AgentAccess && err == nil && len(tables) > 0
	authorizedTables := len(tables)
	if !actor.AgentAccess {
		authorizedTables = 0
	}
	return map[string]any{"user": actor.User, "csrf_token": actor.CSRF, "permissions": map[string]bool{"use_agent": canUse, "discover_data": actor.AgentAccess, "manage_connections": a.Connections != nil, "manage_users": actor.Principal.Role == "admin", "manage_schema": actor.Principal.Role == "admin"}, "authorized_tables": authorizedTables, "data_source": a.DataSource, "model_configured": a.ModelConfigured}
}

func (a *API) catalog(ctx context.Context) (sqlagent.Catalog, error) {
	if a.SourceCatalog != nil {
		return *a.SourceCatalog, nil
	}
	if a.CatalogFile != "" {
		return sqlagent.LoadCatalog(a.CatalogFile)
	}
	engine, err := a.Service.Engine(ctx)
	return engine.Catalog, err
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	actor, err := a.resolveIdentity(r)
	if err != nil {
		handleError(w, err, "")
		return
	}
	scoped, close, err := a.scope(r, actor.Principal)
	if err != nil {
		handleError(w, err, "")
		return
	}
	defer close()
	writeJSON(w, 200, scoped.accountView(r.Context(), actor))
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	if _, err := a.resolveIdentity(r); err != nil {
		handleError(w, err, "")
		return
	}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		a.Browser.mu.Lock()
		delete(a.Browser.sessions, sha256.Sum256([]byte(cookie.Value)))
		a.Browser.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", HttpOnly: true, Secure: a.Browser.secure, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	writeJSON(w, 200, map[string]bool{"logged_out": true})
}

func (a *API) admin(next func(*API, http.ResponseWriter, *http.Request, identity.Principal)) http.HandlerFunc {
	return a.authorize(next, false, true)
}

func (a *API) authorize(next func(*API, http.ResponseWriter, *http.Request, identity.Principal), agent, admin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, err := a.resolveIdentity(r)
		if err != nil {
			handleError(w, err, "")
			return
		}
		if admin && actor.Principal.Role != "admin" {
			apiError(w, 403, "admin_required", "此功能仅限管理员使用。", "")
			return
		}
		if agent && !actor.AgentAccess {
			apiError(w, 403, "agent_forbidden", "此账号尚未获得 SQL Agent 使用权限。", "")
			return
		}
		scoped := a
		if agent {
			var close func()
			scoped, close, err = a.scope(r, actor.Principal)
			if err != nil {
				handleError(w, err, "")
				return
			}
			defer close()
		}
		if agent && (scoped.CatalogFile != "" || scoped.SourceCatalog != nil) {
			catalog, err := scoped.catalog(r.Context())
			if err != nil {
				apiError(w, 503, "catalog_unavailable", "数据目录暂时不可用。", "")
				return
			}
			if len(catalog.ForRole(actor.Principal.Role).Tables) == 0 {
				apiError(w, 403, "no_authorized_schema", "当前账号尚未分配可查询的数据表。", "")
				return
			}
		}
		if r.Method == "POST" || r.Method == "PUT" {
			release, allowed := a.Limiter.acquire(actor.Principal.Subject)
			if !allowed {
				w.Header().Set("Retry-After", "60")
				apiError(w, 429, "request_limit", "请求频率或并发已达上限，请稍后再试。", "")
				return
			}
			defer release()
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		ctx = telemetry.WithTracer(ctx, a.Tracer)
		ctx, span := telemetry.Start(ctx, "sql_agent.request", "chain", map[string]any{"method": r.Method, "route": r.Pattern, "actor_hash": telemetry.Hash(actor.Principal.Subject)})
		observed := &monitoredWriter{ResponseWriter: w}
		defer func() {
			status := observed.status
			if status == 0 {
				status = http.StatusOK
			}
			var err error
			if status >= 400 {
				err = errors.New("http_request_failed")
			}
			span.End(map[string]any{"completed": true, "http_status": status}, err)
		}()
		next(scoped, observed, r.WithContext(ctx), actor.Principal)
	}
}

func (a *API) users(w http.ResponseWriter, r *http.Request, _ identity.Principal) {
	stored, err := a.Users.Read()
	if err != nil {
		apiError(w, 503, "auth_unavailable", "账号服务暂时不可用。", "")
		return
	}
	users := make([]identity.User, 0, len(stored))
	for _, user := range stored {
		users = append(users, user.User)
	}
	writeJSON(w, 200, map[string]any{"users": users})
}

func (a *API) saveUser(w http.ResponseWriter, r *http.Request, _ identity.Principal) {
	var input identity.UserChange
	if !decode(w, r, &input) {
		return
	}
	create := r.PathValue("username") == ""
	if !create && input.Username != r.PathValue("username") {
		apiError(w, 400, "invalid_account", "账号标识不一致。", "")
		return
	}
	user, err := a.Users.Change(input, create)
	if err != nil {
		switch {
		case errors.Is(err, identity.ErrUserConflict):
			apiError(w, 409, "account_conflict", "账号已存在，或此操作会停用最后一个管理员。", "")
		case errors.Is(err, identity.ErrInvalidUser):
			apiError(w, 400, "invalid_account", "请填写有效账号、角色和 12–72 字节的密码。", "")
		default:
			apiError(w, 503, "auth_unavailable", "账号保存失败。", "")
		}
		return
	}
	writeJSON(w, 200, map[string]any{"user": user})
}
