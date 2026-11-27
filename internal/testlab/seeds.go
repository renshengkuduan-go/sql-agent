package testlab

import (
	"context"
	"database/sql"
	"fmt"
	"time"
	_ "time/tzdata"
)

var base = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func stamp(hour int) string {
	return base.Add(time.Duration(hour) * time.Hour).Format("2006-01-02 15:04:05")
}
func day(n int) string {
	return time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, n).Format("2006-01-02")
}
func money(cents int) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }
func optional(value any, missing bool) any {
	if missing {
		return nil
	}
	return value
}

var currencies = []string{"CNY", "USD", "EUR"}

type seedTable struct {
	name, columns string
	rows          [][]any
}

func insertAll(ctx context.Context, tx *sql.Tx, tables ...seedTable) error {
	for _, table := range tables {
		if err := insert(ctx, tx, table.name, table.columns, table.rows); err != nil {
			return fmt.Errorf("seed %s: %w", table.name, err)
		}
	}
	return nil
}

func seedCommerce(ctx context.Context, tx *sql.Tx) error {
	customers, categories, products, orders, items, payments, refunds, movements := [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}
	for i := 1; i <= 200; i++ {
		customers = append(customers, []any{i, (i-1)%3 + 1, fmt.Sprintf("测试客户%02d", i%75), optional(fmt.Sprintf("customer%03d@example.test", i), i%9 == 0), []string{"CN", "US", "DE"}[i%3], stamp(i - 1000), optional(stamp(600), i%17 != 0)})
	}
	for i := 1; i <= 6; i++ {
		var parent any
		if i > 2 {
			parent = (i-1)%2 + 1
		}
		categories = append(categories, []any{i, parent, []string{"数码", "家居", "手机配件", "音频", "厨房", "收纳"}[i-1]})
	}
	for i := 1; i <= 60; i++ {
		products = append(products, []any{i, (i-1)%6 + 1, fmt.Sprintf("SKU-%04d", i), fmt.Sprintf("测试商品%02d", i%20), money((i*137)%20000 + 99), i%10 == 0})
	}
	for i := 1; i <= 1500; i++ {
		customer := (i-1)%200 + 1
		tenant := (customer-1)%3 + 1
		var customerID any = customer
		if i%13 == 0 {
			customerID = nil
			tenant = (i-1)%3 + 1
		}
		gross, discount := 0, 0
		for j := 1; j <= 3; j++ {
			product := (i+j*7)%60 + 1
			quantity := (i+j)%4 + 1
			price := (product*137)%20000 + 99
			lineGross := quantity * price
			lineDiscount := 0
			if i%5 == 0 {
				lineDiscount = lineGross / 10
			}
			gross += lineGross
			discount += lineDiscount
			items = append(items, []any{len(items) + 1, i, product, quantity, money(price), money(lineDiscount), money(lineGross - lineDiscount)})
		}
		shipping := 1000
		if i%4 == 0 {
			shipping = 0
		}
		total := gross - discount + shipping
		status := "paid"
		paid := i%10 >= 2
		switch i % 10 {
		case 0:
			status = "pending"
		case 1:
			status = "cancelled"
		case 2:
			status = "refunded"
		case 3:
			status = "partially_refunded"
		}
		orders = append(orders, []any{i, tenant, customerID, currencies[(i-1)%3], status, stamp(i), optional(stamp(i+1), !paid), money(gross), money(discount), money(shipping), money(total)})
		if i%7 == 0 {
			payments = append(payments, []any{len(payments) + 1, i, fmt.Sprintf("failed-%d", i), "failed", money(total), nil})
		}
		if paid {
			first := total
			if i%11 == 0 {
				first = total / 2
			}
			payments = append(payments, []any{len(payments) + 1, i, fmt.Sprintf("paid-%d-a", i), "succeeded", money(first), stamp(i + 1)})
			if first < total {
				payments = append(payments, []any{len(payments) + 1, i, fmt.Sprintf("paid-%d-b", i), "succeeded", money(total - first), stamp(i + 2)})
			}
		} else if status == "pending" {
			payments = append(payments, []any{len(payments) + 1, i, fmt.Sprintf("pending-%d", i), "pending", money(total), nil})
		}
		if i%10 == 2 || i%10 == 3 {
			amount := total
			if i%10 == 3 {
				amount = total / 2
			}
			refunds = append(refunds, []any{len(refunds) + 1, i, "succeeded", money(amount), stamp(i + 24), stamp(i + 48), optional("退货或价差退款", i%6 == 0)})
		} else if paid && i%17 == 0 {
			refunds = append(refunds, []any{len(refunds) + 1, i, "pending", money(total / 3), stamp(i + 24), nil, "等待审核"})
		}
	}
	for i := 1; i <= 600; i++ {
		delta := -((i % 4) + 1)
		reason := "sale"
		if i <= 120 {
			delta = 100
			reason = "receipt"
		}
		movements = append(movements, []any{i, (i-1)%60 + 1, fmt.Sprintf("WH-%d", i%2+1), delta, reason, stamp(i)})
	}
	return insertAll(ctx, tx, seedTable{"customers", "id,tenant_id,display_name,email,country_code,registered_at,deleted_at", customers}, seedTable{"categories", "id,parent_id,name", categories}, seedTable{"products", "id,category_id,sku,name,list_price,discontinued", products}, seedTable{"orders", "id,tenant_id,customer_id,currency,status,ordered_at,paid_at,gross_amount,discount_amount,shipping_amount,total_amount", orders}, seedTable{"order_items", "id,order_id,product_id,quantity,unit_price,discount_amount,net_amount", items}, seedTable{"payments", "id,order_id,attempt_key,status,amount,paid_at", payments}, seedTable{"refunds", "id,order_id,status,amount,requested_at,settled_at,reason", refunds}, seedTable{"inventory_movements", "id,product_id,warehouse_code,quantity_delta,reason,occurred_at", movements})
}

func invoiceTotal(id int) int {
	total := 0
	for j := 1; j <= 3; j++ {
		total += j * (id*97 + j*100 + 99)
	}
	return total
}
func seedFinance(ctx context.Context, tx *sql.Tx) error {
	parties, accounts, rates, invoices, lines, receipts, allocations, entries, journalLines := [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}
	for i := 1; i <= 80; i++ {
		parties = append(parties, []any{i, fmt.Sprintf("测试往来单位%02d", i%30), []string{"CN", "US", "DE"}[i%3], optional(fmt.Sprintf("TEST-TAX-%04d", i), i%7 == 0)})
	}
	for c, currency := range currencies {
		for j, name := range []string{"现金", "应收账款", "收入"} {
			accounts = append(accounts, []any{c*3 + j + 1, fmt.Sprintf("%s-%d", currency, j+1), name, []string{"asset", "asset", "income"}[j], currency})
		}
	}
	for d := 0; d < 180; d++ {
		for c, currency := range currencies {
			rate := 100000000
			if c == 1 {
				rate = 710000000 + d%9*1000000
			}
			if c == 2 {
				rate = 780000000 + d%7*1000000
			}
			rates = append(rates, []any{len(rates) + 1, day(d), currency, "CNY", fmt.Sprintf("%d.%08d", rate/100000000, rate%100000000)})
		}
	}
	for i := 1; i <= 400; i++ {
		pair := (i - 1) / 2
		status := "issued"
		if i%17 == 0 {
			status = "void"
		}
		invoices = append(invoices, []any{i, pair%80 + 1, currencies[pair%3], status, day(i % 90), day(i%90 + 30), money(invoiceTotal(i))})
		for j := 1; j <= 3; j++ {
			price := i*97 + j*100 + 99
			lines = append(lines, []any{len(lines) + 1, i, fmt.Sprintf("测试服务项%d", j), j, money(price), money(price * j)})
		}
	}
	for i := 1; i <= 200; i++ {
		allocated := 0
		for j := 0; j < 2; j++ {
			invoice := (i-1)*2 + j + 1
			if invoice%17 == 0 {
				continue
			}
			amount := invoiceTotal(invoice) / 2
			allocated += amount
			allocations = append(allocations, []any{len(allocations) + 1, i, invoice, money(amount)})
		}
		credit := 0
		if i%7 == 0 {
			credit = 500
		}
		status := "settled"
		if i%9 == 0 {
			status = "failed"
		}
		receipts = append(receipts, []any{i, (i-1)%80 + 1, currencies[(i-1)%3], day(i%90 + 12), status, money(allocated + credit)})
	}
	for i := 1; i <= 600; i++ {
		reference := i
		var reversal any
		if i > 500 {
			reference = i - 498
			reversal = reference
		}
		currencyIndex := (i - 1) % 3
		status := "posted"
		if reference%13 == 0 {
			status = "draft"
		}
		amount := (reference*991)%80000 + 101
		entryDay := i % 100
		if reversal != nil {
			entryDay = 100 + (i-501)/2
		}
		entries = append(entries, []any{i, day(entryDay), currencies[currencyIndex], status, reversal, optional("测试冲销分录", reversal == nil)})
		debit, credit := amount, 0
		if reversal != nil {
			debit, credit = 0, amount
		}
		journalLines = append(journalLines, []any{len(journalLines) + 1, i, currencyIndex*3 + 1, money(debit), money(credit)}, []any{len(journalLines) + 2, i, currencyIndex*3 + 3, money(credit), money(debit)})
	}
	return insertAll(ctx, tx, seedTable{"counterparties", "id,name,country_code,tax_id", parties}, seedTable{"accounts", "id,code,name,account_type,currency", accounts}, seedTable{"fx_rates", "id,rate_date,base_currency,quote_currency,rate", rates}, seedTable{"invoices", "id,counterparty_id,currency,status,issued_on,due_on,total_amount", invoices}, seedTable{"invoice_lines", "id,invoice_id,description,quantity,unit_price,line_amount", lines}, seedTable{"receipts", "id,counterparty_id,currency,received_on,status,amount", receipts}, seedTable{"receipt_allocations", "id,receipt_id,invoice_id,allocated_amount", allocations}, seedTable{"journal_entries", "id,entry_date,currency,status,reversal_of_id,memo", entries}, seedTable{"journal_lines", "id,entry_id,account_id,debit,credit", journalLines})
}

func seedSaaS(ctx context.Context, tx *sql.Tx) error {
	orgs, users, members, plans, subscriptions, events, usage, snapshots := [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}
	for i := 1; i <= 60; i++ {
		orgs = append(orgs, []any{i, fmt.Sprintf("测试租户%02d", i), []string{"Asia/Shanghai", "America/Los_Angeles", "Europe/Berlin"}[i%3], stamp(i - 2000), optional(stamp(900), i%15 != 0)})
	}
	for i := 1; i <= 180; i++ {
		users = append(users, []any{i, fmt.Sprintf("测试成员%02d", i%55), optional(fmt.Sprintf("user%03d@example.test", i), i%8 == 0), stamp(i - 1200)})
		for j := 0; j < 2; j++ {
			members = append(members, []any{len(members) + 1, (i-1+j*7)%60 + 1, i, []string{"member", "owner"}[j], stamp(i - 1000), optional(stamp(500), i%19 != 0)})
		}
	}
	for i := 1; i <= 4; i++ {
		currency := "CNY"
		if i >= 3 {
			currency = "USD"
		}
		cycle := "monthly"
		price := 9900
		if i%2 == 0 {
			cycle = "annual"
			price = 99000
		}
		plans = append(plans, []any{i, []string{"标准月付", "标准年付", "国际月付", "国际年付"}[i-1], cycle, currency, money(price)})
	}
	for i := 1; i <= 120; i++ {
		plan := (i-1)%4 + 1
		status := []string{"active", "trial", "past_due", "cancelled", "active"}[i%5]
		subscriptions = append(subscriptions, []any{i, (i-1)%60 + 1, plan, status, stamp(i - 1000), optional(stamp(700), status != "cancelled"), i%8 + 1})
		events = append(events, []any{len(events) + 1, i, "created", stamp(i - 1000), nil, plan})
		if status == "cancelled" {
			events = append(events, []any{len(events) + 1, i, "cancelled", stamp(700), plan, nil})
		} else if i%3 == 0 {
			events = append(events, []any{len(events) + 1, i, "upgraded", stamp(300), plan%4 + 1, plan})
		}
	}
	for i := 1; i <= 6000; i++ {
		user := (i-1)%180 + 1
		org := (user-1)%60 + 1
		when := i / 5
		delay := 1
		if i%17 == 0 {
			delay = 72
		}
		row := []any{len(usage) + 1, fmt.Sprintf("usage-event-%06d", i), org, optional(user, i%11 == 0), []string{"api_call", "export", "dashboard"}[i%3], i % 4, stamp(when), stamp(when + delay), fmt.Sprintf(`{"source":"synthetic","retry":false,"tags":["test","segment-%d"]}`, i%4)}
		usage = append(usage, row)
		if i%10 == 0 {
			duplicate := append([]any{}, row...)
			duplicate[0] = len(usage) + 1
			duplicate[7] = stamp(when + delay + 48)
			usage = append(usage, duplicate)
		}
	}
	for org := 1; org <= 60; org++ {
		for month := 1; month <= 10; month++ {
			currency := "CNY"
			if (org-1)%4 >= 2 {
				currency = "USD"
			}
			mrr := (org%8 + 1) * 9900
			if org%10 == 0 && month >= 8 {
				mrr = 0
			}
			active := 2
			if mrr == 0 {
				active = 0
			}
			snapshots = append(snapshots, []any{len(snapshots) + 1, org, fmt.Sprintf("2026-%02d-01", month), currency, money(mrr), active})
		}
	}
	return insertAll(ctx, tx, seedTable{"organizations", "id,name,timezone,created_at,deleted_at", orgs}, seedTable{"users", "id,display_name,email,created_at", users}, seedTable{"memberships", "id,organization_id,user_id,role,joined_at,left_at", members}, seedTable{"plans", "id,name,billing_cycle,currency,price", plans}, seedTable{"subscriptions", "id,organization_id,plan_id,status,started_at,cancelled_at,seats", subscriptions}, seedTable{"subscription_events", "id,subscription_id,event_type,occurred_at,old_plan_id,new_plan_id", events}, seedTable{"usage_events", "id,event_key,organization_id,user_id,event_name,billed_units,occurred_at,received_at,properties", usage}, seedTable{"monthly_mrr_snapshots", "id,organization_id,month_start,currency,mrr_amount,active_subscriptions", snapshots})
}

func localClock(location string, date, hour int) string {
	zone, _ := time.LoadLocation(location)
	return time.Date(2026, 11, date, hour, 0, 0, 0, zone).UTC().Format("2006-01-02 15:04:05")
}
func seedHR(ctx context.Context, tx *sql.Tx) error {
	departments, locations, employees, assignments, salaries, projects, staffing, attendance := [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}
	for i := 1; i <= 15; i++ {
		var parent any
		if i > 1 {
			parent = i / 2
		}
		departments = append(departments, []any{i, parent, fmt.Sprintf("测试部门%02d", i)})
	}
	zoneNames := []string{"Asia/Shanghai", "America/Los_Angeles", "Europe/Berlin", "Asia/Shanghai"}
	currencyNames := []string{"CNY", "USD", "EUR", "CNY"}
	for i := 1; i <= 4; i++ {
		locations = append(locations, []any{i, []string{"上海", "洛杉矶", "柏林", "深圳"}[i-1], []string{"CN", "US", "DE", "CN"}[i-1], zoneNames[i-1], currencyNames[i-1]})
	}
	for i := 1; i <= 180; i++ {
		var manager any
		if i > 1 {
			manager = (i-1)/3 + 1
		}
		location := (i-1)%4 + 1
		status := "active"
		if i%17 == 0 {
			status = "terminated"
		} else if i%13 == 0 {
			status = "on_leave"
		}
		employees = append(employees, []any{i, fmt.Sprintf("EMP-%04d", i), fmt.Sprintf("测试员工%02d", i%50), manager, location, status, "2024-01-01", optional("2026-10-15", status != "terminated"), optional(fmt.Sprintf("employee%03d@example.test", i), i%12 == 0)})
		assignments = append(assignments, []any{len(assignments) + 1, i, (i-1)%15 + 1, "分析师", "2024-01-01", "2026-07-01"}, []any{len(assignments) + 2, i, (i+2)%15 + 1, "高级分析师", "2026-07-01", nil})
		salary := 500000 + i*977
		salaries = append(salaries, []any{len(salaries) + 1, i, "2024-01-01", "2026-01-01", currencyNames[location-1], money(salary * 9 / 10)}, []any{len(salaries) + 2, i, "2026-01-01", nil, currencyNames[location-1], money(salary)})
		for j := 0; j < 3; j++ {
			allocation := "25.00"
			if i%20 == 0 {
				allocation = "50.00"
			}
			staffing = append(staffing, []any{len(staffing) + 1, i, (i+j*7)%24 + 1, allocation, "2026-01-01", nil})
		}
		for d := 1; d <= 20; d++ {
			hour, hours := 9, 8
			if i%11 == 0 {
				hour = 22
			}
			if i%7 == 0 {
				hours = 10
			}
			in := localClock(zoneNames[location-1], d, hour)
			start, _ := time.Parse("2006-01-02 15:04:05", in)
			var clockIn any = in
			var clockOut any = start.Add(time.Duration(hours) * time.Hour).Format("2006-01-02 15:04:05")
			var worked any = fmt.Sprintf("%d.00", hours)
			kind := "office"
			if (i+d)%17 == 0 {
				clockOut = nil
				worked = nil
				kind = "incomplete"
			} else if (i+d)%13 == 0 {
				clockIn = nil
				clockOut = nil
				worked = "0.00"
				kind = "leave"
			} else if i%7 == 0 {
				kind = "remote"
			}
			attendance = append(attendance, []any{len(attendance) + 1, i, fmt.Sprintf("2026-11-%02d", d), clockIn, clockOut, worked, kind})
		}
	}
	for i := 1; i <= 24; i++ {
		status := "active"
		if i%5 == 0 {
			status = "closed"
		}
		projects = append(projects, []any{i, fmt.Sprintf("测试项目%02d", i), status, "2026-01-01", optional("2026-10-01", status != "closed")})
	}
	return insertAll(ctx, tx, seedTable{"departments", "id,parent_id,name", departments}, seedTable{"locations", "id,name,country_code,timezone,currency", locations}, seedTable{"employees", "id,employee_no,display_name,manager_id,location_id,employment_status,hired_on,terminated_on,email", employees}, seedTable{"employee_assignments", "id,employee_id,department_id,job_title,valid_from,valid_to", assignments}, seedTable{"salary_history", "id,employee_id,valid_from,valid_to,currency,monthly_salary", salaries}, seedTable{"projects", "id,name,status,starts_on,ends_on", projects}, seedTable{"employee_projects", "id,employee_id,project_id,allocation_pct,starts_on,ends_on", staffing}, seedTable{"attendance", "id,employee_id,work_date,clock_in_utc,clock_out_utc,hours_worked,work_type", attendance})
}

func seedLogistics(ctx context.Context, tx *sql.Tx) error {
	warehouses, carriers, shipments, packages, events, exceptions, lots, transactions := [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}, [][]any{}
	for i := 1; i <= 8; i++ {
		warehouses = append(warehouses, []any{i, fmt.Sprintf("测试仓库%02d", i), []string{"CN", "US", "DE"}[i%3], []string{"Asia/Shanghai", "America/Los_Angeles", "Europe/Berlin"}[i%3]})
	}
	for i := 1; i <= 4; i++ {
		carriers = append(carriers, []any{i, fmt.Sprintf("测试承运商%d", i), []string{"express", "standard"}[i%2]})
	}
	for i := 1; i <= 1000; i++ {
		status := "delivered"
		switch i % 10 {
		case 0:
			status = "cancelled"
		case 1:
			status = "lost"
		case 2:
			status = "returned"
		case 3:
			status = "partial"
		case 4:
			status = "in_transit"
		}
		var delivered any
		offset := []int{0, -8, 12}[i%3]
		if status == "delivered" {
			delivered = stamp(i*2 + 48 + offset)
		}
		grams := (i%15+1)*1000 + i%100
		shipments = append(shipments, []any{i, fmt.Sprintf("LAB-TRACK-%06d", i), optional(fmt.Sprintf("EXT-ORDER-%06d", i), i%13 == 0), (i-1)%8 + 1, (i-1)%4 + 1, []string{"CN", "US", "DE", "GB"}[i%4], status, stamp(i * 2), stamp(i*2 + 48), delivered, fmt.Sprintf("%d.%03d", grams/1000, grams%1000), money(1000 + i*13%15000)})
		for j := 1; j <= 2; j++ {
			id := len(packages) + 1
			packageStatus := status
			if status == "partial" {
				packageStatus = "in_transit"
				if j == 1 {
					packageStatus = "delivered"
				}
			}
			packageGrams := grams / 2
			if j == 2 {
				packageGrams = grams - grams/2
			}
			packages = append(packages, []any{id, i, fmt.Sprintf("LAB-PKG-%06d", id), packageStatus, fmt.Sprintf("%d.%03d", packageGrams/1000, packageGrams%1000)})
			for k := 0; k < 3; k++ {
				eventType := []string{"created", "in_transit", "in_transit"}[k]
				eventHour := i*2 + k*10
				if k == 2 && packageStatus == "delivered" {
					eventType = "delivered"
					eventHour = i*2 + 48 + offset
				}
				delay := 1
				if (id+k)%17 == 0 {
					delay = 72
				}
				row := []any{len(events) + 1, fmt.Sprintf("scan-%d-%d", id, k), id, eventType, stamp(eventHour), stamp(eventHour + delay), optional("测试分拨中心", id%11 == 0)}
				events = append(events, row)
				if k == 2 && id%10 == 0 {
					duplicate := append([]any{}, row...)
					duplicate[0] = len(events) + 1
					duplicate[5] = stamp(eventHour + delay + 48)
					events = append(events, duplicate)
				}
			}
		}
	}
	for i := 1; i <= 200; i++ {
		shipment := (i*7)%1000 + 1
		exceptions = append(exceptions, []any{i, shipment, []string{"address_error", "damaged", "customs_hold", "lost"}[i%4], stamp(shipment*2 + 20), optional(stamp(shipment*2+72), i%3 == 0), optional(money(i*173), i%4 == 0)})
	}
	for i := 1; i <= 120; i++ {
		var expiry any
		if i%3 == 1 {
			expiry = "2026-10-01"
		} else if i%3 == 2 {
			expiry = "2027-03-01"
		}
		lots = append(lots, []any{i, (i-1)%8 + 1, fmt.Sprintf("SKU-%04d", i), 100, expiry})
	}
	for i := 1; i <= 1200; i++ {
		delta := []int{30, -5, -3, 2}[i%4]
		kind := "receipt"
		if delta < 0 {
			kind = "pick"
		}
		transactions = append(transactions, []any{i, (i-1)%120 + 1, delta, kind, stamp(i), optional((i-1)%1000+1, i%5 != 0)})
	}
	return insertAll(ctx, tx, seedTable{"warehouses", "id,name,country_code,timezone", warehouses}, seedTable{"carriers", "id,name,service_level", carriers}, seedTable{"shipments", "id,tracking_no,external_order_no,warehouse_id,carrier_id,destination_country,status,created_at,promised_at,delivered_at,weight_kg,shipping_cost", shipments}, seedTable{"packages", "id,shipment_id,package_no,status,weight_kg", packages}, seedTable{"tracking_events", "id,event_key,package_id,event_type,occurred_at,received_at,location_text", events}, seedTable{"shipment_exceptions", "id,shipment_id,exception_type,opened_at,resolved_at,claim_amount", exceptions}, seedTable{"inventory_lots", "id,warehouse_id,sku,initial_quantity,expires_on", lots}, seedTable{"inventory_transactions", "id,lot_id,quantity_delta,transaction_type,occurred_at,shipment_id", transactions})
}
