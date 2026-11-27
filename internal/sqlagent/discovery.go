package sqlagent

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
)

var overviewEnglish = regexp.MustCompile(`\b(?:list|show|all|tables?|schemas?|databases?|available|authorized|please|what|which|are|the|my)\b`)

type SchemaMatch struct {
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	MatchedColumns []Column `json:"matched_columns"`
	ColumnCount    int      `json:"column_count"`
	Reason         string   `json:"reason"`
	Score          int      `json:"-"`
}

// CatalogOverview recognizes requests to browse metadata, not business row queries.
func CatalogOverview(query string) bool {
	query = strings.ToLower(query)
	if !strings.Contains(query, "表") && !strings.Contains(query, "数据库") && !strings.Contains(query, "table") && !strings.Contains(query, "schema") && !strings.Contains(query, "database") {
		return false
	}
	query = overviewEnglish.ReplaceAllString(query, "")
	words := []string{"不用限制了", "不要限制", "不用限制", "不限制", "帮我", "请问", "查一下", "看一下", "列一下", "列出来", "列出", "有哪些", "有什么", "可访问", "已授权", "所有", "全部", "数据库", "数据表", "表结构", "库表", "字段", "信息", "结构", "目前", "当前", "现在", "这里", "系统", "查询", "查看", "看看", "直接", "一下", "可用", "授权", "分别", "显示", "不用", "限制", "什么", "哪些", "请", "都", "就", "的", "和", "及", "有", "了", "表", "库", "list", "show", "all", "tables", "table", "schemas", "schema", "databases", "database", "available", "authorized", "please", "what", "which", "are", "the", "my"}
	sort.SliceStable(words, func(i, j int) bool { return len(words[i]) > len(words[j]) })
	for _, word := range words {
		if word[0] < 128 {
			continue
		}
		query = strings.ReplaceAll(query, word, "")
	}
	return strings.TrimFunc(query, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) }) == ""
}

func discoveryTerms(query string) map[string]bool {
	terms := searchTerms(query)
	for _, term := range []string{"请帮", "帮我", "查询", "查找", "数据", "数据库", "数据表", "相关", "哪些", "一下", "统计", "select", "from", "where", "group", "by", "order", "limit", "count", "sum", "table", "tables"} {
		delete(terms, term)
	}
	// These are search expansions only; every result still comes from real authorized metadata.
	for _, group := range []string{"订单 order orders", "退款 refund refunds", "支付 payment payments", "客户 customer customers", "用户 user users", "订阅 subscription subscriptions", "库存 inventory stock", "物流 shipment shipments", "员工 employee employees", "工资 薪资 salary salary_history", "考勤 attendance", "发票 invoice invoices", "收款 receipt receipts"} {
		words := strings.Fields(group)
		for _, word := range words {
			if strings.Contains(strings.ToLower(query), word) {
				for _, expanded := range words {
					terms[expanded] = true
				}
				break
			}
		}
	}
	return terms
}

func termHits(terms map[string]bool, text string) int {
	candidate := searchTerms(text)
	hits := 0
	for term := range terms {
		if candidate[term] {
			hits++
		}
	}
	return hits
}

// MetadataScore is a lexical rank, not a correctness probability.
func MetadataScore(query, text string) int { return termHits(discoveryTerms(query), text) }

func DiscoverSchema(query string, catalog Catalog, overview bool) []SchemaMatch {
	terms := discoveryTerms(query)
	if overview {
		terms = map[string]bool{}
	}
	matches := []SchemaMatch{}
	for _, table := range catalog.Tables {
		nameHits := termHits(terms, table.Name+" "+strings.Join(table.Aliases, " "))
		descriptionHits := termHits(terms, table.Description)
		columns := []Column{}
		columnHits := 0
		for _, column := range table.Columns {
			hits := termHits(terms, column.Name+" "+column.Description)
			if hits > 0 {
				columnHits += hits
				if len(columns) < 6 {
					column.AllowedRoles = nil
					column.Description = boundedText(column.Description, 300)
					columns = append(columns, column)
				}
			}
		}
		score := nameHits*8 + descriptionHits*3 + columnHits
		if !overview && score == 0 {
			continue
		}
		reason := "当前可访问的目录"
		if nameHits > 0 {
			reason = "匹配表名或别名"
		} else if descriptionHits > 0 {
			reason = "匹配表说明"
		} else if columnHits > 0 {
			reason = "匹配字段名称或说明"
		}
		matches = append(matches, SchemaMatch{Name: table.Name, Description: boundedText(table.Description, 600), MatchedColumns: columns, ColumnCount: len(table.Columns), Reason: reason, Score: score})
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].Score > matches[j].Score })
	return matches
}
