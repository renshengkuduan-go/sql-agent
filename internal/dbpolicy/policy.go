// Package dbpolicy performs metadata-only query cost checks, independently of the model.
package dbpolicy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net"
	"sql-agent/internal/config"
	"sql-agent/internal/sqlagent"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

type Inspector struct {
	DB      *sql.DB
	MaxRows uint64
	MaxCost float64
	Timeout time.Duration
}

func Open(cfg config.MySQLConfig, maxRows uint64, maxCost float64, timeout time.Duration) (*Inspector, error) {
	connection := mysql.NewConfig()
	connection.User, connection.Passwd, connection.DBName = cfg.Username, cfg.Password, cfg.Database
	connection.Net, connection.Addr = "tcp", net.JoinHostPort(cfg.Host, cfg.Port)
	connection.TLSConfig = cfg.TLS
	connection.Timeout = 5 * time.Second
	connection.ReadTimeout = timeout + time.Second
	db, err := sql.Open("mysql", connection.FormatDSN())
	if err != nil {
		return nil, errors.New("query policy database unavailable")
	}
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(5 * time.Minute)
	return &Inspector{DB: db, MaxRows: maxRows, MaxCost: maxCost, Timeout: timeout}, nil
}

func (p *Inspector) Close() error { return p.DB.Close() }

// Check accepts only SQL that has already passed GuardSQL. EXPLAIN FORMAT=JSON
// plans a SELECT without executing it; raw optimizer errors never reach the model.
func (p *Inspector) Check(ctx context.Context, query string) (sqlagent.Cost, error) {
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	var raw string
	if err := p.DB.QueryRowContext(ctx, "EXPLAIN FORMAT=JSON "+query).Scan(&raw); err != nil {
		return sqlagent.Cost{}, errors.New("query plan unavailable; check schema, SQL semantics and database availability")
	}
	return CheckJSON([]byte(raw), p.MaxRows, p.MaxCost)
}

func CheckJSON(raw []byte, maxRows uint64, maxCost float64) (sqlagent.Cost, error) {
	if len(raw) > 1<<20 {
		return sqlagent.Cost{}, errors.New("query plan is too large")
	}
	var plan any
	if json.Unmarshal(raw, &plan) != nil {
		return sqlagent.Cost{}, errors.New("invalid query plan")
	}
	cost := sqlagent.Cost{}
	seen := false
	invalid := false
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, item := range value {
				if key == "rows_examined_per_scan" || key == "rows_produced_per_join" || key == "query_cost" {
					number := float64(-1)
					switch v := item.(type) {
					case float64:
						number = v
					case string:
						parsed, err := strconv.ParseFloat(v, 64)
						if err == nil {
							number = parsed
						}
					}
					if number < 0 || math.IsInf(number, 0) || math.IsNaN(number) || number >= float64(^uint64(0)) {
						invalid = true
						continue
					}
					seen = true
					if key == "query_cost" {
						if number > cost.QueryCost {
							cost.QueryCost = number
						}
					} else if uint64(math.Ceil(number)) > cost.EstimatedRows {
						cost.EstimatedRows = uint64(math.Ceil(number))
					}
				}
				walk(item)
			}
		case []any:
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(plan)
	// Empty/optimized-away tables are valid MySQL plans, but arbitrary empty JSON is not.
	var envelope map[string]json.RawMessage
	_ = json.Unmarshal(raw, &envelope)
	_, hasBlock := envelope["query_block"]
	if invalid || !hasBlock || (!seen && !strings.Contains(string(raw), `"message"`)) {
		return cost, errors.New("unsupported or incomplete query plan")
	}
	if (maxRows > 0 && cost.EstimatedRows > maxRows) || (maxCost > 0 && cost.QueryCost > maxCost) {
		return cost, sqlagent.ErrQueryCostLimit
	}
	return cost, nil
}

// TimedSELECT adds only a trusted, server-owned optimizer directive. SQL from
// the model is checked and canonicalized before entering this function.
func TimedSELECT(query string, timeout time.Duration) string {
	if !strings.HasPrefix(query, "select ") {
		return query
	}
	milliseconds := timeout.Milliseconds()
	if milliseconds < 1 {
		milliseconds = 1
	}
	return "select /*+ MAX_EXECUTION_TIME(" + strconv.FormatInt(milliseconds, 10) + ") */ " + strings.TrimPrefix(query, "select ")
}
