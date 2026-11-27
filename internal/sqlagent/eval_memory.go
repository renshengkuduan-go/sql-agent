package sqlagent

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// EvalSeed is reviewed fixture memory, isolated from live users' feedback stores.
type EvalSeed struct {
	Role    string  `json:"role"`
	Example Example `json:"example"`
}

func NormalizeQuestion(question string) string {
	return strings.Join(strings.Fields(strings.ToLower(question)), " ")
}

func ValidateEvalSeeds(seeds []EvalSeed, cases []EvalCase, catalog Catalog, maxRows int) error {
	if len(seeds) == 0 || len(seeds) > 200 {
		return fmt.Errorf("evaluation memory requires 1 to 200 seed examples")
	}
	seen := map[string]bool{}
	for _, seed := range seeds {
		example := seed.Example
		key := seed.Role + ":" + example.QueryID
		if seed.Role == "" || example.QueryID == "" || seen[key] || strings.TrimSpace(example.Question) == "" {
			return fmt.Errorf("invalid or duplicate memory seed")
		}
		seen[key] = true
		plan := Plan{Status: PlanReady, Tables: example.Tables}
		if err := plan.Validate(catalog.ForRole(seed.Role)); err != nil {
			return fmt.Errorf("memory seed %s schema: %w", example.QueryID, err)
		}
		if _, err := GuardSQL(example.SQL, catalog.ForRole(seed.Role), plan, maxRows); err != nil {
			return fmt.Errorf("memory seed %s SQL: %w", example.QueryID, err)
		}
		for _, item := range cases {
			if item.Role == seed.Role && NormalizeQuestion(item.Question) == NormalizeQuestion(example.Question) {
				return fmt.Errorf("memory seed %s duplicates evaluation question %s", example.QueryID, item.ID)
			}
		}
	}
	for _, item := range cases {
		for _, id := range item.ExpectedExampleIDs {
			if !seen[item.Role+":"+id] {
				return fmt.Errorf("case %s references absent memory seed %s", item.ID, id)
			}
		}
	}
	return nil
}

func EvalExampleSearch(seeds []EvalSeed, role string) ExampleSearch {
	examples := []Example{}
	for _, seed := range seeds {
		if seed.Role == role {
			examples = append(examples, seed.Example)
		}
	}
	return func(query string, limit int) ([]Example, error) { return RankExamples(query, examples, limit), nil }
}

type RecallCaseResult struct {
	Mode           string   `json:"mode"`
	Fallback       string   `json:"fallback,omitempty"`
	LatencyMS      int64    `json:"latency_ms"`
	ID             string   `json:"id"`
	Expected       []string `json:"expected"`
	Retrieved      []string `json:"retrieved"`
	Top1Hit        bool     `json:"top1_hit"`
	Hit            bool     `json:"hit"`
	Recall         float64  `json:"recall"`
	ReciprocalRank float64  `json:"reciprocal_rank"`
}

type RecallReport struct {
	HybridEnabled        bool               `json:"hybrid_enabled"`
	VectorFallbacks      int                `json:"vector_fallbacks"`
	EmbeddingTokenCharge int                `json:"embedding_token_charge"`
	DatasetHash          string             `json:"dataset_hash,omitempty"`
	SeedMemoryHash       string             `json:"seed_memory_hash,omitempty"`
	CatalogHash          string             `json:"catalog_hash,omitempty"`
	RetrievalVersion     string             `json:"retrieval_version,omitempty"`
	Kind                 string             `json:"kind"`
	Cases                []RecallCaseResult `json:"cases"`
	HitRate              *float64           `json:"hit_rate"`
	Top1HitRate          *float64           `json:"top1_hit_rate"`
	MeanRecall           float64            `json:"mean_recall"`
	MRR                  float64            `json:"mrr"`
	Note                 string             `json:"note"`
}

func EvaluateRecall(cases []EvalCase, seeds []EvalSeed, catalog Catalog) RecallReport {
	return EvaluateRecallWithSearch(context.Background(), cases, seeds, catalog, nil)
}

func EvaluateRecallWithSearch(ctx context.Context, cases []EvalCase, seeds []EvalSeed, catalog Catalog, search HybridSearch) RecallReport {
	report := RecallReport{Kind: "offline_memory_retrieval", Cases: []RecallCaseResult{}, Note: "Keyword retrieval on reviewed fixture memory. No model or database called; this does not measure SQL result accuracy."}
	if search != nil {
		report.Kind = "hybrid_memory_retrieval"
		report.HybridEnabled = true
		report.Note = "Keyword plus embedding/Qdrant recall on reviewed fixture memory. Does not measure SQL result accuracy. Vector fallbacks are reported separately."
	}
	hits, top1 := 0, 0
	for _, item := range cases {
		if len(item.ExpectedExampleIDs) == 0 {
			continue
		}
		trace := &Trace{Role: item.Role}
		e := Engine{Catalog: catalog, DataSourceID: "offline-fixture", RetrievalOwner: "offline-evaluation", Hybrid: search, SearchExamples: EvalExampleSearch(seeds, item.Role)}
		e.ExampleCandidates = func() ([]Example, error) {
			items := []Example{}
			for _, seed := range seeds {
				if seed.Role == item.Role {
					items = append(items, seed.Example)
				}
			}
			return items, nil
		}
		started := time.Now()
		examples, _ := e.recallExamplesContext(ctx, trace, catalog.ForRole(item.Role), item.Question, 2)
		result := RecallCaseResult{ID: item.ID, Expected: item.ExpectedExampleIDs, Retrieved: []string{}, Mode: "lexical", LatencyMS: time.Since(started).Milliseconds()}
		for _, event := range trace.Retrieval {
			if event.Kind == "hybrid_examples" {
				result.Mode = event.Status
				result.Fallback = event.Fallback
				if event.Fallback != "" {
					report.VectorFallbacks++
				}
			}
		}
		report.EmbeddingTokenCharge += trace.TokenCharge
		matched := 0
		for i, example := range examples {
			result.Retrieved = append(result.Retrieved, example.QueryID)
			if contains(item.ExpectedExampleIDs, example.QueryID) {
				matched++
				if i == 0 {
					result.Top1Hit = true
				}
				if result.ReciprocalRank == 0 {
					result.ReciprocalRank = 1 / float64(i+1)
				}
			}
		}
		result.Recall = float64(matched) / float64(len(item.ExpectedExampleIDs))
		result.Hit = matched > 0
		if result.Hit {
			hits++
		}
		if result.Top1Hit {
			top1++
		}
		report.MeanRecall += result.Recall
		report.MRR += result.ReciprocalRank
		report.Cases = append(report.Cases, result)
	}
	report.HitRate = rate(hits, len(report.Cases))
	report.Top1HitRate = rate(top1, len(report.Cases))
	if len(report.Cases) > 0 {
		report.MeanRecall /= float64(len(report.Cases))
		report.MRR /= float64(len(report.Cases))
	}
	return report
}
