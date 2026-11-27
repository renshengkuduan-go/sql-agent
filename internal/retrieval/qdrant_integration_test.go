package retrieval

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
	"time"
)

// This probe uses a real Qdrant but deterministic local embeddings. It verifies
// the storage protocol and access boundaries, not provider semantic quality.
func TestRealQdrantIndexQueryAndVersionFilter(t *testing.T) {
	endpoint := os.Getenv("QDRANT_TEST_URL")
	if endpoint == "" {
		t.Skip("set QDRANT_TEST_URL for real Qdrant protocol check")
	}
	embeddings := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Fatal("invalid embedding payload")
		}
		data := []map[string]any{}
		for i, text := range body.Input {
			v := []float64{0, 1, 0}
			if strings.Contains(text, "离职") || strings.Contains(text, "不在公司") {
				v = []float64{1, 0, 0}
			}
			data = append(data, map[string]any{"index": i, "embedding": v})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]int{"total_tokens": len(body.Input) * 3}})
	}))
	defer embeddings.Close()
	collection := "sql_agent_protocol_test_" + time.Now().UTC().Format("20060102_150405_000000")
	cfg := Config{Enabled: true, EmbeddingURL: embeddings.URL, EmbeddingKey: "local-fixture", Model: "fixture", Dimensions: 3, QdrantURL: endpoint, Collection: collection, Timeout: 5 * time.Second, TopK: 5, RRFK: 60, MinScore: 0.5}
	client := New(cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := client.request(ctx, http.MethodDelete, "/collections/"+collection, nil, nil); err != nil {
			t.Log("test collection cleanup unavailable")
		}
	})
	query := sqlagent.HybridRequest{Scope: "alice-version1", Kind: "schema", Query: "已经不在公司的人", Documents: []sqlagent.RetrievalDocument{{ID: "employees", Text: "离职员工"}, {ID: "inventory", Text: "库存数量"}}, Limit: 2, RemainingTokens: 2000}
	first, err := client.Search(context.Background(), query)
	if err != nil || first.Mode != "hybrid" || len(first.IDs) != 1 || first.IDs[0] != "employees" || first.Indexed != 2 {
		t.Fatal("real Qdrant recall failed", first, err)
	}
	again, err := client.Search(context.Background(), query)
	if err != nil || again.Indexed != 0 || again.TokenCharge != 0 {
		t.Fatal("real Qdrant index cache failed", again, err)
	}
	query.Scope = "bob-version1"
	bob, err := client.Search(context.Background(), query)
	if err != nil || bob.Indexed != 2 {
		t.Fatal("real Qdrant user boundary failed", bob, err)
	}
	query.Scope = "alice-version1"
	query.Documents = query.Documents[1:]
	revoked, err := client.Search(context.Background(), query)
	if err != nil || len(revoked.IDs) != 0 {
		t.Fatal("revoked candidate remained accessible", revoked, err)
	}
	query.Scope = "alice-version2"
	query.Documents = []sqlagent.RetrievalDocument{{ID: "employees", Text: "在职员工"}}
	changed, err := client.Search(context.Background(), query)
	if err != nil || len(changed.IDs) != 0 || changed.Indexed != 1 {
		t.Fatal("changed candidate reused stale vector", changed, err)
	}
	t.Log("real Qdrant cold/warm indexing, query filters, principal isolation and stale-document exclusion passed; embeddings are local fixtures")
}
