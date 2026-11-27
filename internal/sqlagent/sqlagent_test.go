package sqlagent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testCatalog() Catalog {
	return Catalog{Version: "test-v1", Tables: []Table{
		{Name: "customers", Description: "registered customers", AllowedRoles: []string{"user", "admin"}, Columns: []Column{
			{Name: "id"}, {Name: "registered_at"}, {Name: "email", AllowedRoles: []string{"admin"}},
		}},
		{Name: "orders", AllowedRoles: []string{"user", "admin"}, Columns: []Column{
			{Name: "id"}, {Name: "customer_id"}, {Name: "amount"}, {Name: "status"},
		}},
		{Name: "private_audit", AllowedRoles: []string{"admin"}, Columns: []Column{{Name: "secret"}}},
	}}
}

func customerPlan() Plan {
	return Plan{Status: PlanReady, Tables: []Selection{{Table: "customers", Columns: []string{"id", "registered_at"}, Purpose: "registered customers"}}}
}

func testEngine(plan Plan, sql string) Engine {
	return Engine{Catalog: testCatalog(), ModelVersion: "test-model-v1", MaxRows: 200,
		Generate: func(_ context.Context, system, input string) (string, error) {
			if system == SelectionPrompt {
				data, _ := json.Marshal(plan)
				return string(data), nil
			}
			return sql, nil
		},
		Executor: func(context.Context, string) (string, error) { return `[{"total":42}]`, nil },
	}
}

func TestCatalogPermissionsAndStrictJSON(t *testing.T) {
	catalog := testCatalog()
	user := catalog.ForRole("user")
	if len(user.Tables) != 2 || user.Tables[0].HasColumn("email") {
		t.Fatalf("user received unauthorized schema: %#v", user)
	}
	if len(catalog.ForRole("").Tables) != 0 || len(catalog.ForRole("unassigned").Tables) != 0 {
		t.Fatal("unknown roles must fail closed")
	}
	if !catalog.ForRole("admin").Tables[0].HasColumn("email") || !catalog.Tables[0].HasColumn("email") {
		t.Fatal("filtering mutated the source catalog or lost admin access")
	}
	catalog.Tables[0].AllowedRoles = nil
	if _, ok := catalog.ForRole("admin").FindTable("customers"); ok {
		t.Fatal("empty table roles must not grant implicit admin access")
	}
	for _, raw := range []string{`{"status":"clarify","question":"which metric?","sql":"DROP TABLE customers"}`, `{"status":"clarify","question":"which metric?"} {}`} {
		var plan Plan
		if DecodeJSON(raw, &plan) == nil {
			t.Fatalf("invalid model contract was accepted: %s", raw)
		}
	}
}

func TestGuardRejectsUnsafeAndUnplannedQueries(t *testing.T) {
	queries := map[string]string{
		"write":                 "DELETE FROM customers",
		"multiple statements":   "SELECT id FROM customers; DELETE FROM customers",
		"unselected table":      "SELECT amount FROM orders",
		"restricted projection": "SELECT email FROM customers",
		"restricted filter":     "SELECT id FROM customers WHERE email = 'x'",
		"restricted order":      "SELECT id FROM customers ORDER BY email",
		"alias in where":        "SELECT id AS email FROM customers WHERE email = 'x'",
		"star":                  "SELECT * FROM customers",
		"qualified star":        "SELECT c.* FROM customers c",
		"union":                 "SELECT id FROM customers UNION SELECT id FROM orders",
		"subquery":              "SELECT id FROM customers WHERE id IN (SELECT customer_id FROM orders)",
		"derived table":         "SELECT id FROM (SELECT id FROM customers) c",
		"cross database":        "SELECT id FROM mysql.customers",
		"cross database column": "SELECT mysql.customers.id FROM customers",
		"locking read":          "SELECT id FROM customers FOR UPDATE",
		"shared lock":           "SELECT id FROM customers LOCK IN SHARE MODE",
		"file output":           "SELECT id FROM customers INTO OUTFILE '/tmp/out'",
		"sleep":                 "SELECT SLEEP(10) FROM customers",
		"file read":             "SELECT LOAD_FILE('/etc/passwd') FROM customers",
		"qualified function":    "SELECT business.custom_fn(id) FROM customers",
		"user variable":         "SELECT @secret FROM customers",
		"variable assignment":   "SELECT @x := id FROM customers",
		"unbound parameter":     "SELECT id FROM customers WHERE id = :v1",
		"deep offset":           "SELECT id FROM customers LIMIT 10001, 20",
		"negative limit":        "SELECT id FROM customers LIMIT -1",
		"index hint":            "SELECT id FROM customers USE INDEX (PRIMARY)",
		"optimizer hint":        "SELECT /*+ MAX_EXECUTION_TIME(999999) */ id FROM customers",
		"executable comment":    "SELECT /*!50000 SLEEP(10), */ id FROM customers",
	}
	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			if got, err := GuardSQL(query, testCatalog().ForRole("user"), customerPlan(), 200); err == nil {
				t.Fatalf("unsafe query accepted: %s => %s", query, got)
			}
		})
	}
}

func TestGuardValidAggregatesLimitsAndJoins(t *testing.T) {
	catalog := testCatalog().ForRole("user")
	for _, raw := range []string{
		"SELECT id FROM customers",
		"SELECT c.id FROM customers AS c WHERE c.registered_at >= '2026-11-24' ORDER BY c.id",
		"SELECT COUNT(*) AS total FROM customers WHERE registered_at < '2026-11-25'",
		"SELECT DATE(registered_at) AS day, COUNT(*) AS total FROM customers GROUP BY day ORDER BY total DESC",
		"SELECT id FROM customers LIMIT 100000",
		"```sql\nSELECT id FROM customers\n```",
	} {
		guarded, err := GuardSQL(raw, catalog, customerPlan(), 200)
		if err != nil || !strings.Contains(guarded, "limit 200") {
			t.Fatalf("valid query rejected or unbounded: %q => %q, %v", raw, guarded, err)
		}
		if again, err := GuardSQL(guarded, catalog, customerPlan(), 200); err != nil || again != guarded {
			t.Fatalf("guard is not idempotent: %q, %v", again, err)
		}
	}
	if got, err := GuardSQL("SELECT id FROM customers LIMIT 3", catalog, customerPlan(), 200); err != nil || !strings.HasSuffix(got, "limit 3") {
		t.Fatalf("explicit smaller limit was not preserved: %s, %v", got, err)
	}
	plan := customerPlan()
	plan.Tables = append(plan.Tables, Selection{Table: "orders", Columns: []string{"id", "customer_id", "amount", "status"}, Purpose: "paid orders"})
	valid := "SELECT c.id, SUM(o.amount) AS total FROM customers c JOIN orders o ON c.id = o.customer_id WHERE o.status = 'paid' GROUP BY c.id ORDER BY total DESC"
	if _, err := GuardSQL(valid, catalog, plan, 200); err != nil {
		t.Fatalf("valid join rejected: %v", err)
	}
	for _, query := range []string{
		"SELECT id FROM customers c JOIN orders o ON c.id = o.customer_id",
		"SELECT c.id FROM customers c, orders o WHERE c.id = o.customer_id",
		"SELECT c.id FROM customers c NATURAL JOIN orders o",
		"SELECT c.id FROM customers c JOIN orders o USING(id)",
		"SELECT id FROM customers",
	} {
		if _, err := GuardSQL(query, catalog, plan, 200); err == nil {
			t.Fatalf("ambiguous, implicit or incomplete join accepted: %s", query)
		}
	}
}

func TestClarificationAndHallucinationStopBeforeSQL(t *testing.T) {
	for _, test := range []struct {
		name string
		plan Plan
		code string
	}{
		{"clarify", Plan{Status: PlanClarify, Question: "新增注册还是登录活跃？"}, ""},
		{"hallucinated table", Plan{Status: PlanReady, Tables: []Selection{{Table: "missing", Columns: []string{"id"}, Purpose: "test"}}}, "invalid_schema_selection"},
		{"restricted field", Plan{Status: PlanReady, Tables: []Selection{{Table: "customers", Columns: []string{"email"}, Purpose: "test"}}}, "invalid_schema_selection"},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			engine := testEngine(test.plan, "SELECT id FROM customers")
			engine.Generate = func(_ context.Context, system, input string) (string, error) {
				calls++
				if strings.Contains(input, "email") || strings.Contains(input, "private_audit") {
					t.Fatal("unauthorized schema reached the model")
				}
				data, _ := json.Marshal(test.plan)
				return string(data), nil
			}
			trace, err := engine.Prepare(context.Background(), "查询客户", "user")
			if calls != 1 || trace.ErrorCode != test.code || (err != nil) != (test.code != "") {
				t.Fatalf("unexpected plan outcome: calls=%d trace=%+v err=%v", calls, trace, err)
			}
			if test.code == "" && trace.Status != "need_clarification" {
				t.Fatal("ambiguous request did not request clarification")
			}
		})
	}
}

func TestExecutionRevalidatesAndRecordsWithoutRows(t *testing.T) {
	engine := testEngine(customerPlan(), "SELECT id FROM customers")
	directory := t.TempDir()
	engine.Recorder = DirectoryRecorder{Directory: directory}
	calls := 0
	engine.Executor = func(ctx context.Context, sql string) (string, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok || !strings.HasSuffix(sql, "limit 200") {
			t.Fatal("executor received an unbounded request")
		}
		return `{"content":[{"type":"text","text":"[{\"id\":\"opaque-customer-value\"}]"},{"type":"text","text":"Query execution time: 1.23 ms"}],"isError":false}`, nil
	}
	trace, err := engine.Prepare(context.Background(), "客户编号", "user")
	if err != nil || trace.Status != "need_approval" || calls != 0 {
		t.Fatalf("prepare executed SQL or failed: %+v, %v", trace, err)
	}
	result, err := engine.Execute(context.Background(), trace, "user")
	if err != nil || result != `[{"id":"opaque-customer-value"}]` || calls != 1 || trace.Status != "executed" {
		t.Fatalf("execute failed: %q %+v %v", result, trace, err)
	}
	data, err := os.ReadFile(filepath.Join(directory, trace.ID+".json"))
	if err != nil || strings.Contains(string(data), "opaque-customer-value") || !strings.Contains(string(data), "revalidate_before_execute") {
		t.Fatalf("trace missing or contains raw rows: %s, %v", data, err)
	}
	if _, err := engine.Execute(context.Background(), trace, "user"); err == nil || calls != 1 {
		t.Fatal("completed execution was replayed")
	}
}

func TestStaleApprovalsAndTamperingCannotExecute(t *testing.T) {
	for _, change := range []string{"role", "policy", "schema", "row limit", "model", "sql"} {
		t.Run(change, func(t *testing.T) {
			engine := testEngine(customerPlan(), "SELECT id FROM customers")
			trace, err := engine.Prepare(context.Background(), "客户编号", "user")
			if err != nil {
				t.Fatal(err)
			}
			role := "user"
			switch change {
			case "role":
				role = "admin"
			case "policy":
				engine.Catalog.Tables[0].AllowedRoles = []string{"admin"}
			case "schema":
				engine.Catalog.Version = "v2"
			case "row limit":
				engine.MaxRows = 10
			case "model":
				engine.ModelVersion = "v2"
			case "sql":
				trace.SQL = "DELETE FROM customers"
			}
			engine.Executor = func(context.Context, string) (string, error) {
				t.Fatal("stale or tampered approval reached the database")
				return "", nil
			}
			if _, err := engine.Execute(context.Background(), trace, role); err == nil {
				t.Fatal("stale or tampered approval accepted")
			}
		})
	}
}

type failingRecorder struct{}

func (failingRecorder) Save(*Trace) error { return errors.New("disk unavailable") }

func TestTraceFailureAndTimeout(t *testing.T) {
	engine := testEngine(customerPlan(), "SELECT id FROM customers")
	trace, err := engine.Prepare(context.Background(), "客户编号", "user")
	if err != nil {
		t.Fatal(err)
	}
	engine.Recorder = failingRecorder{}
	engine.Executor = func(context.Context, string) (string, error) {
		t.Fatal("query executed without a durable execution-intent trace")
		return "", nil
	}
	if _, err := engine.Execute(context.Background(), trace, "user"); err == nil {
		t.Fatal("trace failure was ignored")
	}
	engine = testEngine(customerPlan(), "SELECT id FROM customers")
	engine.QueryTimeout = time.Millisecond
	engine.Executor = func(ctx context.Context, _ string) (string, error) { <-ctx.Done(); return "", ctx.Err() }
	trace, err = engine.Prepare(context.Background(), "客户编号", "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Execute(context.Background(), trace, "user"); !errors.Is(err, context.DeadlineExceeded) || trace.Status != "execution_error" {
		t.Fatalf("timeout not enforced: %+v, %v", trace, err)
	}
}

func TestResultComparisonAndMCPFailures(t *testing.T) {
	for _, test := range []struct {
		left, right    string
		ordered, equal bool
	}{
		{`[{"n":1},{"n":2}]`, `[{"n":2.0},{"n":1.0}]`, false, true},
		{`[{"n":1},{"n":2}]`, `[{"n":2},{"n":1}]`, true, false},
		{`[{"n":1},{"n":1}]`, `[{"n":1}]`, false, false},
		{`[{"n":null}]`, `[{"n":"null"}]`, false, false},
		{`[{"n":42}]`, `[{"n":"42"}]`, false, false},
		{`[{"n":9007199254740993}]`, `[{"n":9007199254740992}]`, false, false},
		{`[]`, `{"rows":[]}`, false, true},
	} {
		left, err1 := CanonicalResult(test.left, test.ordered)
		right, err2 := CanonicalResult(test.right, test.ordered)
		if err1 != nil || err2 != nil || (left == right) != test.equal {
			t.Fatalf("comparison failed for %s and %s: %q %q %v %v", test.left, test.right, left, right, err1, err2)
		}
	}
	for _, raw := range []string{`{"isError":true}`, `{"content":[{"type":"text","text":"permission denied"}],"isError":true}`, `"42"`, `[1,2]`, `[] []`} {
		if _, err := CanonicalResult(raw, false); err == nil {
			t.Fatalf("invalid or failed database response accepted: %s", raw)
		}
	}
}

func TestEvaluatorFindsWrongResultsAndReportsUnevaluated(t *testing.T) {
	engine := testEngine(customerPlan(), "SELECT COUNT(*) AS total FROM customers")
	item := EvalCase{ID: "count", Question: "客户数，列名 total", Role: "user", ExpectedStatus: "need_approval", ExpectedTables: []string{"customers"}, ExpectedResult: json.RawMessage(`[{"total":41}]`)}
	result := EvaluateCase(context.Background(), engine, item, true)
	if result.Passed || !result.SelectionCorrect || !result.ResultEvaluated || result.ResultCorrect {
		t.Fatalf("wrong query result was not detected: %+v", result)
	}
	result = EvaluateCase(context.Background(), engine, item, false)
	if !result.Passed || result.ResultEvaluated || result.ResultCorrect {
		t.Fatalf("planning-only run fabricated result accuracy: %+v", result)
	}
	item.ExpectedResult = json.RawMessage(`[{"total":42.0}]`)
	if result := EvaluateCase(context.Background(), engine, item, true); !result.Passed {
		t.Fatalf("correct numeric result failed: %+v", result)
	}
}

func TestRegressionDetectsIndividualLosses(t *testing.T) {
	baseline := EvalReport{DatasetHash: "same", Execution: true, Cases: []EvalResult{{ID: "a", Passed: true}, {ID: "b", Passed: false}}}
	current := EvalReport{DatasetHash: "same", Execution: true, Cases: []EvalResult{{ID: "a", Passed: false}, {ID: "b", Passed: true}}}
	if CheckRegression(baseline, current) == nil {
		t.Fatal("same aggregate pass count concealed a per-case regression")
	}
	current = baseline
	current.Execution = false
	if CheckRegression(baseline, current) == nil {
		t.Fatal("incompatible execution modes were compared")
	}
}

func TestExampleDatasetAndExactApproval(t *testing.T) {
	catalog, err := LoadCatalog(filepath.Join("..", "..", "config", "sql_agent.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "sqlagent", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []EvalCase
	if err := DecodeJSON(string(data), &cases); err != nil {
		t.Fatal(err)
	}
	if err := ValidateCases(cases, catalog, 200); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"YES", " yes ", "执行", "批准执行"} {
		if !IsApproval(value) {
			t.Fatalf("approval rejected: %q", value)
		}
	}
	for _, value := range []string{"yesterday", "not YES", "YES; DROP TABLE customers", "NO", ""} {
		if IsApproval(value) {
			t.Fatalf("non-approval accepted: %q", value)
		}
	}
}
