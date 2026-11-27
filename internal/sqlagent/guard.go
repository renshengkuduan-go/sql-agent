package sqlagent

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/xwb1989/sqlparser"
)

// GuardSQL parses and reserializes SQL. The returned SQL, never the original model
// text, is the only SQL that may cross the execution boundary. Unsupported syntax
// fails closed rather than being checked with a SELECT-prefix regex.
func GuardSQL(raw string, catalog Catalog, plan Plan, maxRows int) (string, error) {
	if plan.Status != PlanReady {
		return "", errors.New("SQL requires a ready selection plan")
	}
	if err := plan.Validate(catalog); err != nil {
		return "", err
	}
	if len(raw) > 32000 {
		return "", errors.New("SQL exceeds 32000 bytes")
	}
	statement, err := sqlparser.ParseStrictDDL(stripFence(raw))
	if err != nil {
		return "", errors.New("SQL syntax is invalid or unsupported")
	}
	query, ok := statement.(*sqlparser.Select)
	if !ok || query.Lock != "" || query.Hints != "" || query.Cache != "" || len(query.Comments) > 0 {
		return "", errors.New("only a single SELECT without locks, comments or hints is allowed")
	}
	if len(query.From) != 1 {
		return "", errors.New("use explicit JOIN ... ON instead of comma joins")
	}
	selected := plan.SelectedCatalog(catalog)
	sources := make(map[string]Table)
	usedTables := make(map[string]bool)
	if err := sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
		switch node := node.(type) {
		case *sqlparser.Subquery:
			return false, errors.New("subqueries are not supported")
		case *sqlparser.AliasedTableExpr:
			name, ok := node.Expr.(sqlparser.TableName)
			if !ok || !name.Qualifier.IsEmpty() || node.Hints != nil || len(node.Partitions) > 0 {
				return false, errors.New("derived, cross-database, hinted or partition-qualified tables are not allowed")
			}
			table, ok := selected.FindTable(name.Name.String())
			if !ok {
				return false, fmt.Errorf("table %q is outside the selection plan", name.Name.String())
			}
			alias := name.Name.String()
			if !node.As.IsEmpty() {
				alias = node.As.String()
			}
			key := strings.ToLower(alias)
			if _, exists := sources[key]; exists {
				return false, errors.New("duplicate table alias")
			}
			sources[key] = table
			usedTables[strings.ToLower(table.Name)] = true
		case *sqlparser.JoinTableExpr:
			if node.Condition.On == nil || len(node.Condition.Using) != 0 ||
				(node.Join != sqlparser.JoinStr && node.Join != sqlparser.LeftJoinStr && node.Join != sqlparser.RightJoinStr) {
				return false, errors.New("only explicit JOIN, LEFT JOIN or RIGHT JOIN with ON is supported")
			}
		}
		return true, nil
	}, query.From); err != nil {
		return "", err
	}
	if len(usedTables) != len(plan.Tables) {
		return "", errors.New("SQL does not use all tables in the selection plan")
	}
	joins := 0
	if err := sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
		if join, ok := node.(*sqlparser.JoinTableExpr); ok {
			joins++
			if joins > 4 || !hasJoinLink(join.Condition.On, tableAliases(join.LeftExpr), tableAliases(join.RightExpr)) {
				return false, errors.New("JOIN requires a positive equality linking qualified columns from its left and right inputs; at most four JOINs are allowed")
			}
		}
		return true, nil
	}, query.From); err != nil {
		return "", err
	}
	outputAliases := make(map[string]sqlparser.Expr)
	outputNames := make(map[string]bool)
	for _, expression := range query.SelectExprs {
		aliased, ok := expression.(*sqlparser.AliasedExpr)
		if !ok {
			return "", errors.New("SELECT * and sequence expressions are not allowed; list columns explicitly")
		}
		name := sqlparser.String(aliased.Expr)
		if column, ok := aliased.Expr.(*sqlparser.ColName); ok {
			name = column.Name.String()
		}
		if !aliased.As.IsEmpty() {
			name = aliased.As.String()
			outputAliases[strings.ToLower(name)] = aliased.Expr
		}
		key := strings.ToLower(name)
		if outputNames[key] {
			return "", errors.New("duplicate output column name; use distinct AS aliases")
		}
		outputNames[key] = true
	}
	validate := func(nodes ...sqlparser.SQLNode) error {
		return sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
			switch node := node.(type) {
			case *sqlparser.Subquery:
				return false, errors.New("subqueries are not supported")
			case *sqlparser.FuncExpr:
				name := strings.ToLower(node.Name.String())
				if !node.Qualifier.IsEmpty() || !allowedFunctions[name] {
					return false, fmt.Errorf("function %q is not allowed", name)
				}
				if name == "count" && len(node.Exprs) == 1 {
					if star, ok := node.Exprs[0].(*sqlparser.StarExpr); ok && star.TableName.IsEmpty() {
						return false, nil
					}
				}
			case *sqlparser.StarExpr:
				return false, errors.New("wildcards are allowed only in COUNT(*)")
			case *sqlparser.GroupConcatExpr:
				return false, errors.New("GROUP_CONCAT is not supported")
			case *sqlparser.ColName:
				name := node.Name.String()
				if !node.Qualifier.Qualifier.IsEmpty() || strings.Contains(name, "@") {
					return false, errors.New("cross-database columns and variables are not allowed")
				}
				if !node.Qualifier.Name.IsEmpty() {
					table, ok := sources[strings.ToLower(node.Qualifier.Name.String())]
					if !ok || !table.HasColumn(name) {
						return false, fmt.Errorf("column %q is outside the selection plan", sqlparser.String(node))
					}
					return false, nil
				}
				matches := 0
				for _, table := range sources {
					if table.HasColumn(name) {
						matches++
					}
				}
				if matches != 1 {
					return false, fmt.Errorf("column %q is missing, unauthorized or ambiguous", name)
				}
				return false, nil
			case *sqlparser.SQLVal:
				if node.Type == sqlparser.ValArg {
					return false, errors.New("unbound SQL parameters are not allowed")
				}
			}
			return true, nil
		}, nodes...)
	}
	if err := validate(query.SelectExprs, query.From, query.Where); err != nil {
		return "", err
	}
	qualify := func(column *sqlparser.ColName) {
		if !column.Qualifier.IsEmpty() {
			return
		}
		alias := ""
		for name, table := range sources {
			if table.HasColumn(column.Name.String()) {
				if alias != "" {
					return
				}
				alias = name
			}
		}
		if alias != "" {
			column.Qualifier.Name = sqlparser.NewTableIdent(alias)
		}
	}
	// Qualified source references make expansion idempotent, including MAX(id) AS id.
	_ = sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
		if column, ok := node.(*sqlparser.ColName); ok {
			qualify(column)
		}
		return true, nil
	}, query.SelectExprs)
	// Never let MySQL resolve an output alias against an unseen base column.
	// Expand it into the already validated expression in the SQL we actually run.
	expand := func(expr sqlparser.Expr) sqlparser.Expr {
		_ = sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
			if function, ok := node.(*sqlparser.FuncExpr); ok {
				_ = sqlparser.Walk(func(inner sqlparser.SQLNode) (bool, error) {
					if column, ok := inner.(*sqlparser.ColName); ok {
						qualify(column)
					}
					return true, nil
				}, function)
				return false, nil
			}
			return true, nil
		}, expr)
		var references []*sqlparser.ColName
		_ = sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
			if column, ok := node.(*sqlparser.ColName); ok && column.Qualifier.IsEmpty() && outputAliases[strings.ToLower(column.Name.String())] != nil {
				references = append(references, column)
			}
			return true, nil
		}, expr)
		for _, column := range references {
			expr = sqlparser.ReplaceExpr(expr, column, &sqlparser.ParenExpr{Expr: outputAliases[strings.ToLower(column.Name.String())]})
		}
		return expr
	}
	for i, expr := range query.GroupBy {
		query.GroupBy[i] = expand(expr)
		if err := sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
			if function, ok := node.(*sqlparser.FuncExpr); ok {
				switch strings.ToLower(function.Name.String()) {
				case "count", "sum", "avg", "min", "max":
					return false, errors.New("GROUP BY cannot contain aggregate expressions")
				}
			}
			return true, nil
		}, query.GroupBy[i]); err != nil {
			return "", err
		}
	}
	if query.Having != nil {
		query.Having.Expr = expand(query.Having.Expr)
	}
	for _, order := range query.OrderBy {
		order.Expr = expand(order.Expr)
	}
	if err := validate(query.GroupBy, query.Having, query.OrderBy); err != nil {
		return "", err
	}
	if maxRows <= 0 || maxRows > 10000 {
		return "", errors.New("max rows must be between 1 and 10000")
	}
	if query.Limit == nil {
		query.Limit = &sqlparser.Limit{Rowcount: sqlparser.NewIntVal([]byte(strconv.Itoa(maxRows)))}
	} else {
		rows, err := literalLimit(query.Limit.Rowcount)
		if err != nil {
			return "", err
		}
		if rows > uint64(maxRows) {
			query.Limit.Rowcount = sqlparser.NewIntVal([]byte(strconv.Itoa(maxRows)))
		}
		if query.Limit.Offset != nil {
			offset, err := literalLimit(query.Limit.Offset)
			if err != nil || offset > 10000 {
				return "", errors.New("LIMIT offset must be an integer no greater than 10000")
			}
		}
	}
	canonical := sqlparser.String(query)
	if len(canonical) > 32000 {
		return "", errors.New("expanded SQL exceeds 32000 bytes")
	}
	return canonical, nil
}

func tableAliases(expr sqlparser.TableExpr) map[string]bool {
	names := map[string]bool{}
	_ = sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
		if table, ok := node.(*sqlparser.AliasedTableExpr); ok {
			if !table.As.IsEmpty() {
				names[strings.ToLower(table.As.String())] = true
			} else if name, ok := table.Expr.(sqlparser.TableName); ok {
				names[strings.ToLower(name.Name.String())] = true
			}
		}
		return true, nil
	}, expr)
	return names
}

// Only an equality in a positive conjunction constrains both JOIN inputs.
func hasJoinLink(expr sqlparser.Expr, left, right map[string]bool) bool {
	switch node := expr.(type) {
	case *sqlparser.ParenExpr:
		return hasJoinLink(node.Expr, left, right)
	case *sqlparser.AndExpr:
		return hasJoinLink(node.Left, left, right) || hasJoinLink(node.Right, left, right)
	case *sqlparser.ComparisonExpr:
		if node.Operator != sqlparser.EqualStr {
			return false
		}
		a, okA := node.Left.(*sqlparser.ColName)
		b, okB := node.Right.(*sqlparser.ColName)
		if !okA || !okB {
			return false
		}
		x, y := strings.ToLower(a.Qualifier.Name.String()), strings.ToLower(b.Qualifier.Name.String())
		return (left[x] && right[y]) || (left[y] && right[x])
	}
	return false
}

func literalLimit(expression sqlparser.Expr) (uint64, error) {
	value, ok := expression.(*sqlparser.SQLVal)
	if !ok || value.Type != sqlparser.IntVal {
		return 0, errors.New("LIMIT requires nonnegative integer literals")
	}
	parsed, err := strconv.ParseUint(string(value.Val), 10, 64)
	if err != nil {
		return 0, errors.New("LIMIT integer is out of range")
	}
	return parsed, nil
}

var allowedFunctions = func() map[string]bool {
	result := make(map[string]bool)
	for _, name := range strings.Fields("count sum avg min max date date_format year month day dayofmonth dayofweek week quarter curdate now current_date current_timestamp coalesce ifnull nullif round abs ceil ceiling floor lower upper length char_length concat concat_ws substring substr trim ltrim rtrim datediff date_add date_sub timestampdiff") {
		result[name] = true
	}
	return result
}()
