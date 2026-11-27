package sqlagent

import (
	"context"
	"encoding/json"
	"sql-agent/internal/telemetry"
	"strings"
)

// RetrievalEvent records candidate provenance, never a claim of answer correctness.
type RetrievalEvent struct {
	LexicalIDs  []string `json:"lexical_ids,omitempty"`
	DenseIDs    []string `json:"dense_ids,omitempty"`
	Fallback    string   `json:"fallback,omitempty"`
	TokenCharge int      `json:"token_charge,omitempty"`
	Kind        string   `json:"kind"`
	Query       string   `json:"query"`
	Candidates  int      `json:"candidates"`
	AcceptedIDs []string `json:"accepted_ids"`
	Status      string   `json:"status"`
	Rejected    int      `json:"rejected"`
}

// recallExamples revalidates stored patterns before they enter model context.
// A memory hit is a hint; the current question still goes through normal planning.
func (e Engine) recallExamples(trace *Trace, catalog Catalog, query string, limit int) ([]Example, error) {
	return e.recallExamplesContext(context.Background(), trace, catalog, query, limit)
}

func (e Engine) recallExamplesContext(ctx context.Context, trace *Trace, catalog Catalog, query string, limit int) ([]Example, error) {
	// Apply the authenticated role here as well as at the caller. No stored plan
	// or search provider can widen the tables/columns visible to this request.
	catalog = catalog.ForRole(trace.Role)
	items, err := e.SearchExamples(query, limit+3)
	if e.Hybrid != nil && e.ExampleCandidates != nil {
		items, err = e.ExampleCandidates()
	}
	event := RetrievalEvent{Kind: "examples", Query: query, Candidates: len(items), AcceptedIDs: []string{}, Status: "not_found"}
	if err != nil {
		event.Status = "unavailable"
		trace.Retrieval = append(trace.Retrieval, event)
		return nil, err
	}
	accepted := []Example{}
	seen := map[string]bool{}
	bytes := 0
	rows, _, _ := e.options()
	for _, item := range items {
		if e.Hybrid == nil && len(accepted) >= limit {
			break
		}
		if seen[item.QueryID] {
			continue
		}
		if item.QueryID == "" || len(item.QueryID) > 128 || strings.TrimSpace(item.Question) == "" || len(item.Question) > 8000 || len(item.SQL) > 8000 {
			event.Rejected++
			continue
		}
		plan := Plan{Status: PlanReady, Tables: item.Tables}
		if plan.Validate(catalog) != nil {
			event.Rejected++
			continue
		}
		canonical, err := GuardSQL(item.SQL, catalog, plan, rows)
		if err != nil {
			event.Rejected++
			continue
		}
		item.SQL = canonical
		encoded, err := json.Marshal(item)
		if err != nil || len(encoded) > 12000 || e.Hybrid == nil && bytes+len(encoded) > 12000 {
			event.Rejected++
			continue
		}
		bytes += len(encoded)
		accepted = append(accepted, item)
		seen[item.QueryID] = true
	}
	if e.Hybrid != nil {
		docs := []RetrievalDocument{}
		lexical := []string{}
		known := map[string]Example{}
		for _, item := range accepted {
			raw, _ := json.Marshal(item.Tables)
			docs = append(docs, RetrievalDocument{ID: item.QueryID, Text: item.Question + "\n" + item.SQL + "\n" + string(raw)})
			known[item.QueryID] = item
		}
		for _, item := range RankExamples(query, accepted, limit) {
			lexical = append(lexical, item.QueryID)
		}
		ids := e.hybridRank(ctx, trace, "examples", query, docs, lexical, limit)
		accepted = nil
		bytes = 0
		for _, id := range ids {
			item := known[id]
			raw, _ := json.Marshal(item)
			if bytes+len(raw) > 12000 {
				break
			}
			bytes += len(raw)
			accepted = append(accepted, item)
		}
	}
	for _, item := range accepted {
		event.AcceptedIDs = append(event.AcceptedIDs, item.QueryID)
		if !contains(trace.ExampleIDs, item.QueryID) {
			trace.ExampleIDs = append(trace.ExampleIDs, item.QueryID)
		}
	}
	if len(accepted) > 0 {
		event.Status = "candidates_found"
	}
	if len(accepted) == 0 && event.Rejected > 0 {
		event.Status = "no_valid_candidates"
	}
	trace.ExampleCount = len(trace.ExampleIDs)
	trace.Retrieval = append(trace.Retrieval, event)
	_, span := telemetry.Start(ctx, "retrieval.confirmed_examples", "retriever", map[string]any{"query_hash": telemetry.Hash(query)})
	span.End(map[string]any{"candidates": event.Candidates, "accepted": len(accepted), "rejected": event.Rejected, "hybrid_enabled": e.Hybrid != nil}, nil)
	return accepted, nil
}
