package sqlagent

import (
	"errors"
	"regexp"
	"strings"

	"github.com/xwb1989/sqlparser"
)

var explicitAllRecords = regexp.MustCompile(`(全部|所有).{0,8}(订单|合同|记录)`)
var explicitBusinessState = regexp.MustCompile(`(?i)有效|无效|正常|生效|作废|成功|已|未|待|取消|状态|status|付款|退款|支付|关闭|完成|active|approved|cancelled|paid|settled|closed`)
var explicitNoStatus = regexp.MustCompile(`不按.{0,8}状态.{0,4}(筛选|过滤)|不.{0,4}状态过滤`)
var includeCancelled = regexp.MustCompile(`包括.{0,6}取消`)
var explicitMaximumID = regexp.MustCompile(`(?i)(数值最大|最大)的?\s*id\b|\bid\s*(数值)?最大`)
var explicitIDColumn = regexp.MustCompile(`(?i)只输出.{0,12}列\s*id\b|只输出\s*id\b`)
var explicitEntityName = regexp.MustCompile(`(?:名为|名称为)[“"'‘]?([^的？。?"”’']{1,64})[”'’"]?的`)
var explicitOutputList = regexp.MustCompile(`输出\s*([A-Za-z_][A-Za-z0-9_]*(?:\s*[、，,和及与]\s*[A-Za-z_][A-Za-z0-9_]*)*)`)
var outputSeparator = regexp.MustCompile(`\s*[、，,和及与]\s*`)
var explicitAbsence = regexp.MustCompile(`从未|从来没有|完全没有|未曾`)

// ValidateQuestionScope handles explicit scope and output constraints. It is an
// additional conservative check, not a general natural-language SQL proof.
func ValidateQuestionScope(question, query string) error {
	allRecords := explicitNoStatus.MatchString(question) || (explicitAllRecords.MatchString(question) && (!explicitBusinessState.MatchString(question) || includeCancelled.MatchString(question)))
	// An unqualified absence is not absence of only "valid" records. Remove
	// the absence words before looking for an explicitly requested state.
	absenceText := explicitAbsence.ReplaceAllString(question, "")
	if explicitAbsence.MatchString(question) && !explicitBusinessState.MatchString(absenceText) {
		allRecords = true
	}
	maxID := explicitMaximumID.MatchString(question)
	idColumn := explicitIDColumn.MatchString(question)
	nameMatch := explicitEntityName.FindStringSubmatch(question)
	outputMatch := explicitOutputList.FindStringSubmatch(question)
	if !allRecords && !maxID && !idColumn && len(nameMatch) == 0 && len(outputMatch) == 0 {
		return nil
	}
	statement, err := sqlparser.Parse(query)
	if err != nil {
		return err
	}
	selected, ok := statement.(*sqlparser.Select)
	if !ok {
		return nil
	}
	if len(outputMatch) > 1 {
		want := map[string]bool{}
		for _, name := range outputSeparator.Split(outputMatch[1], -1) {
			want[strings.ToLower(strings.TrimSpace(name))] = true
		}
		matched := len(selected.SelectExprs) == len(want)
		for _, expression := range selected.SelectExprs {
			alias, ok := expression.(*sqlparser.AliasedExpr)
			if !ok {
				matched = false
				continue
			}
			name := alias.As.String()
			if name == "" {
				if col, ok := alias.Expr.(*sqlparser.ColName); ok {
					name = col.Name.String()
				}
			}
			if !want[strings.ToLower(name)] {
				matched = false
			}
		}
		if !matched {
			return errors.New("scope conflict: preserve exactly the user-requested output columns " + outputMatch[1] + "; omit extra diagnostics and retain the specified aliases")
		}
	}
	if idColumn {
		if len(selected.SelectExprs) != 1 {
			return errors.New("scope conflict: user requested only the output column id")
		}
		column, ok := selected.SelectExprs[0].(*sqlparser.AliasedExpr)
		if !ok {
			return errors.New("scope conflict: user requested output column id")
		}
		name := column.As.String()
		if name == "" {
			if col, ok := column.Expr.(*sqlparser.ColName); ok {
				name = col.Name.String()
			}
		}
		if !strings.EqualFold(name, "id") {
			return errors.New("scope conflict: keep the user-requested output column named id; do not rename it to max_id or another alias")
		}
	}
	if len(nameMatch) > 1 && selected.Where != nil {
		if err := sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
			comparison, ok := node.(*sqlparser.ComparisonExpr)
			if !ok || comparison.Operator != sqlparser.EqualStr {
				return true, nil
			}
			column, ok := comparison.Left.(*sqlparser.ColName)
			if !ok {
				return true, nil
			}
			if !strings.EqualFold(column.Name.String(), "name") && !strings.EqualFold(column.Name.String(), "display_name") {
				return true, nil
			}
			literal, ok := comparison.Right.(*sqlparser.SQLVal)
			if ok && literal.Type == sqlparser.StrVal && string(literal.Val) != strings.TrimSpace(nameMatch[1]) {
				return false, errors.New("scope conflict: preserve the complete entity name from the user; do not shorten or paraphrase the string literal")
			}
			return true, nil
		}, selected.Where.Expr); err != nil {
			return err
		}
	}
	if maxID {
		correct := false
		if len(selected.OrderBy) > 0 {
			if column, ok := selected.OrderBy[0].Expr.(*sqlparser.ColName); ok && strings.EqualFold(column.Name.String(), "id") && selected.OrderBy[0].Direction == sqlparser.DescScr {
				correct = true
			}
		}
		for _, expression := range selected.SelectExprs {
			alias, ok := expression.(*sqlparser.AliasedExpr)
			if !ok {
				continue
			}
			fn, ok := alias.Expr.(*sqlparser.FuncExpr)
			if !ok || !strings.EqualFold(fn.Name.String(), "max") || len(fn.Exprs) != 1 {
				continue
			}
			arg, ok := fn.Exprs[0].(*sqlparser.AliasedExpr)
			if !ok {
				continue
			}
			if column, ok := arg.Expr.(*sqlparser.ColName); ok && strings.EqualFold(column.Name.String(), "id") {
				correct = true
			}
		}
		if !correct {
			return errors.New("scope conflict: user requested the maximum id, not the reading value; order by id descending or aggregate MAX(id)")
		}
	}
	if !allRecords {
		return nil
	}
	predicates := []sqlparser.SQLNode{selected.From}
	if selected.Where != nil {
		predicates = append(predicates, selected.Where.Expr)
	}
	return sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
		if col, ok := node.(*sqlparser.ColName); ok {
			name := strings.ToLower(col.Name.String())
			if name == "status" || name == "employment_status" || name == "payment_status" {
				return false, errors.New("scope conflict: user explicitly requested all records; remove the unrequested status filter, preserve explicit time and other conditions")
			}
		}
		return true, nil
	}, predicates...)
}
