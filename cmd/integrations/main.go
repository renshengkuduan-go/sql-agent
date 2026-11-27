package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"sql-agent/internal/config"
	"sql-agent/internal/project"
	"sql-agent/internal/retrieval"
	"sql-agent/internal/telemetry"
	"time"
)

func main() { os.Exit(run(os.Args[1:])) }
func safeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "invalid"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
func run(args []string) int {
	flags := flag.NewFlagSet("integrations", flag.ContinueOnError)
	root := flags.String("root", "", "SQL Agent project directory")
	env := flags.String("env", ".env", "project environment file")
	langsmith := flags.Bool("langsmith", false, "send one metadata-only LangSmith probe")
	vector := flags.Bool("vector", false, "check real embedding provider and Qdrant")
	qdrant := flags.Bool("qdrant", false, "check/create Qdrant collection without embedding")
	if flags.Parse(args) != nil {
		return 2
	}
	if err := project.Enter(*root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	cfg, err := config.Load(*env)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	status := map[string]any{"langsmith": map[string]any{"enabled": cfg.LangSmith.Enabled, "key_configured": cfg.LangSmith.Key != "", "endpoint": safeURL(cfg.LangSmith.Endpoint), "project": cfg.LangSmith.Project}, "hybrid": map[string]any{"enabled": cfg.Hybrid.Enabled, "embedding_key_configured": cfg.Hybrid.EmbeddingKey != "", "embedding_model": cfg.Hybrid.Model, "dimensions": cfg.Hybrid.Dimensions, "qdrant_url": safeURL(cfg.Hybrid.QdrantURL), "collection": cfg.Hybrid.Collection}}
	code := 0
	if *langsmith {
		if cfg.LangSmith.Key == "" {
			status["langsmith_probe"] = "blocked: LANGSMITH_API_KEY is empty"
			code = 2
		} else {
			options := cfg.LangSmith
			options.Enabled = true
			tracer := telemetry.New(options)
			_, span := telemetry.Start(telemetry.WithTracer(context.Background(), tracer), "sql_agent.integration_probe", "chain", map[string]any{"probe": true})
			span.End(map[string]any{"status": "ok"}, nil)
			closeCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			err := tracer.Close(closeCtx)
			cancel()
			stats := tracer.Stats()
			if err != nil || stats.Exported != 1 {
				status["langsmith_probe"] = "failed: check endpoint, workspace and API key"
				code = 1
			} else {
				status["langsmith_probe"] = "passed"
			}
		}
	}
	if *qdrant || *vector {
		options := cfg.Hybrid
		options.Enabled = true
		if *qdrant && !*vector && options.EmbeddingKey == "" {
			options.EmbeddingKey = "unused-metadata-probe"
		}
		if err := options.Validate(); err != nil {
			status["vector_probe"] = err.Error()
			code = 2
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), options.Timeout)
			client := retrieval.New(options)
			var err error
			if *vector {
				err = client.Check(ctx)
			} else {
				err = client.Ensure(ctx)
			}
			cancel()
			if err != nil {
				status["vector_probe"] = err.Error()
				code = 1
			} else {
				if *vector {
					status["vector_probe"] = "passed: embedding and Qdrant"
				} else {
					status["vector_probe"] = "passed: Qdrant metadata; embedding not called"
				}
			}
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(status)
	return code
}
