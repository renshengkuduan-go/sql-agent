package runtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sql-agent/internal/config"
	"sql-agent/internal/sqlagent"
	"testing"
	"time"
)

func TestConnectionRouterNeedsNoDatabaseConfigurationOrMCP(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"route","type":"function","function":{"name":"route_question","arguments":"{\"decision\":\"route\",\"source_id\":\"a\",\"question\":\"订单数\",\"clarification\":\"\",\"tables\":[\"orders\"]}"}}]},"finish_reason":"tool_calls"}],"usage":{"total_tokens":10}}`))
	}))
	defer server.Close()
	cfg := runtimeConfig(t)
	cfg.RetrievalJudge, cfg.JudgeURL, cfg.JudgeName, cfg.JudgeTimeout = true, server.URL, "fixture", time.Second
	cfg.MySQL = config.MySQLConfig{} // A full Runtime would reject this configuration.
	catalog := sqlagent.Catalog{Version: "fixture", Tables: []sqlagent.Table{{Name: "orders", AllowedRoles: []string{"user"}, Columns: []sqlagent.Column{{Name: "id"}}}}}
	svc, close, err := ConnectionService(cfg, catalog, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer close()
	router, err := svc.Router(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	route, err := router.RouteSources(context.Background(), "订单数", nil, []sqlagent.RoutingSource{{ID: "a", Catalog: catalog}, {ID: "b", Catalog: catalog}})
	if err != nil || calls != 1 || route.SourceID != "a" {
		t.Fatal("routing depended on database runtime", route, err)
	}
}
