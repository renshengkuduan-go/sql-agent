package retrieval

import (
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"regexp"
	"sql-agent/internal/telemetry"
	"time"
)

type Config struct {
	Enabled                           bool
	EmbeddingURL, Model, EmbeddingKey string
	Dimensions                        int
	QdrantURL, QdrantKey, Collection  string
	Timeout                           time.Duration
	TopK, RRFK                        int
	MinScore                          float64
}

var collectionName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (c Config) Validate() error {
	if !c.Enabled {
		return nil
	}
	if math.IsNaN(c.MinScore) || math.IsInf(c.MinScore, 0) {
		return errors.New("invalid hybrid minimum score")
	}
	for _, raw := range []string{c.EmbeddingURL, c.QdrantURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("invalid embedding or Qdrant endpoint")
		}
	}
	if c.Model == "" || c.EmbeddingKey == "" || c.Dimensions < 1 || c.Dimensions > 4096 || !collectionName.MatchString(c.Collection) || c.Timeout < time.Second || c.Timeout > 30*time.Second || c.TopK < 1 || c.TopK > 50 || c.RRFK < 1 || c.RRFK > 1000 || c.MinScore < 0 || c.MinScore > 1 {
		return errors.New("hybrid retrieval requires EMBEDDING_API_KEY and valid model, dimensions, collection and retrieval limits")
	}
	return nil
}
func (c Config) Fingerprint() string {
	data, _ := json.Marshal([]any{"hybrid-rrf-v1", c.Enabled, c.EmbeddingURL, c.Model, c.Dimensions, c.QdrantURL, c.Collection, c.TopK, c.RRFK, c.MinScore})
	return telemetry.Hash(string(data))
}

func Fuse(lexical, dense []string, k, limit int) []string {
	scores := map[string]float64{}
	order := []string{}
	for _, list := range [][]string{lexical, dense} {
		seen := map[string]bool{}
		for rank, id := range list {
			if seen[id] {
				continue
			}
			seen[id] = true
			if _, ok := scores[id]; !ok {
				order = append(order, id)
			}
			scores[id] += 1 / float64(k+rank+1)
		}
	}
	// Stable ties preserve the existing lexical order.
	for i := 1; i < len(order); i++ {
		for j := i; j > 0 && scores[order[j]] > scores[order[j-1]]; j-- {
			order[j], order[j-1] = order[j-1], order[j]
		}
	}
	if len(order) > limit {
		order = order[:limit]
	}
	return order
}
