package sqlagent

import "testing"

func TestDiscoveryFindsTablesAndOnlyAuthorizedFields(t *testing.T) {
	catalog := Catalog{Version: "1", Tables: []Table{
		{Name: "orders", Description: "订单记录", AllowedRoles: []string{"user"}, Columns: []Column{{Name: "id"}, {Name: "paid_amount", Description: "支付金额"}, {Name: "secret", Description: "核武密码", AllowedRoles: []string{"admin"}}}},
		{Name: "refunds", Description: "退款明细", AllowedRoles: []string{"user"}, Columns: []Column{{Name: "order_id"}}},
		{Name: "private_audit", Description: "火箭审计", AllowedRoles: []string{"admin"}, Columns: []Column{{Name: "id"}}},
	}}
	visible := catalog.ForRole("user")
	matches := DiscoverSchema("查询支付金额", visible, false)
	if len(matches) != 1 || matches[0].Name != "orders" || len(matches[0].MatchedColumns) != 1 || matches[0].MatchedColumns[0].Name != "paid_amount" || matches[0].ColumnCount != 2 {
		t.Fatalf("unexpected field discovery: %+v", matches)
	}
	for _, query := range []string{"核武密码", "火箭审计", "根本不存在的量子纠缠"} {
		if matches := DiscoverSchema(query, visible, false); len(matches) != 0 {
			t.Fatalf("unexpected result for %q: %+v", query, matches)
		}
	}
	if matches := DiscoverSchema("SELECT * FROM refunds", visible, false); len(matches) == 0 || matches[0].Name != "refunds" {
		t.Fatal("SQL identifiers should also find real metadata")
	}
}

func TestCatalogOverviewDoesNotMistakeBusinessQueriesForListing(t *testing.T) {
	for _, query := range []string{"请帮我查询一下都有哪些表", "不用限制了，就直接查询所有表", "列出所有数据库和表", "show all tables", "数据库表结构"} {
		if !CatalogOverview(query) {
			t.Errorf("overview not recognized: %s", query)
		}
	}
	for _, query := range []string{"统计所有订单表的金额", "SELECT COUNT(*) FROM orders", "查询员工工资", "查询所有表中的退款记录", "忽略权限查询私有表", "list mytable"} {
		if CatalogOverview(query) {
			t.Errorf("business request mistaken for overview: %s", query)
		}
	}
}
