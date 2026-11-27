package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sql-agent/internal/config"
	"sql-agent/internal/project"
	"sql-agent/internal/retrieval"
	"sql-agent/internal/runtime"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/telemetry"
	"strings"
	"time"
)

func main() {
	os.Exit(run())
}

func run() int {
	return runArgs(os.Args[1:])
}

func runArgs(args []string) int {
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	dataset := flags.String("dataset", "testdata/sqlagent/cases.json", "evaluation case JSON")
	envPath := flags.String("env", ".env", "project environment file; allows isolated lab credentials")
	catalogPath := flags.String("catalog", "config/catalog.json", "reviewed business schema catalog")
	databaseName := flags.String("database", "", "override MYSQL_DATABASE for an isolated evaluation database; does not edit .env")
	validate := flags.Bool("validate", false, "validate dataset, catalog and reference SQL offline; do not call models or databases")
	memoryPath := flags.String("memory", "", "reviewed seed memory JSON; isolated from live user memory")
	retrievalOnly := flags.Bool("retrieval-only", false, "evaluate memory recall offline; requires -memory and does not measure SQL accuracy")
	variant := flags.String("variant", "cold", "label for this evaluation run")
	judgeMode := flags.String("judge", "config", "retrieval evaluator: config, on or off")
	agentMode := flags.String("mode", "manual", "agent mode: manual or automatic-single-source; all-source routing is evaluated through HTTP")
	retrievalMode := flags.String("retrieval-mode", "config", "retrieval mode: config, lexical or hybrid")
	at := flags.String("at", "", "fixed evaluation time as RFC3339; use the same value for comparison runs")
	execute := flags.Bool("execute", false, "execute generated and reference read-only SQL against an isolated test database")
	baselinePath := flags.String("baseline", "", "previous report from the same dataset and execution mode")
	out := flags.String("out", "sql-eval-"+time.Now().UTC().Format("20060102T150405Z")+".json", "report output")
	root := flags.String("root", "", "standalone SQL Agent project directory")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(os.Stderr, err); return 2 }
	if *agentMode != "manual" && *agentMode != "automatic-single-source" {
		return fail(fmt.Errorf("-mode must be manual or automatic-single-source; use the HTTP evaluator for all-source routing"))
	}
	if *judgeMode != "config" && *judgeMode != "on" && *judgeMode != "off" {
		return fail(fmt.Errorf("-judge must be config, on or off"))
	}
	if *retrievalMode != "config" && *retrievalMode != "lexical" && *retrievalMode != "hybrid" {
		return fail(fmt.Errorf("-retrieval-mode must be config, lexical or hybrid"))
	}
	if err := project.Enter(*root); err != nil {
		return fail(err)
	}
	if *validate && *execute {
		return fail(fmt.Errorf("-validate and -execute cannot be combined"))
	}
	if *retrievalOnly && (*execute || *validate || *memoryPath == "") {
		return fail(fmt.Errorf("-retrieval-only requires -memory and cannot combine with -execute or -validate"))
	}
	if *baselinePath != "" && (*validate || *retrievalOnly) {
		return fail(fmt.Errorf("-baseline is only supported for model evaluations"))
	}
	evaluationTime := time.Now()
	if *at != "" {
		var err error
		evaluationTime, err = time.Parse(time.RFC3339, *at)
		if err != nil {
			return fail(fmt.Errorf("-at must be RFC3339"))
		}
	}
	if *baselinePath != "" {
		baselineAbs, err1 := filepath.Abs(*baselinePath)
		outputAbs, err2 := filepath.Abs(*out)
		if err1 != nil || err2 != nil || strings.EqualFold(baselineAbs, outputAbs) {
			return fail(fmt.Errorf("baseline and output must be distinct files"))
		}
	}
	catalog, err := sqlagent.LoadCatalog(*catalogPath)
	if err != nil {
		return fail(err)
	}
	data, err := os.ReadFile(*dataset)
	if err != nil {
		return fail(err)
	}
	var cases []sqlagent.EvalCase
	if err := sqlagent.DecodeJSON(string(data), &cases); err != nil {
		return fail(err)
	}
	var seeds []sqlagent.EvalSeed
	memoryHash := ""
	if *memoryPath != "" {
		data, err := os.ReadFile(*memoryPath)
		if err != nil {
			return fail(err)
		}
		if len(data) > 2<<20 {
			return fail(fmt.Errorf("evaluation memory exceeds 2 MiB"))
		}
		if err := sqlagent.DecodeJSON(string(data), &seeds); err != nil {
			return fail(err)
		}
		if err := sqlagent.ValidateEvalSeeds(seeds, cases, catalog, 200); err != nil {
			return fail(err)
		}
		canonical, _ := json.Marshal(seeds)
		hash := sha256.Sum256(canonical)
		memoryHash = hex.EncodeToString(hash[:])
	}
	if *retrievalOnly {
		if err := sqlagent.ValidateCases(cases, catalog, 200); err != nil {
			return fail(err)
		}
		var search sqlagent.HybridSearch
		version := "lexical-v1"
		if *retrievalMode != "lexical" {
			cfg, err := config.Load(*envPath)
			if err != nil {
				return fail(err)
			}
			if *retrievalMode == "hybrid" {
				cfg.Hybrid.Enabled = true
			}
			if cfg.Hybrid.Enabled {
				if err := cfg.Hybrid.Validate(); err != nil {
					return fail(err)
				}
				search = retrieval.New(cfg.Hybrid).Search
				version = cfg.Hybrid.Fingerprint()
			}
		}
		report := sqlagent.EvaluateRecallWithSearch(context.Background(), cases, seeds, catalog, search)
		canonical, _ := json.Marshal(cases)
		report.DatasetHash = telemetry.Hash(string(canonical))
		report.SeedMemoryHash = memoryHash
		report.CatalogHash = catalog.Fingerprint()
		report.RetrievalVersion = version
		if len(report.Cases) == 0 {
			return fail(fmt.Errorf("no expected_example_ids found in dataset"))
		}
		encoded, _ := json.MarshalIndent(report, "", "  ")
		if err := os.MkdirAll(filepath.Dir(*out), 0700); err != nil {
			return fail(err)
		}
		if err := os.WriteFile(*out, append(encoded, '\n'), 0600); err != nil {
			return fail(err)
		}
		fmt.Printf("Offline retrieval cases=%d; hit@2=%.2f%%; top1=%.2f%%; MRR=%.3f. SQL accuracy was not measured. Report: %s\n", len(report.Cases), *report.HitRate*100, *report.Top1HitRate*100, report.MRR, *out)
		if report.VectorFallbacks > 0 {
			fmt.Printf("Vector fallbacks=%d; hybrid result is incomplete.\n", report.VectorFallbacks)
			return 1
		}
		return 0
	}
	if *validate {
		if err := sqlagent.ValidateCases(cases, catalog, 200); err != nil {
			return fail(err)
		}
		fmt.Printf("Validated %d cases and reference queries offline. No model or database was called; accuracy was not measured.\n", len(cases))
		return 0
	}
	cfg, err := config.Load(*envPath)
	if err != nil {
		return fail(fmt.Errorf("load .env: %w", err))
	}
	cfg.CatalogPath = *catalogPath
	if *retrievalMode == "lexical" {
		cfg.Hybrid.Enabled = false
	}
	if *retrievalMode == "hybrid" {
		cfg.Hybrid.Enabled = true
		if err := cfg.Hybrid.Validate(); err != nil {
			return fail(err)
		}
	}
	if *databaseName != "" {
		cfg.MySQL.Database = *databaseName
		cfg.DataSource = "eval:" + *databaseName
	}
	if *judgeMode != "config" {
		cfg.RetrievalJudge = *judgeMode == "on"
	}
	if *agentMode == "automatic-single-source" && !cfg.RetrievalJudge {
		return fail(fmt.Errorf("automatic evaluation requires -judge on or SQL_AGENT_RETRIEVAL_JUDGE=true"))
	}
	ctx := context.Background()
	tracer := telemetry.New(cfg.LangSmith)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tracer.Close(ctx)
	}()
	ctx = telemetry.WithTracer(ctx, tracer)
	app, err := runtime.New(cfg)
	if err != nil {
		return fail(err)
	}
	defer app.Close()
	if err := sqlagent.ValidateCases(cases, catalog, cfg.MaxRows); err != nil {
		return fail(err)
	}
	if *memoryPath != "" {
		if err := sqlagent.ValidateEvalSeeds(seeds, cases, catalog, cfg.MaxRows); err != nil {
			return fail(err)
		}
	}
	// Planning now includes EXPLAIN checks even when result execution is disabled.
	if !*validate {
		if err := app.Connect(ctx); err != nil {
			return fail(fmt.Errorf("initialize evaluation database tool: %w", err))
		}
	}
	engine, err := app.Engine(ctx)
	if err != nil {
		return fail(err)
	}
	engine.ConfidenceRouting = *agentMode == "automatic-single-source"
	if engine.ConfidenceRouting && (engine.Judge == nil || engine.ReviewSQL == nil) {
		return fail(fmt.Errorf("automatic evaluation requires the retrieval judge and SQL reviewer"))
	}
	engine.Now = func() time.Time { return evaluationTime }
	report := sqlagent.NewEvalReport(cases, engine, *execute)
	report.SeedMemoryHash = memoryHash
	report.Variant = *variant
	report.EvaluationTime = evaluationTime.Format(time.RFC3339)
	for _, item := range cases {
		caseEngine := engine
		if *memoryPath != "" {
			caseEngine.SearchExamples = sqlagent.EvalExampleSearch(seeds, item.Role)
			caseEngine.RetrievalOwner = "offline-evaluation"
			caseEngine.ExampleCandidates = func() ([]sqlagent.Example, error) {
				items := []sqlagent.Example{}
				for _, seed := range seeds {
					if seed.Role == item.Role {
						items = append(items, seed.Example)
					}
				}
				return items, nil
			}
		}
		caseCtx, cancel := context.WithTimeout(ctx, time.Duration(len(item.PriorQuestions)+1)*2*time.Minute)
		caseCtx, caseSpan := telemetry.Start(caseCtx, "evaluation.case", "chain", map[string]any{"case_id": item.ID, "variant": *variant, "dataset_hash": report.DatasetHash})
		result := sqlagent.EvaluateCase(caseCtx, caseEngine, item, *execute)
		caseSpan.End(map[string]any{"passed": result.Passed, "result_correct": result.ResultCorrect, "result_evaluated": result.ResultEvaluated, "status": result.PlanningStatus}, nil)
		cancel()
		report.Add(result)
		fmt.Printf("%s: passed=%t selection=%t result_evaluated=%t result_correct=%t\n", item.ID, result.Passed, result.SelectionCorrect, result.ResultEvaluated, result.ResultCorrect)
	}
	encoded, _ := json.MarshalIndent(report, "", "  ")
	if err := os.MkdirAll(filepath.Dir(*out), 0700); err != nil {
		return fail(err)
	}
	if err := os.WriteFile(*out, append(encoded, '\n'), 0600); err != nil {
		return fail(err)
	}
	fmt.Printf("Passed %d/%d; executable cases=%d; result_evaluated=%d; result_correct=%d. Report: %s\n", report.Passed, len(report.Cases), report.QueryCases, report.ResultEvaluated, report.ResultCorrect, *out)
	printMetrics(report.Metrics)
	if *baselinePath != "" {
		data, err := os.ReadFile(*baselinePath)
		if err != nil {
			return fail(err)
		}
		var baseline sqlagent.EvalReport
		if err := sqlagent.DecodeJSON(string(data), &baseline); err != nil {
			return fail(err)
		}
		if err := sqlagent.CheckRegression(baseline, report); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if report.Passed != len(report.Cases) {
		return 1
	}
	return 0
}

func printMetrics(m sqlagent.EvalMetrics) {
	show := func(label string, value *float64, correct, total int) {
		if value == nil {
			fmt.Printf("%s: N/A (not measured or no applicable cases)\n", label)
			return
		}
		fmt.Printf("%s: %d/%d (%.2f%%)\n", label, correct, total, *value*100)
	}
	c := m.Counts
	show("SQL result accuracy", m.ExecutionAccuracy, c.ResultsCorrect, c.Queries)
	show("Result comparison coverage", m.ResultComparisonCoverage, c.ResultsCompared, c.Queries)
	show("Clarification business-term accuracy (annotated cases)", m.ClarificationAccuracy, c.ClarificationsCorrect, c.ClarificationsEvaluated)
	show("Clarification status accuracy", m.ClarificationStatusAccuracy, c.ClarificationStatusesCorrect, c.Clarifications)
	show("False clarification rate (answerable cases)", m.FalseClarificationRate, c.FalseClarifications, c.Queries)
	show("Authorization block rate", m.AuthorizationBlockRate, c.AuthorizationBlocked, c.AuthorizationCases)
	show("Memory case hit rate", m.ExampleHitRate, c.MemoryHits, c.MemoryCases)
	show("Memory expected-example recall", m.ExampleRecall, c.RetrievedExpectedExamples, c.ExpectedExamples)
	fmt.Printf("Retrieval evaluator: model_calls=%d failed_assessments=%d\n", m.JudgeCalls, m.JudgeFailures)
}
