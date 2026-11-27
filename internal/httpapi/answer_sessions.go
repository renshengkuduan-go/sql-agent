package httpapi

import (
	"net/http"
	"sort"
	"sql-agent/internal/identity"
	"sql-agent/internal/service"
	"time"
)

func (a *API) answerSessions(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	actor, err := a.resolveIdentity(r)
	if err != nil {
		handleError(w, err, "")
		return
	}
	if !actor.AgentAccess {
		apiError(w, 403, "agent_forbidden", "此账号尚未获得查询使用权限。", "")
		return
	}
	type item struct {
		service.SessionSummary
		SourceID string `json:"source_id"`
	}
	result := []item{}
	if a.RoutingStore != nil {
		if sessions, err := a.RoutingStore.ListSessions(r.Context(), p, service.RoutingScope, time.Now()); err == nil {
			for _, session := range sessions {
				result = append(result, item{session, "default"})
			}
		}
	}
	catalogs, _ := a.authorizedCatalogs(r, p)
	for _, source := range catalogs {
		scoped, close, err := a.sourceScope(r, p, source.ID)
		if err != nil {
			continue
		}
		if scoped.Service != nil && scoped.Service.Engine != nil {
			sessions, err := scoped.Service.Sessions(r.Context(), p)
			if err == nil {
				for _, session := range sessions {
					result = append(result, item{session, source.ID})
				}
			}
		}
		close()
	}
	sort.Slice(result, func(i, j int) bool { return result[i].UpdatedAt.After(result[j].UpdatedAt) })
	if len(result) > 50 {
		result = result[:50]
	}
	writeJSON(w, 200, map[string]any{"sessions": result})
}
