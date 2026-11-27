package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sql-agent/internal/identity"
)

func (a *API) schema(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	catalog, err := a.catalog(r.Context())
	if err != nil {
		apiError(w, 503, "catalog_unavailable", "数据目录暂时不可用。", "")
		return
	}
	writeJSON(w, 200, catalog.ForRole(p.Role))
}

func (a *API) adminSchema(w http.ResponseWriter, r *http.Request, _ identity.Principal) {
	catalog, err := a.catalog(r.Context())
	if err != nil {
		apiError(w, 503, "catalog_unavailable", "请先导入业务数据库的表结构。", "")
		return
	}
	writeJSON(w, 200, catalog)
}

var roleName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func (a *API) saveSchema(w http.ResponseWriter, r *http.Request, _ identity.Principal) {
	var input struct {
		AllowedRoles []string `json:"allowed_roles"`
	}
	if !decode(w, r, &input) {
		return
	}
	if len(input.AllowedRoles) > 16 {
		apiError(w, 400, "invalid_roles", "每张表最多配置 16 个角色。", "")
		return
	}
	seen := map[string]bool{}
	for _, role := range input.AllowedRoles {
		if !roleName.MatchString(role) || seen[role] {
			apiError(w, 400, "invalid_roles", "角色名称无效或重复。", "")
			return
		}
		seen[role] = true
	}
	if a.CatalogFile == "" {
		apiError(w, 503, "catalog_unavailable", "数据目录尚未配置。", "")
		return
	}
	a.policyMu.Lock()
	defer a.policyMu.Unlock()
	catalog, err := a.catalog(r.Context())
	if err != nil {
		apiError(w, 503, "catalog_unavailable", "数据目录暂时不可用。", "")
		return
	}
	index := -1
	for i, table := range catalog.Tables {
		if table.Name == r.PathValue("table") {
			index = i
			break
		}
	}
	if index < 0 {
		apiError(w, 404, "table_not_found", "数据表不存在。", "")
		return
	}
	catalog.Tables[index].AllowedRoles = input.AllowedRoles
	data, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		apiError(w, 503, "catalog_unavailable", "数据权限保存失败。", "")
		return
	}
	file, err := os.CreateTemp(filepath.Dir(a.CatalogFile), ".catalog-*")
	if err != nil {
		apiError(w, 503, "catalog_unavailable", "数据权限保存失败。", "")
		return
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	syncErr, closeErr := file.Sync(), file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil || os.Rename(file.Name(), a.CatalogFile) != nil {
		apiError(w, 503, "catalog_unavailable", "数据权限保存失败。", "")
		return
	}
	writeJSON(w, 200, map[string]any{"table": catalog.Tables[index], "message": "数据权限已更新，已有查询需重新生成和审批。"})
}

func (a *API) sessions(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	items, err := a.Service.Sessions(r.Context(), p)
	if err != nil {
		handleError(w, err, "")
		return
	}
	writeJSON(w, 200, map[string]any{"sessions": items})
}
