package retrieval

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sql-agent/internal/sqlagent"
	"testing"
	"time"
)

func TestFailedNamespacesDoNotPermanentlyDisableNewScopes(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(503) }))
	defer server.Close()
	client := New(Config{Enabled: true, EmbeddingURL: server.URL, Model: "fixture", EmbeddingKey: "fixture", Dimensions: 1, QdrantURL: server.URL, Collection: "fixture", Timeout: time.Second, TopK: 1, RRFK: 60})
	for i := 0; i < 600; i++ {
		response, _ := client.Search(context.Background(), sqlagent.HybridRequest{Scope: fmt.Sprint(i), Kind: "schema", Query: "orders", Documents: []sqlagent.RetrievalDocument{{ID: "orders", Text: "orders"}}, Limit: 1, RemainingTokens: 100})
		if response.Fallback != "qdrant_unavailable" {
			t.Fatal("new namespace stopped reaching provider", i, response.Fallback)
		}
	}
	if calls != 600 {
		t.Fatal("provider not retried for new scopes", calls)
	}
}
