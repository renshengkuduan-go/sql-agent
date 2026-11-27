package retrieval

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"sql-agent/internal/sqlagent"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDenseRecallIndexCacheIsolationAndRevokedCandidates(t *testing.T) {
	type point struct {
		ID      string            `json:"id"`
		Vector  []float64         `json:"vector"`
		Payload map[string]string `json:"payload"`
	}
	var mu sync.Mutex
	points := map[string]point{}
	created := false
	embeddingCalls := 0
	badDimensions := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/v1/embeddings":
			if r.Header.Get("Authorization") != "Bearer embedding-secret" {
				t.Error("missing embedding authentication")
			}
			embeddingCalls++
			var body struct {
				Input      []string `json:"input"`
				Dimensions int      `json:"dimensions"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Dimensions != 3 {
				t.Error("bad embedding request")
			}
			data := []map[string]any{}
			for i, text := range body.Input {
				v := []float64{0, 1, 0}
				if strings.Contains(text, "离职") || strings.Contains(text, "不在公司") {
					v = []float64{1, 0, 0}
				}
				if badDimensions {
					v = v[:2]
				}
				data = append(data, map[string]any{"index": i, "embedding": v})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]int{"total_tokens": len(body.Input) * 3}})
		case r.URL.Path == "/collections/test" && r.Method == http.MethodGet:
			if !created {
				w.WriteHeader(404)
				return
			}
			_, _ = w.Write([]byte(`{"result":{"config":{"params":{"vectors":{"size":3,"distance":"Cosine"}}}}}`))
		case r.URL.Path == "/collections/test" && r.Method == http.MethodPut:
			created = true
			_, _ = w.Write([]byte(`{"result":true}`))
		case r.URL.Path == "/collections/test/points" && r.Method == http.MethodPost:
			var body struct {
				IDs []string `json:"ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			result := []map[string]string{}
			for _, id := range body.IDs {
				if _, ok := points[id]; ok {
					result = append(result, map[string]string{"id": id})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
		case r.URL.Path == "/collections/test/points" && r.Method == http.MethodPut:
			var body struct {
				Points []point `json:"points"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, p := range body.Points {
				if !ValidPointID(p.ID) || len(p.Payload) != 4 {
					t.Error("point payload contains unexpected content")
				}
				points[p.ID] = p
			}
			_, _ = w.Write([]byte(`{"result":{"status":"completed"}}`))
		case r.URL.Path == "/collections/test/points/query":
			var body struct {
				Query  []float64 `json:"query"`
				Filter struct {
					Must []struct {
						Key   string `json:"key"`
						Match struct {
							Value string   `json:"value"`
							Any   []string `json:"any"`
						} `json:"match"`
					} `json:"must"`
				} `json:"filter"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			namespace, kind := "", ""
			keys := map[string]bool{}
			for _, filter := range body.Filter.Must {
				switch filter.Key {
				case "namespace":
					namespace = filter.Match.Value
				case "kind":
					kind = filter.Match.Value
				case "doc_key":
					for _, key := range filter.Match.Any {
						keys[key] = true
					}
				}
			}
			if namespace == "" || kind == "" || len(keys) == 0 {
				t.Error("authorization/version filters missing")
			}
			result := []map[string]any{}
			for _, p := range points {
				if p.Payload["namespace"] != namespace || p.Payload["kind"] != kind || !keys[p.Payload["doc_key"]] {
					continue
				}
				score := float64(0)
				for i, v := range p.Vector {
					score += v * body.Query[i]
				}
				if score > 0 {
					result = append(result, map[string]any{"id": p.ID, "score": score, "payload": p.Payload})
				}
			}
			// A foreign server payload must never become a model-context document.
			result = append(result, map[string]any{"id": "00000000-0000-0000-0000-000000000000", "score": 1, "payload": map[string]string{"doc_id": "foreign-secret"}})
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": result}})
		default:
			t.Error("unexpected vector endpoint", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := Config{Enabled: true, EmbeddingURL: server.URL + "/v1", Model: "fixture-embedding", EmbeddingKey: "embedding-secret", Dimensions: 3, QdrantURL: server.URL, Collection: "test", Timeout: time.Second, TopK: 12, RRFK: 60, MinScore: 0.2}
	client := New(cfg)
	query := sqlagent.HybridRequest{Scope: "alice-role-source-v1", Kind: "schema", Query: "已经不在公司的人", Documents: []sqlagent.RetrievalDocument{{ID: "employees", Text: "离职员工状态"}, {ID: "inventory", Text: "库存数量"}}, Limit: 2, RemainingTokens: 1000}
	first, err := client.Search(context.Background(), query)
	if err != nil || first.Mode != "hybrid" || len(first.IDs) != 1 || first.IDs[0] != "employees" || first.Indexed != 2 || first.TokenCharge != 9 {
		t.Fatal("semantic recall failed", first, err)
	}
	second, err := client.Search(context.Background(), query)
	if err != nil || second.Indexed != 0 || second.TokenCharge != 0 || embeddingCalls != 2 {
		t.Fatal("unchanged documents or queries were embedded again", second, embeddingCalls, err)
	}
	query.Scope = "bob-role-source-v1"
	other, err := client.Search(context.Background(), query)
	if err != nil || other.Indexed != 2 || len(points) != 4 {
		t.Fatal("principal isolation missing", other, err)
	}
	query.Scope = "alice-role-source-v1"
	query.Documents = query.Documents[1:]
	revoked, err := client.Search(context.Background(), query)
	if err != nil || len(revoked.IDs) != 0 {
		t.Fatal("revoked document remained visible", revoked, err)
	}
	query.Scope = "alice-role-source-v2"
	query.LexicalIDs = []string{"inventory"}
	badDimensions = true
	failed, err := client.Search(context.Background(), query)
	if err == nil || failed.Mode != "lexical_fallback" || failed.IDs[0] != "inventory" || strings.Contains(err.Error(), "embedding-secret") {
		t.Fatal("invalid embeddings did not fall back safely", failed, err)
	}
	badDimensions = false
	query.RemainingTokens = 1
	before := embeddingCalls
	limited, err := client.Search(context.Background(), query)
	if err == nil || limited.Fallback != "embedding_budget" || embeddingCalls != before {
		t.Fatal("embedding budget was not enforced", limited, err)
	}
}

func TestRRFAndConfiguration(t *testing.T) {
	ids := Fuse([]string{"lexical", "shared", "shared"}, []string{"dense", "shared"}, 60, 3)
	if len(ids) != 3 || ids[0] != "shared" || ids[1] != "lexical" {
		t.Fatal("RRF ranking or stable tie changed", ids)
	}
	cfg := Config{Enabled: true, EmbeddingURL: "https://embedding.example/v1", Model: "embedding", EmbeddingKey: "key", Dimensions: 1024, QdrantURL: "http://127.0.0.1:6333", Collection: "test", Timeout: time.Second, TopK: 12, RRFK: 60, MinScore: 0.2}
	if cfg.Validate() != nil {
		t.Fatal("valid config rejected")
	}
	original := cfg.Fingerprint()
	cfg.EmbeddingKey = "rotated"
	if cfg.Fingerprint() != original {
		t.Fatal("credential leaked into public version fingerprint")
	}
	cfg.EmbeddingURL = "https://user:secret@embedding.example"
	if cfg.Validate() == nil {
		t.Fatal("credential-bearing URL accepted")
	}
	cfg.EmbeddingURL = "https://embedding.example/v1"
	cfg.MinScore = math.NaN()
	if cfg.Validate() == nil {
		t.Fatal("NaN score accepted")
	}
}
