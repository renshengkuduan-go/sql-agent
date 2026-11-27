//go:build ignore

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sql-agent/internal/config"
	"sql-agent/internal/mcpdb"
	"sql-agent/internal/sqlagent"
	"time"
)

func main() {
	legacy := flag.String("legacy-entry", "", "original pinned MCP entry for a before/after transport probe")
	flag.Parse()
	cfg, err := config.Load("data/testlab-v2/.env.lab")
	if err != nil {
		panic("isolated configuration unavailable")
	}
	cfg.MySQL.Database = "sqlagent_lab_v2_telemetry"
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	client, err := mcpdb.Connect(ctx, cfg.MySQL, *legacy)
	if err != nil {
		panic(err)
	}
	defer client.Close()
	result, err := client.Execute(ctx, "SELECT MIN(id) AS id FROM readings")
	if err != nil {
		panic(err)
	}
	text, err := sqlagent.ExtractResult(result)
	if err != nil {
		panic(err)
	}
	actual, err := sqlagent.CanonicalResult(text, false)
	if err != nil {
		panic(err)
	}
	want, _ := sqlagent.CanonicalResult(`[{"id":9007199254740993}]`, false)
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"query": "SELECT MIN(id) AS id FROM readings", "expected": "9007199254740993", "actual": json.RawMessage(text), "exact": actual == want, "original_transport": *legacy != ""})
	if actual != want {
		fmt.Fprintln(os.Stderr, "integer precision mismatch")
		os.Exit(1)
	}
}
