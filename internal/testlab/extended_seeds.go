package testlab

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

func procurementFixture() extendedFixture {
	suppliers, products, orders, lines, receipts, invoices := [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}
	for i := 1; i <= 24; i++ {
		name := fmt.Sprintf("合成供应商%02d", i)
		if i <= 2 {
			name = "联创供应商"
		}
		suppliers = append(suppliers, []any{i, name, []string{"CN", "US", "DE"}[i%3]})
	}
	for i := 1; i <= 18; i++ {
		products = append(products, []any{i, fmt.Sprintf("MAT-%03d", i), fmt.Sprintf("合成物料%02d", i%7)})
	}
	received, billed := map[string]int{}, map[string]int{}
	partial, cancelled, october, overdue, zeros := 0, 0, 0, 0, 0
	skuUnits := map[string]int{}
	type dated struct {
		id int
		at string
	}
	latest := []dated{}
	for i := 1; i <= 240; i++ {
		currency := currencies[(i-1)%3]
		received[currency] += 0
		billed[currency] += 0
		status := "approved"
		if i%10 == 0 {
			status = "cancelled"
			cancelled++
		}
		at := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC).Add(time.Duration((i-1)%35) * 24 * time.Hour).Format("2006-01-02 15:04:05")
		switch i {
		case 1:
			at = "2026-09-30 23:59:59"
		case 2:
			at = "2026-10-01 00:00:00"
		case 3:
			at = "2026-10-31 23:59:59"
		case 4:
			at = "2026-11-01 00:00:00"
		}
		if at >= "2026-10-01" && at < "2026-11-01" {
			october++
		}
		latest = append(latest, dated{i, at})
		due := []string{"2026-11-26", "2026-11-27", "2026-11-28"}[i%3]
		total := 0
		for j := 1; j <= 2; j++ {
			lineID := (i-1)*2 + j
			product := (i+j)%18 + 1
			q := 5 + (i+j)%6
			price := 100 + (product*37)%900
			total += q * price
			lines = append(lines, []any{lineID, i, product, q, money(price)})
			if status == "approved" {
				skuUnits[fmt.Sprintf("MAT-%03d", product)] += q
			}
			accepted := 0
			if status == "approved" {
				mode := i % 4
				switch mode {
				case 0:
					accepted = q
				case 1:
					accepted = q / 2
				case 2:
					accepted = q - 1
				case 3:
					accepted = 0
				}
				if accepted > 0 {
					first := accepted / 2
					second := accepted - first
					if mode == 2 {
						second = q - first
					}
					receipts = append(receipts, []any{len(receipts) + 1, lineID, "posted", first, at}, []any{len(receipts) + 2, lineID, "posted", second, at})
					if mode == 2 {
						receipts = append(receipts, []any{len(receipts) + 1, lineID, "posted", -1, at})
					}
				}
				if accepted > 0 && accepted < q {
					partial++
				}
				if due < "2026-11-27" && accepted < q {
					overdue++
				}
				received[currency] += accepted * price
			}
			if lineID%11 == 0 {
				receipts = append(receipts, []any{len(receipts) + 1, lineID, "posted", 0, at})
				zeros++
			}
			if lineID%7 == 0 {
				receipts = append(receipts, []any{len(receipts) + 1, lineID, "rejected", q, at})
			}
		}
		orders = append(orders, []any{i, (i-1)%20 + 1, currency, status, at, due, money(total)})
		if status == "approved" && i%5 != 0 {
			first := total / 3
			second := total - first
			if i%7 == 0 {
				second = 0
			}
			invoices = append(invoices, []any{len(invoices) + 1, i, "posted", money(first), "2026-10-15"})
			if second > 0 {
				invoices = append(invoices, []any{len(invoices) + 1, i, "posted", money(second), "2026-10-16"})
			}
			billed[currency] += first + second
		}
		if i%9 == 0 {
			invoices = append(invoices, []any{len(invoices) + 1, i, "void", money(total), "2026-10-17"})
		}
	}
	sort.Slice(latest, func(i, j int) bool {
		if latest[i].at == latest[j].at {
			return latest[i].id > latest[j].id
		}
		return latest[i].at > latest[j].at
	})
	latestRows := []map[string]any{}
	for _, x := range latest[:3] {
		latestRows = append(latestRows, map[string]any{"id": x.id})
	}
	keys := []string{}
	for k := range skuUnits {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if skuUnits[keys[i]] == skuUnits[keys[j]] {
			return keys[i] < keys[j]
		}
		return skuUnits[keys[i]] > skuUnits[keys[j]]
	})
	top := []map[string]any{}
	for _, k := range keys[:5] {
		top = append(top, map[string]any{"sku": k, "ordered_units": fmt.Sprint(skuUnits[k])})
	}
	return extendedFixture{tables: []seedTable{
		{"suppliers", "id,name,country_code", suppliers}, {"products", "id,sku,name", products}, {"orders", "id,supplier_id,currency,status,ordered_at,due_on,total_amount", orders},
		{"order_lines", "id,order_id,product_id,quantity,unit_price", lines}, {"receipts", "id,line_id,status,quantity_delta,received_at", receipts}, {"invoices", "id,order_id,status,amount,issued_on", invoices},
	}, expected: map[string]json.RawMessage{
		"purchase_count": oracle(map[string]any{"total": 240}), "cancelled_count": oracle(map[string]any{"cancelled_count": cancelled}), "partial_receipts": oracle(map[string]any{"partial_lines": partial}),
		"received_currency": groupedMoney(received, "received_total"), "billed_currency": groupedMoney(billed, "billed_total"), "unused_suppliers": oracle(map[string]any{"supplier_count": 4}), "latest_purchase": oracle(latestRows...),
		"october_boundary": oracle(map[string]any{"total": october}), "top_materials": oracle(top...), "overdue_lines": oracle(map[string]any{"overdue_lines": overdue}), "empty_sum_null": oracle(map[string]any{"amount_total": nil}), "zero_receipts": oracle(map[string]any{"zero_events": zeros}),
	}}
}

func lendingFixture() extendedFixture {
	borrowers, loans, schedules, payments, allocations, snapshots := [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}
	for i := 1; i <= 36; i++ {
		name := fmt.Sprintf("合成借款人%02d", i)
		if i <= 2 {
			name = "王测试"
		}
		borrowers = append(borrowers, []any{i, name, []string{"retail", "micro"}[i%2]})
	}
	principal, interest, history, paid := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	active, overdue, boundary, late := 0, 0, 0, 0
	paidPrincipal, paidInterest := map[int]int{}, map[int]int{}
	for i := 1; i <= 128; i++ {
		currency := currencies[(i-1)%3]
		principal[currency] += 0
		interest[currency] += 0
		history[currency] += 0
		paid[currency] += 0
		closed := i%8 == 0
		status := "active"
		if closed {
			status = "closed"
		} else {
			active++
		}
		p := 10000 + i*11
		intr := 200 + i%17
		loans = append(loans, []any{i, (i-1)%32 + 1, currency, status, money(p * 4), fmt.Sprintf("2026-08-%02d", (i-1)%28+1)})
		for j := 1; j <= 4; j++ {
			sid := (i-1)*4 + j
			schedules = append(schedules, []any{sid, i, j, []string{"2026-09-01", "2026-10-01", "2026-11-01", "2026-12-01"}[j-1], money(p), money(intr)})
		}
		addPayment := func(status, date string, parts [][3]int) {
			amount := 0
			pid := len(payments) + 1
			for _, part := range parts {
				sid := (i-1)*4 + part[0]
				amount += part[1] + part[2]
				allocations = append(allocations, []any{len(allocations) + 1, pid, sid, money(part[1]), money(part[2])})
				if status == "settled" {
					paidPrincipal[sid] += part[1]
					paidInterest[sid] += part[2]
				}
			}
			payments = append(payments, []any{pid, i, currency, status, money(amount), date})
			if status == "settled" {
				paid[currency] += amount
				if date > "2026-09-01" {
					late++
				}
			}
		}
		if closed {
			parts := [][3]int{}
			for j := 1; j <= 4; j++ {
				parts = append(parts, [3]int{j, p, intr})
			}
			addPayment("settled", "2026-09-05", parts)
		} else {
			addPayment("settled", "2026-09-01", [][3]int{{1, p / 2, intr / 2}})
			addPayment("settled", "2026-10-05", [][3]int{{1, p - p/2, intr - intr/2}, {2, p / 2, intr / 2}})
			if i%3 == 0 {
				addPayment("settled", "2026-10-15", [][3]int{{2, p - p/2, intr - intr/2}})
			}
			addPayment("failed", "2026-11-05", [][3]int{{3, p, intr}})
			if i%5 == 0 {
				addPayment("reversed", "2026-11-06", [][3]int{{3, p, intr}})
			}
		}
		for j := 1; j <= 4; j++ {
			sid := (i-1)*4 + j
			left := p - paidPrincipal[sid]
			principal[currency] += left
			interest[currency] += intr - paidInterest[sid]
			if j <= 3 && left > 0 {
				overdue++
			}
			if j == 3 && left > 0 {
				boundary++
			}
		}
		for k, date := range []string{"2026-09-01", "2026-10-01"} {
			value := p * (4 - k)
			snapshots = append(snapshots, []any{len(snapshots) + 1, i, date, money(value)})
			if k == 1 {
				history[currency] += value
			}
		}
	}
	type contract struct {
		id   int
		date string
	}
	latest := []contract{}
	for i := 1; i <= 128; i++ {
		latest = append(latest, contract{i, fmt.Sprintf("2026-08-%02d", (i-1)%28+1)})
	}
	sort.Slice(latest, func(i, j int) bool {
		if latest[i].date == latest[j].date {
			return latest[i].id > latest[j].id
		}
		return latest[i].date > latest[j].date
	})
	rows := []map[string]any{}
	for _, l := range latest[:3] {
		rows = append(rows, map[string]any{"id": l.id})
	}
	return extendedFixture{tables: []seedTable{{"borrowers", "id,name,segment", borrowers}, {"loans", "id,borrower_id,currency,status,principal_amount,opened_on", loans}, {"schedules", "id,loan_id,installment_no,due_on,principal_due,interest_due", schedules}, {"payments", "id,loan_id,currency,status,amount,paid_on", payments}, {"allocations", "id,payment_id,schedule_id,principal_paid,interest_paid", allocations}, {"daily_snapshots", "id,loan_id,snapshot_on,principal_outstanding", snapshots}}, expected: map[string]json.RawMessage{
		"active_loans": oracle(map[string]any{"active_count": active}), "outstanding_principal": groupedMoney(principal, "principal_total"), "outstanding_interest": groupedMoney(interest, "interest_total"), "overdue_installments": oracle(map[string]any{"overdue_count": overdue}), "due_boundary": oracle(map[string]any{"due_count": boundary}), "historical_principal": groupedMoney(history, "principal_total"), "settled_payments": groupedMoney(paid, "paid_total"), "late_payment_events": oracle(map[string]any{"late_payments": late}), "borrowers_without_loans": oracle(map[string]any{"borrower_count": 4}), "closed_balance_check": oracle(map[string]any{"inconsistent_count": 0}), "latest_contracts": oracle(rows...), "empty_average_null": oracle(map[string]any{"average_interest": nil}),
	}}
}

func telemetryFixture() extendedFixture {
	sites, devices, readings, usage, tariffs, alerts := [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}
	for i := 1; i <= 4; i++ {
		currency := []string{"CNY", "USD", "EUR", "CNY"}[i-1]
		sites = append(sites, []any{i, fmt.Sprintf("合成站点%d", i), []string{"Asia/Shanghai", "America/Los_Angeles", "Europe/Berlin", "Asia/Shanghai"}[i-1], currency})
		tariffs = append(tariffs, []any{len(tariffs) + 1, i, "2026-09-01", "2026-11-01", fmt.Sprintf("0.%04d", 5000+i*100)}, []any{len(tariffs) + 2, i, "2026-11-01", "2027-01-01", fmt.Sprintf("0.%04d", 6000+i*100)})
	}
	for i := 1; i <= 48; i++ {
		status := "active"
		if i%12 == 0 {
			status = "retired"
		}
		name := fmt.Sprintf("合成电表%02d", i)
		if i <= 4 {
			name = "主电表"
		}
		devices = append(devices, []any{i, (i-1)%4 + 1, name, status})
	}
	validCount, duplicates, dst, late, unknown, zero := 0, 0, 0, 0, 0, 0
	var normalizedMilli int64
	const startID int64 = 9007199254740993
	lastID := startID
	for i := 1; i <= 4096; i++ {
		id := startID + int64(len(readings))
		device := (i-1)%48 + 1
		atTime := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC).Add(time.Duration(i%72) * time.Hour)
		receivedTime := atTime.Add(10 * time.Minute)
		if i%9 == 0 {
			receivedTime = atTime.Add(25 * time.Hour)
		}
		quality := "valid"
		if i%17 == 0 {
			quality = "invalid"
		}
		var unit any = "kWh"
		value := (i%500 + 1) * 1000
		if i%2 == 0 {
			unit = "Wh"
		}
		if i%13 == 0 {
			value = 0
		}
		var stored any = milli(value)
		if i%19 == 0 {
			stored = nil
		}
		if i%23 == 0 {
			unit = nil
		}
		row := []any{id, fmt.Sprintf("event-%05d", i), device, atTime.Format("2006-01-02 15:04:05"), receivedTime.Format("2006-01-02 15:04:05"), quality, unit, stored}
		readings = append(readings, row)
		lastID = id
		if i%6 == 0 {
			copyRow := append([]any{}, row...)
			lastID = startID + int64(len(readings))
			copyRow[0] = lastID
			copyRow[4] = receivedTime.Add(time.Hour).Format("2006-01-02 15:04:05")
			readings = append(readings, copyRow)
			duplicates++
		}
		if quality == "valid" {
			validCount++
			if row[3].(string) >= "2026-11-01 08:00:00" && row[3].(string) < "2026-11-01 10:00:00" {
				dst++
			}
			if i%9 == 0 {
				late++
			}
			if unit == nil || stored == nil {
				unknown++
			} else {
				n := int64(value)
				if unit == "Wh" {
					n /= 1000
				}
				normalizedMilli += n
				if n == 0 {
					zero++
				}
			}
		}
	}
	missingUsage, zeroUsage, unresolved := 0, 0, 0
	costs := map[string]int64{}
	for d := 1; d <= 48; d++ {
		site := (d-1)%4 + 1
		currency := []string{"CNY", "USD", "EUR", "CNY"}[site-1]
		for j, date := range []string{"2026-10-31", "2026-11-01", "2026-11-02"} {
			id := len(usage) + 1
			hundredths := d*17 + (j+1)*23
			var amount any = money(hundredths)
			if id%11 == 0 {
				amount = nil
				missingUsage++
			} else if id%7 == 0 {
				hundredths = 0
				amount = "0.00"
				zeroUsage++
			}
			usage = append(usage, []any{id, d, date, amount})
			if amount != nil {
				rate := int64(5000 + site*100)
				if j > 0 {
					rate = int64(6000 + site*100)
				}
				costs[currency] += int64(hundredths) * rate
			}
		}
		for j := 0; j < 2; j++ {
			id := len(alerts) + 1
			var resolved any = "2026-11-03 12:00:00"
			if id%3 == 0 {
				resolved = nil
				unresolved++
			}
			alerts = append(alerts, []any{id, d, []string{"warning", "critical"}[j], "2026-11-02 10:00:00", resolved})
		}
	}
	keys := []string{}
	for key := range costs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	costRows := []map[string]any{}
	for _, key := range keys {
		cents := (costs[key] + 5000) / 10000
		costRows = append(costRows, map[string]any{"currency": key, "cost_total": fmt.Sprintf("%d.%02d", cents/100, cents%100)})
	}
	return extendedFixture{tables: []seedTable{{"sites", "id,name,timezone,currency", sites}, {"devices", "id,site_id,name,status", devices}, {"readings", "id,event_key,device_id,occurred_at,received_at,quality,unit,reading_value", readings}, {"daily_usage", "id,device_id,usage_on,usage_kwh", usage}, {"tariffs", "id,site_id,valid_from,valid_to,price_per_kwh", tariffs}, {"alerts", "id,device_id,severity,opened_at,resolved_at", alerts}}, expected: map[string]json.RawMessage{
		"duplicate_deliveries": oracle(map[string]any{"duplicate_rows": duplicates}), "valid_logical_readings": oracle(map[string]any{"reading_count": validCount}), "dst_utc_window": oracle(map[string]any{"reading_count": dst}), "late_delivery": oracle(map[string]any{"late_count": late}), "unknown_normalized_values": oracle(map[string]any{"unknown_count": unknown}), "measured_zero_values": oracle(map[string]any{"zero_count": zero}), "reading_value_sum": oracle(map[string]any{"reading_sum": fmt.Sprintf("%d.%03d", normalizedMilli/1000, normalizedMilli%1000)}), "historical_energy_cost": oracle(costRows...), "missing_daily_usage": oracle(map[string]any{"missing_count": missingUsage}), "zero_daily_usage": oracle(map[string]any{"zero_count": zeroUsage}), "unresolved_alerts": oracle(map[string]any{"unresolved_count": unresolved}), "bigint_identity": oracle(map[string]any{"id": lastID}),
	}}
}
