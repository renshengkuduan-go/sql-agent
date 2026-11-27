// Package testlab builds deterministic synthetic databases, never business data.
package testlab

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sql-agent/internal/sqlagent"
	"strings"
)

//go:embed schema/*.sql
var schemas embed.FS

type Lab struct {
	Database    string
	Title       string
	Schema      string
	Version     string
	Rules       []string
	Seed        func(context.Context, *sql.Tx) error
	Cases       []sqlagent.EvalCase
	Checks      map[string]string
	Expected    map[string]json.RawMessage
	ViewColumns map[string][]string
}

type Result struct {
	Database     string                     `json:"database"`
	Title        string                     `json:"title"`
	Rows         map[string]int             `json:"rows"`
	TotalRows    int                        `json:"total_rows"`
	Views        int                        `json:"views"`
	Checks       map[string]bool            `json:"integrity_checks"`
	Oracles      map[string]json.RawMessage `json:"reference_results"`
	ConnectionID string                     `json:"connection_id,omitempty"`
	OracleChecks map[string]bool            `json:"independent_oracle_checks,omitempty"`
}

func Create(ctx context.Context, db *sql.DB, lab Lab, out string) (Result, error) {
	data, err := schemas.ReadFile("schema/" + lab.Schema + ".sql")
	if err != nil {
		return Result{}, err
	}
	// Delimit complete SQL statements explicitly; quoted comments/values may contain semicolons.
	for _, statement := range strings.Split(string(data), "\n-- statement\n") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, strings.TrimSpace(statement)); err != nil {
			return Result{}, err
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()
	if err := lab.Seed(ctx, tx); err != nil {
		return Result{}, err
	}
	if err := tx.Commit(); err != nil {
		return Result{}, err
	}
	return Verify(ctx, db, lab, out)
}

func Verify(ctx context.Context, db *sql.DB, lab Lab, out string) (Result, error) {
	result := Result{Database: lab.Database, Title: lab.Title, Rows: map[string]int{}, Checks: map[string]bool{}, Oracles: map[string]json.RawMessage{}}
	catalog, err := sqlagent.DiscoverCatalog(ctx, db, lab.Database)
	if err != nil {
		return result, err
	}
	catalog.Version = "synthetic-lab-v1"
	if lab.Version != "" {
		catalog.Version = lab.Version
	}
	catalog.Rules = lab.Rules
	for i := range catalog.Tables {
		catalog.Tables[i].AllowedRoles = []string{"admin"}
	}
	if err := sqlagent.ValidateCases(lab.Cases, catalog, 200); err != nil {
		return result, err
	}
	rows, err := db.QueryContext(ctx, "SELECT TABLE_NAME,TABLE_TYPE FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? ORDER BY TABLE_NAME", lab.Database)
	if err != nil {
		return result, err
	}
	var tables []string
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			rows.Close()
			return result, err
		}
		if kind == "VIEW" {
			result.Views++
		} else {
			tables = append(tables, name)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return result, err
	}
	rows.Close()
	for _, name := range tables {
		var count int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM `"+name+"`").Scan(&count); err != nil {
			return result, err
		}
		result.Rows[name] = count
		result.TotalRows += count
	}
	names := []string{}
	for name := range lab.Checks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		var violations int
		if err := db.QueryRowContext(ctx, lab.Checks[name]).Scan(&violations); err != nil {
			return result, err
		}
		result.Checks[name] = violations == 0
		if violations != 0 {
			return result, fmt.Errorf("integrity check %s failed: %d violations", name, violations)
		}
	}
	for _, item := range lab.Cases {
		if item.ReferenceSQL == "" {
			continue
		}
		data, err := queryJSON(ctx, db, item.ReferenceSQL)
		if err != nil {
			return result, err
		}
		result.Oracles[item.ID] = data
		if expected, ok := lab.Expected[item.ID]; ok {
			if result.OracleChecks == nil {
				result.OracleChecks = map[string]bool{}
			}
			actualValue, actualErr := sqlagent.CanonicalResult(string(data), item.Ordered)
			expectedValue, expectedErr := sqlagent.CanonicalResult(string(expected), item.Ordered)
			result.OracleChecks[item.ID] = actualErr == nil && expectedErr == nil && actualValue == expectedValue
			if !result.OracleChecks[item.ID] {
				return result, fmt.Errorf("independent oracle mismatch for %s", item.ID)
			}
		}
	}
	directory := filepath.Join(out, lab.Database)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return result, err
	}
	cases := append([]sqlagent.EvalCase{}, lab.Cases...)
	for i := range cases {
		if expected, ok := lab.Expected[cases[i].ID]; ok {
			// Fixed independently computed values avoid a shared driver defect
			// making generated and reference SQL look equally (but wrongly) correct.
			cases[i].ReferenceSQL, cases[i].ExpectedResult = "", expected
		}
	}
	outputs := map[string]any{"catalog.json": catalog, "cases.json": cases, "verification.json": result}
	if len(lab.Expected) > 0 {
		outputs["reference-cases.json"] = lab.Cases
	}
	for name, value := range outputs {
		data, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return result, err
		}
		if err := os.WriteFile(filepath.Join(directory, name), append(data, '\n'), 0600); err != nil {
			return result, err
		}
	}
	return result, nil
}

func queryJSON(ctx context.Context, db *sql.DB, query string) (json.RawMessage, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	result := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(names))
		pointers := make([]any, len(names))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, err
		}
		row := map[string]any{}
		for i, value := range values {
			if bytes, ok := value.([]byte); ok {
				value = string(bytes)
			}
			row[names[i]] = value
		}
		result = append(result, row)
		if len(result) > 200 {
			return nil, errors.New("reference result exceeded 200 rows")
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

func insert(ctx context.Context, tx *sql.Tx, table string, columns string, rows [][]any) error {
	width := len(strings.Split(columns, ","))
	placeholders := "(" + strings.TrimRight(strings.Repeat("?,", width), ",") + ")"
	for start := 0; start < len(rows); start += 100 {
		end := start + 100
		if end > len(rows) {
			end = len(rows)
		}
		parts := []string{}
		args := []any{}
		for _, row := range rows[start:end] {
			if len(row) != width {
				return fmt.Errorf("seed width mismatch in %s", table)
			}
			parts = append(parts, placeholders)
			args = append(args, row...)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO `"+table+"` ("+columns+") VALUES "+strings.Join(parts, ","), args...); err != nil {
			return err
		}
	}
	return nil
}
