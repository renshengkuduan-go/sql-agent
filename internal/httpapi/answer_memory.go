package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"sql-agent/internal/datasource"
	"sql-agent/internal/identity"
	"sql-agent/internal/service"
)

type answerMemoryInfo struct {
	Hit       bool   `json:"hit"`
	SavedAt   string `json:"saved_at"`
	ExpiresAt string `json:"expires_at"`
}

// The full authorized source set matters: a newly added source may change the
// routing decision even if the previously selected source itself is unchanged.
func (a *API) answerMemoryScope(r *http.Request, p identity.Principal, catalogs []datasource.CatalogSource) (string, error) {
	if a.RoutingStore == nil {
		return "", errors.New("result memory unavailable")
	}
	var parts [][5]string
	for _, source := range catalogs {
		scoped, close, err := a.sourceScope(r, p, source.ID)
		if err != nil {
			return "", err
		}
		if scoped.Service == nil {
			close()
			return "", errors.New("metadata unavailable")
		}
		scope, err := scoped.Service.ResultMemoryScope(r.Context(), p)
		close()
		if err != nil {
			return "", err
		}
		parts = append(parts, [5]string{source.ID, source.Name, source.Database, source.Catalog.Fingerprint(), scope})
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i][0] < parts[j][0] })
	data, err := json.Marshal(parts)
	return string(data), err
}

func memoryInfo(memory service.ResultMemory, hit bool) *answerMemoryInfo {
	return &answerMemoryInfo{Hit: hit, SavedAt: memory.SavedAt.Format("2006-01-02T15:04:05.999999999Z07:00"), ExpiresAt: memory.ExpiresAt.Format("2006-01-02T15:04:05.999999999Z07:00")}
}

func (a *API) saveAnswerMemory(r *http.Request, p identity.Principal, scope, key string, svc *service.Service, result response, memory service.ResultMemory) bool {
	if scope == "" || a.RoutingStore == nil {
		return false
	}
	if err := a.RoutingStore.SaveResultMemory(p, scope, key, memory); err != nil {
		return false
	}
	// Also remember the immediate continuation context, so repeating a question
	// in the same session hits without discarding its earlier business conditions.
	if session, err := svc.Session(r.Context(), p, result.SessionID); err == nil {
		postKey := service.ResultMemoryKey(result.Question, routingHistory(session.Messages))
		if postKey != key {
			_ = a.RoutingStore.SaveResultMemory(p, scope, postKey, memory)
		}
	}
	return true
}
