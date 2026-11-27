package dbpolicy

import (
	"errors"
	"sql-agent/internal/sqlagent"
	"strings"
	"testing"
	"time"
)

func TestCostChecksNestedPlansAndRejectsMalformedNumbers(t *testing.T) {
	valid := `{"query_block":{"cost_info":{"query_cost":"8.50"},"nested_loop":[{"table":{"rows_examined_per_scan":10,"rows_produced_per_join":20}},{"table":{"rows_examined_per_scan":5,"rows_produced_per_join":50}}]}}`
	cost, err := CheckJSON([]byte(valid), 100, 10)
	if err != nil || cost.EstimatedRows != 50 || cost.QueryCost != 8.5 {
		t.Fatalf("bad cost: %+v %v", cost, err)
	}
	if _, err := CheckJSON([]byte(valid), 40, 10); !errors.Is(err, sqlagent.ErrQueryCostLimit) {
		t.Fatal("row budget ignored")
	}
	if _, err := CheckJSON([]byte(valid), 100, 8); !errors.Is(err, sqlagent.ErrQueryCostLimit) {
		t.Fatal("cost budget ignored")
	}
	for _, raw := range []string{`{}`, `{"query_block":{}}`, `{"query_block":{"cost_info":{"query_cost":"NaN"}}}`, `{"query_block":{"table":{"rows_examined_per_scan":-1}}}`, `{"query_block":{"table":{"rows_produced_per_join":"Infinity"}}}`} {
		if _, err := CheckJSON([]byte(raw), 100, 10); err == nil {
			t.Fatalf("invalid plan accepted: %s", raw)
		}
	}
	if _, err := CheckJSON([]byte(`{"query_block":{"message":"No matching rows after partition pruning"}}`), 100, 10); err != nil {
		t.Fatal(err)
	}
}
func TestTrustedTimeoutDirective(t *testing.T) {
	got := TimedSELECT("select id from orders limit 200", 10*time.Second)
	if !strings.Contains(got, "MAX_EXECUTION_TIME(10000)") || !strings.HasSuffix(got, "id from orders limit 200") {
		t.Fatal("server-side execution limit missing")
	}
}
