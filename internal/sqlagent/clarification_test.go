package sqlagent

import (
	"strings"
	"testing"
)

func TestBusinessClarificationRejectsIdentifiersAndInventedCost(t *testing.T) {
	for _, item := range []struct{ question, model, want string }{
		{"商品利润", "db_1234567 的 products.list_price 可以估算成本吗？", "实际采购成本"},
		{"商品利润", "能否用售价近似采购成本？", "实际采购成本"},
		{"电商各商品扣除采购成本后的利润是多少？", "当前字段缺少采购成本，能用目录价代替吗？", "实际采购成本"},
		{"税后工资", "请提供 payroll.tax_rate 字段", "税费规则"},
		{"收入换算", "当前 sqlagent_lab_finance 没有汇率", "汇率来源"},
		{"业务查询", "95分，请选择数据库", "业务对象"},
		{"客户统计", "你指新增客户还是全部客户？", "你指新增客户还是全部客户？"},
	} {
		got := BusinessClarification(item.question, item.model)
		if !strings.Contains(got, item.want) || internalClarification.MatchString(got) || costSubstitution.MatchString(got) {
			t.Fatalf("unsafe or unhelpful clarification: %q", got)
		}
	}
}
