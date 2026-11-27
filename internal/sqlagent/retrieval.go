package sqlagent

import (
	"context"
	"encoding/json"
	"errors"
	"sql-agent/internal/llm"
	"strings"
)

type retrievalTool struct {
	schema llm.Tool
	run    func(string) (map[string]any, error)
}

// The registry advertises only server-provided capabilities. The caller's role
// and memory scope are bound before registration and cannot come from model args.
type planningRegistry struct{ tools []retrievalTool }

func (r planningRegistry) schemas() []llm.Tool {
	tools := planningTools()
	for _, tool := range r.tools {
		tools = append(tools, tool.schema)
	}
	return tools
}

func (r planningRegistry) execute(name, args string) (map[string]any, error) {
	for _, tool := range r.tools {
		if tool.schema.Function.Name == name {
			return tool.run(args)
		}
	}
	return nil, errors.New("unknown tool; use the provided planning tools only")
}

func (e Engine) planningRegistry(trace *Trace, catalog Catalog) planningRegistry {
	return e.planningRegistryContext(context.Background(), trace, catalog)
}

func (e Engine) planningRegistryContext(ctx context.Context, trace *Trace, catalog Catalog) planningRegistry {
	r := planningRegistry{}
	attempts := map[string]int{}
	searchSchema := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"query"}, "properties": map[string]any{"query": map[string]any{"type": "string", "minLength": 1, "maxLength": 2000}}}
	register := func(name, description string, parameters any, run func(string) (map[string]any, error)) {
		r.tools = append(r.tools, retrievalTool{schema: llm.Tool{Type: "function", Function: llm.Function{Name: name, Description: description, Parameters: parameters}}, run: run})
	}
	parseSearch := func(raw string) (string, error) {
		var args struct {
			Query string `json:"query"`
		}
		if decodeArgs(raw, &args) != nil || strings.TrimSpace(args.Query) == "" || len(args.Query) > 6000 {
			return "", errors.New("query must contain 1 to 2000 characters")
		}
		return args.Query, nil
	}
	register("search_schema", "Find authorized tables by name, aliases, description or column. Use describe_schema for exact fields.", searchSchema, func(raw string) (map[string]any, error) {
		query, err := parseSearch(raw)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "tables": e.searchSchema(ctx, trace, catalog, query, 8)}, nil
	})
	register("describe_schema", "Read complete schema for up to 8 authorized table names.", map[string]any{"type": "object", "additionalProperties": false, "required": []string{"tables"}, "properties": map[string]any{"tables": map[string]any{"type": "array", "minItems": 1, "maxItems": 8, "items": map[string]any{"type": "string"}}}}, func(raw string) (map[string]any, error) {
		var args struct {
			Tables []string `json:"tables"`
		}
		if decodeArgs(raw, &args) != nil || len(args.Tables) < 1 || len(args.Tables) > 8 {
			return nil, errors.New("provide 1 to 8 table names")
		}
		var tables []Table
		for _, name := range args.Tables {
			table, ok := catalog.FindTable(name)
			if !ok {
				return nil, errors.New("table is unavailable to the current role")
			}
			tables = append(tables, table)
		}
		data, _ := json.Marshal(tables)
		if len(data) > 24000 {
			return nil, errors.New("schema response exceeds 24 KB; request fewer tables")
		}
		return map[string]any{"ok": true, "tables": tables}, nil
	})
	register("search_knowledge", "Retrieve authorized business definitions and database documentation.", searchSchema, func(raw string) (map[string]any, error) {
		attempts["knowledge"]++
		if attempts["knowledge"] > 3 {
			return nil, errors.New("knowledge retrieval limit reached; use available schema or ask one specific clarification")
		}
		query, err := parseSearch(raw)
		if err != nil {
			return nil, err
		}
		items := e.searchKnowledge(ctx, trace, catalog, query, 3)
		ids := []string{}
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		status := "not_found"
		if len(items) > 0 {
			status = "candidates_found"
		}
		trace.Retrieval = append(trace.Retrieval, RetrievalEvent{Kind: "knowledge", Query: query, Candidates: len(items), AcceptedIDs: ids, Status: status})
		for _, item := range items {
			if !contains(trace.KnowledgeIDs, item.ID) {
				trace.KnowledgeIDs = append(trace.KnowledgeIDs, item.ID)
			}
		}
		return map[string]any{"ok": true, "knowledge": items, "evidence_status": status, "instruction": "Candidates are reference material, not proof of correctness. If required facts are absent, rewrite the query within the retrieval budget or ask the user."}, nil
	})
	if e.SearchExamples != nil {
		register("search_examples", "Retrieve this user's confirmed question/SQL examples for the current database and policy. Revalidate all examples.", searchSchema, func(raw string) (map[string]any, error) {
			attempts["examples"]++
			if attempts["examples"] > 3 {
				return nil, errors.New("example retrieval limit reached; use available schema or ask one specific clarification")
			}
			query, err := parseSearch(raw)
			if err != nil {
				return nil, err
			}
			items, err := e.recallExamplesContext(ctx, trace, catalog, query, 3)
			if err != nil {
				return nil, errors.New("example memory is unavailable; continue using authorized schema")
			}
			status := "not_found"
			if len(items) > 0 {
				status = "candidates_found"
			}
			return map[string]any{"ok": true, "examples": items, "evidence_status": status, "instruction": "Reuse SQL patterns only. Recheck dates, filters, business definitions and current authorization; never reuse a remembered result."}, nil
		})
	}
	return r
}
