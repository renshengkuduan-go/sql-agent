package testlab

import (
	"regexp"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
)

// Validate the reference queries against every declared table/column without
// connecting to a database. Real data invariants are checked after creation.
func TestScenarioQueriesMatchEmbeddedSchemas(t *testing.T) {
	seen := map[string]bool{}
	for _, lab := range append(Labs(), ExtendedLabs()...) {
		t.Run(lab.Database, func(t *testing.T) {
			if seen[lab.Database] || !strings.HasPrefix(lab.Database, "sqlagent_lab_") {
				t.Fatal("unsafe or duplicate database name")
			}
			seen[lab.Database] = true
			data, err := schemas.ReadFile("schema/" + lab.Schema + ".sql")
			if err != nil {
				t.Fatal(err)
			}
			catalog := sqlagent.Catalog{Version: "test", Rules: lab.Rules}
			for _, statement := range strings.Split(string(data), "\n-- statement\n") {
				match := regexp.MustCompile(`(?i)^CREATE TABLE ([a-z_]+)\s*\(`).FindStringSubmatch(statement)
				if len(match) > 0 {
					table := sqlagent.Table{Name: match[1], AllowedRoles: []string{"admin"}}
					columnPattern := regexp.MustCompile(`(?i)(?:\(|,)\s*([a-z_]+)\s+(?:BIGINT|INT|VARCHAR|CHAR|DATETIME|DATE|DECIMAL|TINYINT|JSON)\b`)
					for _, column := range columnPattern.FindAllStringSubmatch(statement, -1) {
						table.Columns = append(table.Columns, sqlagent.Column{Name: column[1]})
					}
					catalog.Tables = append(catalog.Tables, table)
				}
			}
			// Views expose deliberately reviewed columns used by reference queries.
			views := map[string][]string{
				"commerce":  {"order_id", "tenant_id", "customer_id", "currency", "status", "ordered_at", "total_amount", "paid_amount", "refund_amount", "net_cash"},
				"finance":   {"invoice_id", "counterparty_id", "currency", "issued_on", "due_on", "total_amount", "applied_amount", "outstanding_amount"},
				"saas":      {"event_key", "organization_id", "user_id", "event_name", "billed_units", "occurred_at", "first_received_at"},
				"hr":        {"employee_id", "employee_no", "display_name", "manager_id", "employment_status", "office", "currency", "department_id", "job_title", "monthly_salary"},
				"logistics": {"lot_id", "warehouse_id", "sku", "expires_on", "on_hand"},
			}
			matches := regexp.MustCompile(`(?i)CREATE VIEW ([a-z_]+)`).FindAllStringSubmatch(string(data), -1)
			if len(matches) == 0 {
				t.Fatal("missing view")
			}
			for _, match := range matches {
				view := sqlagent.Table{Name: match[1], AllowedRoles: []string{"admin"}}
				columns := views[lab.Schema]
				if lab.ViewColumns != nil {
					columns = lab.ViewColumns[match[1]]
				}
				if len(columns) == 0 {
					t.Fatal("missing reviewed view columns", match[1])
				}
				for _, column := range columns {
					view.Columns = append(view.Columns, sqlagent.Column{Name: column})
				}
				catalog.Tables = append(catalog.Tables, view)
			}
			if err := catalog.Validate(); err != nil {
				t.Fatal(err)
			}
			if err := sqlagent.ValidateCases(lab.Cases, catalog, 200); err != nil {
				t.Fatal(err)
			}
			for _, item := range lab.Cases {
				if item.ExpectedStatus == "need_clarification" && len(item.ClarificationRequiredTerms) == 0 {
					t.Fatal("missing clarification business oracle", item.ID)
				}
				if item.ReferenceSQL != "" {
					if err := sqlagent.ValidateQuestionScope(item.Question, item.ReferenceSQL); err != nil {
						t.Fatal("scope guard rejects reference", item.ID, err)
					}
				}
			}
			wantCases := 7
			if lab.Version == "synthetic-lab-v2" {
				wantCases = 17
			}
			if len(lab.Checks) < 4 || len(lab.Cases) != wantCases {
				t.Fatal("missing business integrity or query coverage")
			}
			if lab.Version == "synthetic-lab-v2" {
				if len(lab.Expected) != 12 {
					t.Fatal("every new query needs an independent oracle")
				}
				for _, item := range lab.Cases {
					if item.ReferenceSQL == "" {
						continue
					}
					if _, err := sqlagent.CanonicalResult(string(lab.Expected[item.ID]), item.Ordered); err != nil {
						t.Fatal(item.ID, err)
					}
				}
			}
		})
	}
}
