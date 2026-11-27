package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sql-agent/internal/config"
	"sql-agent/internal/datasource"
	"sql-agent/internal/httpapi"
	"sql-agent/internal/identity"
	"sql-agent/internal/project"
	"sql-agent/internal/runtime"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/telemetry"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run() error {
	check := flag.Bool("check", false, "validate standalone startup and business DB connectivity, then exit")
	checkModel := flag.Bool("check-model", false, "verify model native function calling without sending business data, then exit")
	checkJudgeModel := flag.Bool("check-judge-model", false, "verify Qwen evaluator native function calling without sending business data, then exit")
	envPath := flag.String("env", ".env", "environment file in this project")
	root := flag.String("root", "", "standalone SQL Agent project directory")
	flag.Parse()
	if err := project.Enter(*root); err != nil {
		return err
	}
	cfg, err := config.Load(*envPath)
	if err != nil {
		return err
	}
	tracer := telemetry.New(cfg.LangSmith)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tracer.Close(ctx)
	}()
	if _, err := identity.Read(cfg.AuthFile); err != nil {
		return errors.New("API credentials unavailable; run go run ./cmd/setup first")
	}
	app, err := runtime.New(cfg)
	configurationErr := err
	if app != nil {
		defer app.Close()
	}
	if (*check || *checkModel || *checkJudgeModel) && configurationErr != nil {
		return configurationErr
	}
	if *checkJudgeModel {
		if err := app.CheckJudgeModel(context.Background()); err != nil {
			return fmt.Errorf("Qwen evaluator model check failed: %w", err)
		}
		log.Print("Qwen evaluator native function calling check passed")
		return nil
	}
	if *checkModel {
		if err := app.CheckModel(context.Background()); err != nil {
			return err
		}
		log.Print("Model native function calling check passed")
		return nil
	}
	store, err := service.NewStore(cfg.StateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *check {
		if err := app.Connect(ctx); err != nil {
			return err
		}
		log.Print("SQL Agent standalone startup check passed; business database is reachable")
		return nil
	}
	engineFactory := func(ctx context.Context) (sqlagent.Engine, error) {
		if configurationErr != nil {
			return sqlagent.Engine{}, errors.New("SQL Agent configuration is incomplete")
		}
		if err := app.Connect(ctx); err != nil {
			return sqlagent.Engine{}, err
		}
		return app.Engine(ctx)
	}
	svc := &service.Service{Store: store, Engine: engineFactory, Recorder: sqlagent.DirectoryRecorder{Directory: cfg.TraceDir}, TTL: cfg.ReviewTTL}
	svc.Router = func(context.Context) (sqlagent.Engine, error) {
		catalog, err := sqlagent.LoadCatalog(cfg.CatalogPath)
		if err != nil {
			return sqlagent.Engine{}, err
		}
		return runtime.RoutingEngine(cfg, catalog)
	}
	svc.Metadata = func(context.Context) (sqlagent.Engine, error) {
		catalog, err := sqlagent.LoadCatalog(cfg.CatalogPath)
		if err != nil {
			return sqlagent.Engine{}, err
		}
		return runtime.ContextEngine(cfg, catalog)
	}
	if app != nil {
		svc.Analyze = app.Analyze
	} else {
		log.Printf("SQL Agent 工作区可用；模型或数据库配置尚未就绪：%v", configurationErr)
	}
	connections := &datasource.Manager{Config: cfg, Directory: filepath.Join(filepath.Dir(cfg.UsersFile), "connections"), Open: runtime.ConnectionService}
	defer connections.Close()
	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: httpapi.New(svc, cfg.AuthFile, httpapi.Options{Tracer: tracer, Connections: connections, RequestsPerMinute: cfg.RequestsPerMinute, UserConcurrency: cfg.UserConcurrency, GlobalConcurrency: cfg.GlobalConcurrency, UsersFile: cfg.UsersFile, CatalogFile: cfg.CatalogPath, DataSource: cfg.DataSource, DatabaseName: cfg.MySQL.Database, CookieSecure: cfg.CookieSecure, ModelConfigured: (cfg.ModelKey != "" || strings.HasPrefix(cfg.ModelURL, "http://")) && cfg.ValidateJudge() == nil}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 120 * time.Second, IdleTimeout: 60 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	log.Printf("SQL Agent listening on http://%s", listener.Addr())
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
	}
	return nil
}
