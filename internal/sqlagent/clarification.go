package sqlagent

import (
	"regexp"
	"strings"
)

var internalClarification = regexp.MustCompile("(?i)db_[a-f0-9]+|sqlagent_lab_|[a-z][a-z0-9_]*\\.[a-z_][a-z0-9_]*|[a-z]+_[a-z_]+|`|\\bSQL\\b|[<>≥≤]\\s*9[05]|评分|置信度|数据库|库表|数据表|表名|字段|连接|选择.{0,4}表")
var costSubstitution = regexp.MustCompile(`(?s)(售价|销售价|目录价|标价|list.price|unit.price).{0,60}(代替|替代|近似|估算|成本)|(代替|替代|近似|估算).{0,60}(售价|销售价|目录价|标价)`)

// BusinessClarification is the public boundary for model-authored questions.
// Reject the entire unsafe prose instead of redacting fragments that might
// change its meaning. Internal traces retain the original assessment.
func BusinessClarification(question, text string) string {
	text = strings.TrimSpace(text)
	if text != "" && len([]rune(text)) <= 1000 && !internalClarification.MatchString(text) && !costSubstitution.MatchString(text) {
		return text
	}
	context := question + " " + text
	for _, rule := range []struct{ terms, question string }{
		{"税后|个税|税率|税费|专项扣除", "计算税后实发工资还缺少适用的税费规则和扣除口径，请补充这些规则。"},
		{"采购成本|进货|库存成本|stock.cost|inventory.lots|利润", "当前信息不足以确定实际采购成本，请补充成本数据及核算口径后再计算。"},
		{"汇率|换算|兑换", "请补充币种换算所用的汇率来源及生效日期。"},
		{"信用评级|credit.rating", "当前信息未包含所需信用评级，请补充评级来源及对应日期。"},
		{"单价|计费|usage.price", "请补充适用的计费单价、币种及生效期间。"},
	} {
		if regexp.MustCompile("(?i)" + rule.terms).MatchString(context) {
			return rule.question
		}
	}
	return "请补充要查询的业务对象、必要条件或指标定义，以便准确回答。"
}
