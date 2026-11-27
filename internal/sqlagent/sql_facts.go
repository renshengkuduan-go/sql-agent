package sqlagent

import (
	"strings"

	"github.com/xwb1989/sqlparser"
)

type sqlOutputFact struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`
	AliasOnly  bool   `json:"alias_only_renames_output"`
}

type sqlFacts struct {
	Outputs            []sqlOutputFact `json:"outputs"`
	Grouped            bool            `json:"grouped"`
	Aggregate          bool            `json:"aggregate"`
	Limit              string          `json:"limit,omitempty"`
	LimitScope         string          `json:"limit_scope"`
	UnchangedPrecision bool            `json:"output_alias_preserves_numeric_precision"`
}

// Facts describe the already guarded AST. They do not make business judgments.
func describeSQLFacts(query string) sqlFacts {
	facts := sqlFacts{LimitScope: "final_output_rows_after_aggregation", UnchangedPrecision: true}
	statement, err := sqlparser.Parse(query)
	if err != nil {
		return facts
	}
	selectSQL, ok := statement.(*sqlparser.Select)
	if !ok {
		return facts
	}
	facts.Grouped = len(selectSQL.GroupBy) > 0
	for _, item := range selectSQL.SelectExprs {
		output, ok := item.(*sqlparser.AliasedExpr)
		if !ok {
			continue
		}
		name := output.As.String()
		if name == "" {
			name = sqlparser.String(output.Expr)
			if column, ok := output.Expr.(*sqlparser.ColName); ok {
				name = column.Name.String()
			}
		}
		facts.Outputs = append(facts.Outputs, sqlOutputFact{Name: name, Expression: sqlparser.String(output.Expr), AliasOnly: !output.As.IsEmpty()})
		_ = sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
			if function, ok := node.(*sqlparser.FuncExpr); ok {
				switch strings.ToLower(function.Name.String()) {
				case "count", "sum", "avg", "min", "max":
					facts.Aggregate = true
				}
			}
			return true, nil
		}, output.Expr)
	}
	if selectSQL.Limit != nil {
		facts.Limit = sqlparser.String(selectSQL.Limit)
	}
	return facts
}
