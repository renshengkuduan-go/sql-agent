package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"sql-agent/internal/config"
	"sql-agent/internal/model"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
)

// ConnectionService keeps query state across requests while closing database and
// MCP resources at the end of each request, so edits never reuse stale credentials.
func ConnectionService(cfg config.Config, catalog sqlagent.Catalog, store *service.Store) (*service.Service, func(), error) {
	var app *Runtime
	svc := &service.Service{Store: store, TTL: cfg.ReviewTTL, Recorder: sqlagent.DirectoryRecorder{Directory: cfg.TraceDir}}
	svc.Metadata = func(context.Context) (sqlagent.Engine, error) {
		return ContextEngine(cfg, catalog)
	}
	svc.Router = func(context.Context) (sqlagent.Engine, error) { return RoutingEngine(cfg, catalog) }
	svc.Engine = func(ctx context.Context) (sqlagent.Engine, error) {
		if app == nil {
			var err error
			app, err = New(cfg)
			if err != nil {
				return sqlagent.Engine{}, err
			}
		}
		if err := app.Connect(ctx); err != nil {
			return sqlagent.Engine{}, err
		}
		engine, err := app.Engine(ctx)
		engine.Catalog = catalog
		return engine, err
	}
	svc.Analyze = func(ctx context.Context, trace *sqlagent.Trace, result string) (sqlagent.Analysis, error) {
		return app.Analyze(ctx, trace, result)
	}
	return svc, func() {
		if app != nil {
			_ = app.Close()
		}
	}, nil
}

// Routing needs authorized metadata and the judge, not MySQL or a Node process.
func RoutingEngine(cfg config.Config, catalog sqlagent.Catalog) (sqlagent.Engine, error) {
	if !cfg.RetrievalJudge {
		return sqlagent.Engine{}, errors.New("source router is disabled")
	}
	if err := cfg.ValidateJudge(); err != nil {
		return sqlagent.Engine{}, err
	}
	version, _ := json.Marshal([]string{"openai-compatible", cfg.JudgeURL, cfg.JudgeName})
	return sqlagent.Engine{Catalog: catalog, Judge: model.New(cfg.JudgeURL, cfg.JudgeName, cfg.JudgeKey, cfg.JudgeTimeout).Chat,
		JudgeModelVersion: string(version), JudgeTimeout: cfg.JudgeTimeout, Loop: cfg.Loop,
		Recorder: sqlagent.DirectoryRecorder{Directory: cfg.TraceDir}}, nil
}

// ContextEngine derives exactly the same memory scope as Engine without opening
// MySQL or starting MCP. Browsing history must not create database connections.
func ContextEngine(cfg config.Config, catalog sqlagent.Catalog) (sqlagent.Engine, error) {
	knowledge, err := sqlagent.LoadKnowledge(cfg.KnowledgePath)
	return sqlagent.Engine{Catalog: catalog, DataSourceID: cfg.DataSourceFingerprint(), PolicyVersion: cfg.PolicyVersion, Knowledge: knowledge,
		MaxRows: cfg.MaxRows, QueryTimeout: cfg.QueryTimeout, Location: cfg.Location}, err
}
