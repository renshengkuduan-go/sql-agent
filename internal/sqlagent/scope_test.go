package sqlagent

import (
	"context"
	"testing"
)

func TestExplicitAllScopeRejectsInventedStatusButKeepsTimeAndExplicitFilters(t *testing.T) {
	for _, c := range []struct {
		q, sql string
		reject bool
	}{
		{"统计2026年10月的全部采购订单数", "SELECT COUNT(*) FROM orders WHERE status='approved' AND ordered_at>='2026-10-01'", true},
		{"统计不按支付状态筛选的全部订单数", "SELECT COUNT(*) FROM orders WHERE status='paid'", true},
		{"统计全部采购订单，包括已取消订单", "SELECT COUNT(*) FROM orders WHERE status='approved'", true},
		{"统计2026年10月的全部采购订单数", "SELECT COUNT(*) FROM orders WHERE ordered_at>='2026-10-01' AND ordered_at<'2026-11-01'", false},
		{"统计全部已批准采购订单", "SELECT COUNT(*) FROM orders WHERE status='approved'", false},
		{"统计未付款的订单，包括已取消订单", "SELECT COUNT(*) FROM orders WHERE status IN ('pending','cancelled')", false},
		{"统计从未有过采购订单的供应商数量", "SELECT COUNT(*) FROM suppliers s LEFT JOIN orders o ON s.id=o.supplier_id AND o.status!='cancelled' WHERE o.id IS NULL", true},
		{"统计从未有过采购订单的供应商数量", "SELECT COUNT(*) FROM suppliers s LEFT JOIN orders o ON s.id=o.supplier_id WHERE o.id IS NULL", false},
		{"统计从未有过有效采购订单的供应商数量", "SELECT COUNT(*) FROM suppliers s LEFT JOIN orders o ON s.id=o.supplier_id AND o.status='approved' WHERE o.id IS NULL", false},
		{"统计全部订单，包括已取消订单", "SELECT COUNT(*) FROM suppliers s JOIN orders o ON s.id=o.supplier_id AND o.status='approved'", true},
		{"电表原始读数中数值最大的id是什么？", "SELECT id FROM readings ORDER BY reading_value DESC LIMIT 1", true},
		{"电表原始读数中数值最大的id是什么？", "SELECT id FROM readings ORDER BY id DESC LIMIT 1", false},
		{"电表原始读数中数值最大的id是什么？", "SELECT MAX(id) AS id FROM readings", false},
		{"电表原始记录只输出原始整数列id。", "SELECT MAX(id) AS max_id FROM readings", true},
		{"电表原始记录只输出原始整数列id。", "SELECT MAX(id) AS id FROM readings", false},
		{"查询名为联创供应商的采购总额。", "SELECT SUM(amount) FROM orders WHERE name='联创'", true},
		{"查询名为联创供应商的采购总额。", "SELECT SUM(amount) FROM orders WHERE name='联创供应商'", false},
		{"合计金额，输出 total_cny。", "SELECT SUM(amount) AS total_cny,COUNT(*) AS diagnostics FROM orders", true},
		{"合计金额，输出 total_cny。", "SELECT SUM(amount) AS total_cny FROM orders", false},
		{"输出 currency、amount_total，并按币种升序。", "SELECT currency,SUM(amount) AS amount_total FROM orders GROUP BY currency ORDER BY currency", false},
	} {
		if err := ValidateQuestionScope(c.q, c.sql); (err != nil) != c.reject {
			t.Fatal(c, err)
		}
	}
}

func TestPlanningRepairsImplicitStateFilterBeforeApproval(t *testing.T) {
	e := loopEngine(t, scriptedAction{"select_schema", `{"tables":[{"table":"orders","columns":["id","status"],"purpose":"全部订单计数"}]}`}, scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM orders WHERE status='active'}`}, scriptedAction{"check_sql", `{"sql":"SELECT COUNT(id) AS total FROM orders"}`}, scriptedAction{"explain_sql", `{}`}, scriptedAction{"request_approval", `{}`})
	trace, err := e.Prepare(context.Background(), "统计全部订单记录", "user")
	if err != nil || trace.Status != "need_approval" || trace.Actions[1].Status != "error" {
		t.Fatal(trace, err)
	}
}
