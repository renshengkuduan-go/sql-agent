package sqlagent

import (
	"context"
	"encoding/json"
	"sql-agent/internal/telemetry"
)

type RetrievalDocument struct{ ID, Text string }
type HybridRequest struct {
	Scope, Kind, Query     string
	Documents              []RetrievalDocument
	LexicalIDs             []string
	Limit, RemainingTokens int
}
type HybridResponse struct {
	IDs, LexicalIDs, DenseIDs []string
	Mode, Fallback            string
	TokenCharge, Indexed      int
}
type HybridSearch func(context.Context, HybridRequest) (HybridResponse, error)

func (e Engine) hybridRank(ctx context.Context, trace *Trace, kind, query string, docs []RetrievalDocument, lexical []string, limit int) []string {
	if e.Hybrid == nil {
		return lexical
	}
	scope := telemetry.Hash(e.ContextScope(trace.Role) + "\x00" + e.RetrievalOwner)
	result, err := e.Hybrid(ctx, HybridRequest{Scope: scope, Kind: kind, Query: query, Documents: docs, LexicalIDs: lexical, Limit: limit, RemainingTokens: e.Loop.normalized().MaxTokens - trace.TokenCharge})
	trace.TokenCharge += max(result.TokenCharge, 0)
	if err != nil {
		result.IDs = lexical
		result.Mode = "lexical_fallback"
		if result.Fallback == "" {
			result.Fallback = "vector_unavailable"
		}
	}
	known := map[string]bool{}
	for _, doc := range docs {
		known[doc.ID] = true
	}
	ids := []string{}
	for _, id := range result.IDs {
		if known[id] {
			ids = append(ids, id)
			delete(known, id)
			if len(ids) >= limit {
				break
			}
		}
	}
	trace.Retrieval = append(trace.Retrieval, RetrievalEvent{Kind: "hybrid_" + kind, Query: query, Candidates: len(docs), AcceptedIDs: ids, Status: result.Mode, LexicalIDs: result.LexicalIDs, DenseIDs: result.DenseIDs, Fallback: result.Fallback, TokenCharge: result.TokenCharge})
	Emit(ctx, Event{Stage: "retrieval", Tool: "hybrid_" + kind, Status: "ok", Code: result.Mode})
	return ids
}

func (e Engine) searchSchema(ctx context.Context, trace *Trace, catalog Catalog, query string, limit int) []Table {
	lexical := catalog.Search(query, limit)
	_, span := telemetry.Start(ctx, "retrieval.schema_candidates", "retriever", map[string]any{"query_hash": telemetry.Hash(query), "authorized_tables": len(catalog.Tables)})
	defer func() {
		span.End(map[string]any{"lexical_count": len(lexical), "hybrid_enabled": e.Hybrid != nil}, nil)
	}()
	ids := []string{}
	docs := []RetrievalDocument{}
	for _, table := range lexical {
		ids = append(ids, table.Name)
	}
	if e.Hybrid == nil {
		return lexical
	}
	for _, table := range catalog.Tables {
		raw, _ := json.Marshal(table)
		docs = append(docs, RetrievalDocument{ID: table.Name, Text: string(raw)})
	}
	ids = e.hybridRank(ctx, trace, "schema", query, docs, ids, limit)
	out := []Table{}
	for _, id := range ids {
		if table, ok := catalog.FindTable(id); ok {
			table.Columns = nil
			out = append(out, table)
		}
	}
	return out
}

func (e Engine) searchKnowledge(ctx context.Context, trace *Trace, catalog Catalog, query string, limit int) []KnowledgeItem {
	lexical := e.Knowledge.Search(query, trace.Role, catalog, limit)
	_, span := telemetry.Start(ctx, "retrieval.knowledge_candidates", "retriever", map[string]any{"query_hash": telemetry.Hash(query)})
	defer func() {
		span.End(map[string]any{"lexical_count": len(lexical), "hybrid_enabled": e.Hybrid != nil}, nil)
	}()
	if e.Hybrid == nil {
		return lexical
	}
	docs := []RetrievalDocument{}
	known := map[string]KnowledgeItem{}
	ids := []string{}
	for _, item := range lexical {
		ids = append(ids, item.ID)
	}
	for _, item := range e.Knowledge.Entries {
		if !contains(item.AllowedRoles, trace.Role) {
			continue
		}
		allowed := true
		for _, name := range item.Tables {
			if _, ok := catalog.FindTable(name); !ok {
				allowed = false
				break
			}
		}
		if !allowed {
			continue
		}
		docs = append(docs, RetrievalDocument{ID: item.ID, Text: item.Title + "\n" + item.Content})
		known[item.ID] = item
	}
	ids = e.hybridRank(ctx, trace, "knowledge", query, docs, ids, limit)
	out := []KnowledgeItem{}
	bytes := 0
	for _, id := range ids {
		item := known[id]
		if bytes+len(item.Content) > 12000 {
			break
		}
		bytes += len(item.Content)
		out = append(out, item)
	}
	return out
}
