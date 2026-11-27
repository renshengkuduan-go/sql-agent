package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sql-agent/internal/sqlagent"
	"testing"
)

func TestOfflineMemoryCLIAndInvalidModeCombinations(t *testing.T) {
	before, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(before) })
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "recall.json")
	args := []string{"-root", root, "-retrieval-mode", "lexical", "-catalog", "testdata/sqlagent/orders_catalog.json", "-dataset", "testdata/sqlagent/orders_memory_cases.json", "-memory", "testdata/sqlagent/orders_memory.json"}
	call := func(extra ...string) int { return runArgs(append(append([]string{}, args...), extra...)) }
	if code := call("-retrieval-only", "-out", out); code != 0 {
		t.Fatal("offline memory evaluation failed", code)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var report sqlagent.RecallReport
	if err := json.Unmarshal(data, &report); err != nil || len(report.Cases) != 3 || report.HitRate == nil {
		t.Fatal("missing retrieval report", err)
	}
	if code := call("-validate"); code != 0 {
		t.Fatal("fixture validation failed", code)
	}
	for _, extra := range [][]string{{"-retrieval-only", "-execute"}, {"-retrieval-only", "-baseline", out}, {"-validate", "-execute"}, {"-at", "invalid-time"}, {"-mode", "automatic-all-sources"}, {"-mode", "unknown"}} {
		if code := call(extra...); code != 2 {
			t.Fatal("invalid mode accepted", extra, code)
		}
	}
}
