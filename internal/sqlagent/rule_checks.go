package sqlagent

import (
	"errors"
	"fmt"
	"strings"
)

var retrievalAspects = []string{"business_object", "metric_definition", "filters", "time_scope", "joins", "aggregation_grain", "output_shape"}
var sqlReviewAspects = []string{"intent", "filters", "time_scope", "joins", "aggregation_grain", "output_shape", "null_units"}

type EvidenceReference struct {
	Kind    string   `json:"kind"`
	ID      string   `json:"id"`
	Columns []string `json:"columns"`
}

type RuleCheck struct {
	Aspect   string              `json:"aspect"`
	Status   string              `json:"status"`
	Evidence []EvidenceReference `json:"evidence"`
	Reason   string              `json:"reason"`
}

func ruleCheckSchema(aspects []string) map[string]any {
	text := map[string]any{"type": "string", "minLength": 1, "maxLength": 500}
	statuses := []string{"supported", "not_applicable", "missing_evidence", "needs_user", "conflict"}
	if contains(aspects, "intent") {
		statuses = append(statuses, "violated")
	}
	return map[string]any{"type": "array", "minItems": len(aspects), "maxItems": len(aspects), "items": map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"aspect", "status", "evidence", "reason"}, "properties": map[string]any{
			"aspect": map[string]any{"type": "string", "enum": aspects},
			"status": map[string]any{"type": "string", "enum": statuses},
			"reason": text,
			"evidence": map[string]any{"type": "array", "maxItems": 8, "items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"kind", "id", "columns"}, "properties": map[string]any{
				"kind": map[string]any{"type": "string", "enum": []string{"schema", "knowledge", "example"}}, "id": text, "columns": map[string]any{"type": "array", "maxItems": 32, "items": text},
			}}},
		},
	}}
}

func ruleCheckSchemaForCandidates(aspects []string, candidates []EvidenceCandidate) map[string]any {
	schema := ruleCheckSchema(aspects)
	refs := schema["items"].(map[string]any)["properties"].(map[string]any)["evidence"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	ids := []string{}
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if !seen[candidate.ID] {
			ids = append(ids, candidate.ID)
			seen[candidate.ID] = true
		}
	}
	if len(ids) > 0 {
		// ID, reason and column strings share the base text schema. Replace the
		// ID schema rather than adding its enum to that shared map.
		refs["id"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 500, "enum": ids}
	}
	return schema
}

func validateRuleChecks(checks []RuleCheck, aspects []string, candidates []EvidenceCandidate) error {
	if len(checks) != len(aspects) {
		return errors.New("rule checklist must cover every required aspect")
	}
	remaining := map[string]bool{}
	for _, aspect := range aspects {
		remaining[aspect] = true
	}
	known := map[string]EvidenceCandidate{}
	for _, candidate := range candidates {
		known[candidate.Kind+":"+candidate.ID] = candidate
	}
	for _, check := range checks {
		if !remaining[check.Aspect] || strings.TrimSpace(check.Reason) == "" || len([]rune(check.Reason)) > 500 || check.Evidence == nil || len(check.Evidence) > 8 {
			return errors.New("unknown, duplicate or invalid rule check")
		}
		delete(remaining, check.Aspect)
		switch check.Status {
		case "supported", "not_applicable", "missing_evidence", "needs_user", "conflict":
		case "violated":
			if !contains(aspects, "intent") {
				return errors.New("invalid retrieval check status")
			}
		default:
			return errors.New("invalid rule check status")
		}
		if check.Status == "supported" && len(check.Evidence) == 0 {
			return errors.New("supported rules require current evidence references")
		}
		if check.Status == "not_applicable" && (check.Aspect == "business_object" || check.Aspect == "metric_definition" || check.Aspect == "output_shape" || check.Aspect == "intent") {
			return errors.New("core query requirements cannot be marked not applicable")
		}
		for _, ref := range check.Evidence {
			candidate, ok := known[ref.Kind+":"+ref.ID]
			if !ok {
				return errors.New("rule cites unknown evidence")
			}
			if ref.Columns == nil || len(ref.Columns) > 32 {
				return errors.New("rule reference requires a bounded columns array, use [] when empty")
			}
			if ref.Kind != "schema" && len(ref.Columns) > 0 {
				return errors.New("only schema references can cite columns")
			}
			if ref.Kind == "schema" {
				table, ok := candidate.Content.(Table)
				if !ok {
					return errors.New("schema reference lacks current metadata")
				}
				seen := map[string]bool{}
				for _, column := range ref.Columns {
					key := strings.ToLower(column)
					if !table.HasColumn(column) || seen[key] {
						return errors.New("rule cites unknown or duplicate column")
					}
					seen[key] = true
				}
			}
		}
	}
	return nil
}

func checksSupported(checks []RuleCheck, aspects []string) bool {
	if len(checks) != len(aspects) {
		return false
	}
	seen := map[string]bool{}
	for _, check := range checks {
		if !contains(aspects, check.Aspect) || seen[check.Aspect] || strings.TrimSpace(check.Reason) == "" {
			return false
		}
		seen[check.Aspect] = true
		if check.Status != "supported" && check.Status != "not_applicable" {
			return false
		}
		if check.Status == "supported" && len(check.Evidence) == 0 {
			return false
		}
		if check.Status == "not_applicable" && (check.Aspect == "business_object" || check.Aspect == "metric_definition" || check.Aspect == "output_shape" || check.Aspect == "intent") {
			return false
		}
	}
	return true
}

func validateSupportedReferences(checks []RuleCheck, items []CandidateScore) error {
	usable := map[string]bool{}
	for _, item := range items {
		usable[item.Kind+":"+item.ID] = item.Suitability == "usable"
	}
	for _, check := range checks {
		if check.Status != "supported" {
			continue
		}
		for _, ref := range check.Evidence {
			if !usable[ref.Kind+":"+ref.ID] {
				return errors.New("supported rule cites evidence not assessed as usable")
			}
		}
	}
	return nil
}

func checklistDecision(checks []RuleCheck) string {
	decision := "proceed"
	for _, check := range checks {
		switch check.Status {
		case "needs_user", "conflict":
			return "clarify"
		case "missing_evidence":
			decision = "retrieve"
		}
	}
	return decision
}

func checklistGaps(checks []RuleCheck) []string {
	items := []string{}
	for _, check := range checks {
		if check.Status != "supported" && check.Status != "not_applicable" {
			items = append(items, fmt.Sprintf("%s: %s", check.Aspect, check.Reason))
		}
	}
	return items
}
