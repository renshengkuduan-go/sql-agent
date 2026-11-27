package retrieval

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/telemetry"
	"strings"
	"sync"
	"time"
)

type Client struct {
	Config      Config
	HTTP        *http.Client
	initMu      sync.Mutex
	initialized bool
	mu          sync.Mutex
	locks       [64]chan struct{}
	queries     map[string]cachedQuery
}
type cachedQuery struct {
	vector []float64
	at     time.Time
}

var shared struct {
	sync.Mutex
	clients map[string]*Client
}

func New(cfg Config) *Client {
	client := &Client{Config: cfg, HTTP: &http.Client{Timeout: cfg.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, queries: map[string]cachedQuery{}}
	for i := range client.locks {
		client.locks[i] = make(chan struct{}, 1)
	}
	return client
}
func Shared(cfg Config) *Client {
	key := telemetry.Hash(cfg.Fingerprint() + cfg.EmbeddingKey + "\x00" + cfg.QdrantKey)
	shared.Lock()
	defer shared.Unlock()
	if shared.clients == nil {
		shared.clients = map[string]*Client{}
	}
	if client := shared.clients[key]; client != nil {
		return client
	}
	client := New(cfg)
	if len(shared.clients) < 8 {
		shared.clients[key] = client
	}
	return client
}
func pointID(key string) string {
	h := telemetry.Hash(key)[:32]
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

type qdrantError struct{ status int }

func (e qdrantError) Error() string { return "Qdrant request failed" }
func (c *Client) request(ctx context.Context, method, path string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return errors.New("invalid vector request")
	}
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Config.QdrantURL, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return errors.New("invalid vector endpoint")
	}
	request.Header.Set("Content-Type", "application/json")
	if c.Config.QdrantKey != "" {
		request.Header.Set("api-key", c.Config.QdrantKey)
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		return errors.New("Qdrant transport unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return qdrantError{response.StatusCode}
	}
	if out != nil {
		if json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(out) != nil {
			return errors.New("invalid Qdrant response")
		}
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	}
	return nil
}
func (c *Client) collectionPath() string {
	return "/collections/" + url.PathEscape(c.Config.Collection)
}
func (c *Client) Ensure(ctx context.Context) error {
	c.initMu.Lock()
	defer c.initMu.Unlock()
	if c.initialized {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var info struct {
		Result struct {
			Config struct {
				Params struct {
					Vectors struct {
						Size     int    `json:"size"`
						Distance string `json:"distance"`
					} `json:"vectors"`
				} `json:"params"`
			} `json:"config"`
		} `json:"result"`
	}
	err := c.request(ctx, http.MethodGet, c.collectionPath(), nil, &info)
	if status, ok := err.(qdrantError); ok && status.status == 404 {
		err = c.request(ctx, http.MethodPut, c.collectionPath(), map[string]any{"vectors": map[string]any{"size": c.Config.Dimensions, "distance": "Cosine"}}, nil)
		if err != nil {
			if status, ok := err.(qdrantError); !ok || status.status != 409 {
				return err
			}
		}
		err = c.request(ctx, http.MethodGet, c.collectionPath(), nil, &info)
	}
	if err != nil {
		return err
	}
	if info.Result.Config.Params.Vectors.Size != c.Config.Dimensions || info.Result.Config.Params.Vectors.Distance != "Cosine" {
		return errors.New("Qdrant collection dimensions or distance do not match configuration")
	}
	c.initialized = true
	return nil
}

func (c *Client) embed(ctx context.Context, texts []string) (vectors [][]float64, charge int, err error) {
	for _, text := range texts {
		charge += len(text)
	}
	ctx, span := telemetry.Start(ctx, "embedding."+c.Config.Model, "llm", map[string]any{"model": c.Config.Model, "documents": len(texts), "dimensions": c.Config.Dimensions})
	defer func() {
		span.Usage(charge, 0, charge)
		span.End(map[string]any{"vectors": len(vectors), "total_tokens": charge}, err)
	}()
	raw, _ := json.Marshal(map[string]any{"model": c.Config.Model, "input": texts, "dimensions": c.Config.Dimensions, "encoding_format": "float"})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.Config.EmbeddingURL, "/")+"/embeddings", bytes.NewReader(raw))
	if err != nil {
		return nil, charge, errors.New("invalid embedding request")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+c.Config.EmbeddingKey)
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, charge, errors.New("embedding transport unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, charge, errors.New("embedding provider rejected request")
	}
	var result struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			Total  int `json:"total_tokens"`
			Prompt int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&result) != nil || len(result.Data) != len(texts) {
		return nil, charge, errors.New("invalid embedding response")
	}
	if result.Usage.Total > 0 {
		charge = result.Usage.Total
	} else if result.Usage.Prompt > 0 {
		charge = result.Usage.Prompt
	}
	vectors = make([][]float64, len(texts))
	for _, item := range result.Data {
		if item.Index < 0 || item.Index >= len(texts) || vectors[item.Index] != nil || len(item.Embedding) != c.Config.Dimensions {
			return nil, charge, errors.New("embedding dimensions or indices do not match")
		}
		norm := float64(0)
		for _, value := range item.Embedding {
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return nil, charge, errors.New("invalid embedding values")
			}
			norm += value * value
		}
		if norm == 0 {
			return nil, charge, errors.New("embedding vector is empty")
		}
		vectors[item.Index] = item.Embedding
	}
	return vectors, charge, nil
}

func (c *Client) Search(ctx context.Context, q sqlagent.HybridRequest) (result sqlagent.HybridResponse, err error) {
	result = sqlagent.HybridResponse{IDs: q.LexicalIDs, LexicalIDs: q.LexicalIDs, Mode: "lexical"}
	if !c.Config.Enabled || len(q.Documents) == 0 {
		return result, nil
	}
	if err = c.Config.Validate(); err != nil {
		result.Mode, result.Fallback = "lexical_fallback", "configuration_invalid"
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.Config.Timeout)
	defer cancel()
	ctx, span := telemetry.Start(ctx, "retrieval.hybrid."+q.Kind, "retriever", map[string]any{"scope_hash": q.Scope, "candidate_count": len(q.Documents), "lexical_count": len(q.LexicalIDs)})
	defer func() {
		if err != nil {
			result.Mode = "lexical_fallback"
			if result.Fallback == "" {
				result.Fallback = "vector_unavailable"
			}
		}
		span.End(map[string]any{"mode": result.Mode, "fallback": result.Fallback, "dense_count": len(result.DenseIDs), "returned": len(result.IDs), "indexed": result.Indexed, "token_charge": result.TokenCharge}, err)
	}()
	fail := func(reason string) (sqlagent.HybridResponse, error) {
		result.Fallback = reason
		return result, errors.New(reason)
	}
	if q.Scope == "" || q.Kind == "" || q.Limit < 1 || len(q.Documents) > 512 {
		return fail("candidate_limit")
	}
	namespace := telemetry.Hash(q.Scope + "\x00" + q.Kind + "\x00" + c.Config.Fingerprint())
	// Fixed stripes bound memory without a lifetime cap on users or policy revisions.
	bucket, _ := hex.DecodeString(namespace[:2])
	lock := c.locks[int(bucket[0])%len(c.locks)]
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return fail("vector_timeout")
	}
	if err = c.Ensure(ctx); err != nil {
		return fail("qdrant_unavailable")
	}
	known := map[string]sqlagent.RetrievalDocument{}
	ids := []string{}
	keys := []string{}
	keyByID := map[string]string{}
	pointByDoc := map[string]string{}
	for _, doc := range q.Documents {
		if doc.ID == "" || known[doc.ID].ID != "" || len(doc.Text) > 16000 {
			return fail("invalid_document")
		}
		known[doc.ID] = doc
		key := telemetry.Hash(doc.ID + "\x00" + doc.Text)
		id := pointID(namespace + key)
		ids = append(ids, id)
		keys = append(keys, key)
		keyByID[id] = key
		pointByDoc[doc.ID] = id
	}
	var existing struct {
		Result []struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err = c.request(ctx, http.MethodPost, c.collectionPath()+"/points", map[string]any{"ids": ids, "with_payload": false, "with_vector": false}, &existing); err != nil {
		return fail("qdrant_unavailable")
	}
	present := map[string]bool{}
	for _, item := range existing.Result {
		present[item.ID] = true
	}
	missing := []sqlagent.RetrievalDocument{}
	reservation := len(q.Query)
	for _, doc := range q.Documents {
		if !present[pointByDoc[doc.ID]] {
			missing = append(missing, doc)
			reservation += len(doc.Text)
		}
	}
	if reservation > q.RemainingTokens {
		return fail("embedding_budget")
	}
	for start := 0; start < len(missing); start += 16 {
		batch := missing[start:min(start+16, len(missing))]
		texts := []string{}
		for _, doc := range batch {
			texts = append(texts, doc.Text)
		}
		vectors, charge, embedErr := c.embed(ctx, texts)
		result.TokenCharge += charge
		if embedErr != nil {
			return fail("embedding_unavailable")
		}
		if result.TokenCharge > q.RemainingTokens {
			return fail("embedding_budget")
		}
		points := []map[string]any{}
		for i, doc := range batch {
			id := pointByDoc[doc.ID]
			points = append(points, map[string]any{"id": id, "vector": vectors[i], "payload": map[string]any{"namespace": namespace, "kind": q.Kind, "doc_id": doc.ID, "doc_key": keyByID[id]}})
		}
		if err = c.request(ctx, http.MethodPut, c.collectionPath()+"/points?wait=true", map[string]any{"points": points}, nil); err != nil {
			return fail("qdrant_unavailable")
		}
		result.Indexed += len(points)
	}
	cacheKey := telemetry.Hash(q.Scope + "\x00" + q.Query)
	c.mu.Lock()
	cached := c.queries[cacheKey]
	c.mu.Unlock()
	vector := cached.vector
	if vector == nil || time.Since(cached.at) > 5*time.Minute {
		vectors, charge, embedErr := c.embed(ctx, []string{q.Query})
		result.TokenCharge += charge
		if embedErr != nil {
			return fail("embedding_unavailable")
		}
		if result.TokenCharge > q.RemainingTokens {
			return fail("embedding_budget")
		}
		vector = vectors[0]
		c.mu.Lock()
		if len(c.queries) >= 256 {
			for key := range c.queries {
				delete(c.queries, key)
				break
			}
		}
		c.queries[cacheKey] = cachedQuery{vector, time.Now()}
		c.mu.Unlock()
	}
	var response struct {
		Result struct {
			Points []struct {
				ID      string  `json:"id"`
				Score   float64 `json:"score"`
				Payload struct {
					ID string `json:"doc_id"`
				} `json:"payload"`
			} `json:"points"`
		} `json:"result"`
	}
	filter := map[string]any{"must": []any{map[string]any{"key": "namespace", "match": map[string]any{"value": namespace}}, map[string]any{"key": "kind", "match": map[string]any{"value": q.Kind}}, map[string]any{"key": "doc_key", "match": map[string]any{"any": keys}}}}
	if err = c.request(ctx, http.MethodPost, c.collectionPath()+"/points/query", map[string]any{"query": vector, "filter": filter, "limit": c.Config.TopK, "with_payload": true, "with_vector": false}, &response); err != nil {
		return fail("qdrant_unavailable")
	}
	for _, point := range response.Result.Points {
		if doc, ok := known[point.Payload.ID]; ok && point.ID == pointByDoc[doc.ID] && !math.IsNaN(point.Score) && !math.IsInf(point.Score, 0) && point.Score >= c.Config.MinScore {
			result.DenseIDs = append(result.DenseIDs, doc.ID)
		}
	}
	result.IDs = Fuse(q.LexicalIDs, result.DenseIDs, c.Config.RRFK, q.Limit)
	result.Mode = "hybrid"
	return result, nil
}

func (c *Client) Check(ctx context.Context) error {
	if err := c.Config.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, c.Config.Timeout)
	defer cancel()
	if err := c.Ensure(ctx); err != nil {
		return err
	}
	_, _, err := c.embed(ctx, []string{"SQL Agent integration probe"})
	return err
}

// Keep UUID validation independent from provider payloads.
func ValidPointID(id string) bool {
	_, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
	return err == nil && len(id) == 36
}
