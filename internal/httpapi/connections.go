package httpapi

import (
	"errors"
	"net/http"
	"sql-agent/internal/datasource"
	"sql-agent/internal/identity"
)

// scope selects a connection only after authenticating its owner or public access.
// Administrator endpoints always use the system's default service and catalog.
func (a *API) scope(r *http.Request, p identity.Principal) (*API, func(), error) {
	id := r.Header.Get("X-Data-Source")
	if id == "" || id == "default" {
		return a, func() {}, nil
	}
	if a.Connections == nil {
		return nil, nil, &publicError{Status: 404, Code: "connection_not_found", Message: "数据库连接不存在或无权访问。"}
	}
	handle, err := a.Connections.Resolve(p, id)
	if err != nil {
		return nil, nil, connectionError(err)
	}
	return &API{Tracer: a.Tracer, Service: handle.Service, AuthFile: a.AuthFile, Limiter: a.Limiter, LoginLimiter: a.LoginLimiter, Users: a.Users, Browser: a.Browser, Connections: a.Connections, SourceCatalog: &handle.Catalog, DataSource: handle.Connection.Name, DatabaseName: handle.Connection.Database, ModelConfigured: a.ModelConfigured}, handle.Close, nil
}

func connectionError(err error) error {
	switch {
	case errors.Is(err, datasource.ErrNotFound):
		return &publicError{Status: 404, Code: "connection_not_found", Message: "数据库连接不存在、已更新或无权访问。"}
	case errors.Is(err, datasource.ErrInvalid):
		return &publicError{Status: 400, Code: "invalid_connection", Message: "请检查连接名称、MySQL 配置及连接数量。公共连接仅允许管理员配置。"}
	default:
		return &publicError{Status: 503, Code: "connection_unavailable", Message: "连接或读取表结构失败，请检查地址、数据库账号和访问权限。"}
	}
}

func (a *API) connectionManager(w http.ResponseWriter) bool {
	if a.Connections != nil {
		return true
	}
	apiError(w, 503, "connections_unavailable", "数据库连接管理尚未配置。", "")
	return false
}

func (a *API) connections(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	if !a.connectionManager(w) {
		return
	}
	items, err := a.Connections.List(p)
	if err != nil {
		handleError(w, connectionError(err), "")
		return
	}
	writeJSON(w, 200, map[string]any{"connections": items, "default_name": a.DataSource, "can_create_public": p.Role == "admin"})
}

func (a *API) saveConnection(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	if !a.connectionManager(w) {
		return
	}
	var input datasource.Change
	if !decode(w, r, &input) {
		return
	}
	item, err := a.Connections.Save(r.Context(), p, r.PathValue("connection"), input)
	if err != nil {
		handleError(w, connectionError(err), "")
		return
	}
	writeJSON(w, 200, map[string]any{"connection": item})
}

func (a *API) testConnection(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	if !a.connectionManager(w) {
		return
	}
	var input datasource.Change
	if !decode(w, r, &input) {
		return
	}
	count, err := a.Connections.Test(r.Context(), p, r.PathValue("connection"), input)
	if err != nil {
		handleError(w, connectionError(err), "")
		return
	}
	writeJSON(w, 200, map[string]any{"table_count": count, "message": "连接成功，已读取数据库表结构。"})
}

func (a *API) deleteConnection(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	if !a.connectionManager(w) {
		return
	}
	var input struct{}
	if !decode(w, r, &input) {
		return
	}
	if err := a.Connections.Delete(p, r.PathValue("connection")); err != nil {
		handleError(w, connectionError(err), "")
		return
	}
	writeJSON(w, 200, map[string]bool{"deleted": true})
}
