package sqlagent

import "context"

// supplementEvidence performs one bounded, authorized evidence round. Historical
// examples pass the same current-schema/SQL checks as initial retrieval.
func (e Engine) supplementEvidence(ctx context.Context, trace *Trace, c *judgeContext, catalog Catalog, input map[string]any) {
	query := c.Question
	if c.last != nil && c.last.SearchQuery != "" {
		query += " " + c.last.SearchQuery
	}
	tables := []Table{}
	ids := []string{}
	for _, candidate := range e.searchSchema(ctx, trace, catalog, query, 8) {
		if table, ok := catalog.FindTable(candidate.Name); ok {
			c.put("schema", table.Name, table)
			tables = append(tables, table)
			ids = append(ids, table.Name)
		}
	}
	if len(tables) > 0 {
		input["catalog"] = Catalog{Version: catalog.Version, Rules: catalog.Rules, Tables: tables}
	}
	knowledge := e.searchKnowledge(ctx, trace, catalog, query, 3)
	input["domain_knowledge"] = knowledge
	for _, item := range knowledge {
		c.put("knowledge", item.ID, item)
	}
	if e.SearchExamples != nil {
		previous := append([]string{}, trace.ExampleIDs...)
		items, err := e.recallExamplesContext(ctx, trace, catalog, query, 3)
		trace.ExampleIDs, trace.ExampleCount = previous, len(previous)
		if err == nil {
			input["confirmed_examples"] = items
			for _, item := range items {
				c.put("example", item.QueryID, item)
			}
		}
	}
	trace.Actions = append(trace.Actions, Action{Tool: "evidence_retrieval", Status: "ok", Code: "ok", Phase: "retrieval"})
	trace.Retrieval = append(trace.Retrieval, RetrievalEvent{Kind: "supplemental_context", Query: query, Candidates: len(ids), AcceptedIDs: ids, Status: "completed"})
	e.proposeEvidence(ctx, trace, c, catalog, input)
}
