package testlab

import (
	"encoding/json"
	"sql-agent/internal/sqlagent"
)

// ExtendedHoldout is frozen after the first optimization and evaluated once.
// No prompt changes may be justified by these results in the same experiment.
func ExtendedHoldout() map[string]struct {
	Cases    []sqlagent.EvalCase
	Expected map[string]json.RawMessage
} {
	out := map[string]struct {
		Cases    []sqlagent.EvalCase
		Expected map[string]json.RawMessage
	}{}
	p := procurementFixture()
	returned, unreceived := 0, 0
	approved := map[string]int{}
	accepted := map[int]int{}
	for _, table := range p.tables {
		if table.name == "receipts" {
			for _, r := range table.rows {
				if r[2] == "posted" {
					accepted[r[1].(int)] += r[3].(int)
				}
				if r[3].(int) < 0 {
					returned++
				}
			}
		}
	}
	for _, table := range p.tables {
		if table.name == "orders" {
			for _, r := range table.rows {
				if r[3] == "approved" {
					approved[r[2].(string)]++
				}
			}
		}
		if table.name == "order_lines" {
			for _, r := range table.rows {
				if accepted[r[0].(int)] == 0 {
					unreceived++
				}
			}
		}
	}
	out["procurement"] = struct {
		Cases    []sqlagent.EvalCase
		Expected map[string]json.RawMessage
	}{Cases: []sqlagent.EvalCase{
		query("holdout_returns", "采购原始收货事件中，数量变化为负数的退货记录有多少条？输出 return_events。", "SELECT COUNT(*) AS return_events FROM receipts WHERE quantity_delta<0", false, "receipts"),
		query("holdout_unreceived", "采购明细中，当前净收货件数恰好为0的有多少条？包括已取消订单的明细，输出 unreceived_lines。", "SELECT COUNT(*) AS unreceived_lines FROM v_receipt_balances WHERE accepted_units=0", false, "v_receipt_balances"),
		query("holdout_approved_currency", "采购业务按币种统计已批准的采购订单数，输出 currency、order_count，按币种升序。", "SELECT currency,COUNT(*) AS order_count FROM orders WHERE status='approved' GROUP BY currency ORDER BY currency", true, "orders"),
	}, Expected: map[string]json.RawMessage{"holdout_returns": oracle(map[string]any{"return_events": returned}), "holdout_unreceived": oracle(map[string]any{"unreceived_lines": unreceived}), "holdout_approved_currency": oracle(map[string]any{"currency": "CNY", "order_count": approved["CNY"]}, map[string]any{"currency": "EUR", "order_count": approved["EUR"]}, map[string]any{"currency": "USD", "order_count": approved["USD"]})}}
	l := lendingFixture()
	reversed, failed, closed := 0, 0, 0
	for _, table := range l.tables {
		if table.name == "payments" {
			for _, r := range table.rows {
				if r[3] == "reversed" {
					reversed++
				}
				if r[3] == "failed" {
					failed++
				}
			}
		}
		if table.name == "loans" {
			for _, r := range table.rows {
				if r[3] == "closed" {
					closed++
				}
			}
		}
	}
	out["lending"] = struct {
		Cases    []sqlagent.EvalCase
		Expected map[string]json.RawMessage
	}{Cases: []sqlagent.EvalCase{
		query("holdout_reversed", "贷款业务原始还款流水中，reversed状态有多少笔？输出 reversed_count，不把它们计为成功。", "SELECT COUNT(*) AS reversed_count FROM payments WHERE status='reversed'", false, "payments"),
		query("holdout_failed", "贷款业务有多少笔failed还款尝试？输出 failed_count，不统计settled或reversed。", "SELECT COUNT(*) AS failed_count FROM payments WHERE status='failed'", false, "payments"),
		query("holdout_closed", "贷款合同中已结清closed状态有多少份？输出 closed_count。", "SELECT COUNT(*) AS closed_count FROM loans WHERE status='closed'", false, "loans"),
	}, Expected: map[string]json.RawMessage{"holdout_reversed": oracle(map[string]any{"reversed_count": reversed}), "holdout_failed": oracle(map[string]any{"failed_count": failed}), "holdout_closed": oracle(map[string]any{"closed_count": closed})}}
	t := telemetryFixture()
	active, invalid := 0, map[string]bool{}
	var minID int64 = 1<<63 - 1
	for _, table := range t.tables {
		if table.name == "devices" {
			for _, r := range table.rows {
				if r[3] == "active" {
					active++
				}
			}
		}
		if table.name == "readings" {
			for _, r := range table.rows {
				if r[5] == "invalid" {
					invalid[r[1].(string)] = true
				}
				if id := r[0].(int64); id < minID {
					minID = id
				}
			}
		}
	}
	out["telemetry"] = struct {
		Cases    []sqlagent.EvalCase
		Expected map[string]json.RawMessage
	}{Cases: []sqlagent.EvalCase{
		query("holdout_active_devices", "设备遥测业务中状态为active的设备有多少台？输出 active_devices。", "SELECT COUNT(*) AS active_devices FROM devices WHERE status='active'", false, "devices"),
		query("holdout_invalid_events", "电表原始事件中quality为invalid的不同event_key数量是多少？输出 invalid_events，重复投递只算一次。", "SELECT COUNT(DISTINCT event_key) AS invalid_events FROM readings WHERE quality='invalid'", false, "readings"),
		query("holdout_min_id", "电表原始记录的最小整数id是什么？只输出id，保留完整整数精度，不按读数大小排序。", "SELECT MIN(id) AS id FROM readings", false, "readings"),
	}, Expected: map[string]json.RawMessage{"holdout_active_devices": oracle(map[string]any{"active_devices": active}), "holdout_invalid_events": oracle(map[string]any{"invalid_events": len(invalid)}), "holdout_min_id": oracle(map[string]any{"id": minID})}}
	return out
}
