package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"sql-agent/internal/retrieval"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/telemetry"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/joho/godotenv"
)

type Config struct {
	Hybrid                                                retrieval.Config
	LangSmith                                             telemetry.Config
	Addr, CatalogPath, AuthFile, StateDir, TraceDir       string
	MaxRows                                               int
	QueryTimeout, ReviewTTL, ModelTimeout                 time.Duration
	Location                                              *time.Location
	ModelURL, ModelName, ModelKey, MCPEntry               string
	JudgeURL, JudgeName, JudgeKey                         string
	JudgeTimeout                                          time.Duration
	MySQL                                                 MySQLConfig
	DataSource, PolicyVersion                             string
	Loop                                                  sqlagent.LoopLimits
	MaxEstimatedRows, MaxQueryCost                        int
	RequestsPerMinute, UserConcurrency, GlobalConcurrency int
	SummarizeResults                                      bool
	RetrievalJudge                                        bool
	KnowledgePath                                         string
	UsersFile                                             string
	CookieSecure                                          bool
}

type MySQLConfig struct{ Host, Port, Username, Password, Database, TLS string }

// Load reads only this project's file and explicit process environment. It does
// not search parent directories or export secrets into subprocess environments.
func Load(path string) (Config, error) {
	values, err := godotenv.Read(path)
	if err != nil && !os.IsNotExist(err) {
		return Config{}, errors.New("cannot read environment configuration")
	}
	get := func(key, fallback string) string {
		if value, ok := os.LookupEnv(key); ok {
			return value
		}
		if value, ok := values[key]; ok {
			return value
		}
		return fallback
	}
	integer := func(key string, fallback int) (int, error) {
		value, err := strconv.Atoi(get(key, strconv.Itoa(fallback)))
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer", key)
		}
		return value, nil
	}
	maxRows, err := integer("SQL_AGENT_MAX_ROWS", 200)
	if err != nil {
		return Config{}, err
	}
	querySeconds, err := integer("SQL_AGENT_TIMEOUT_SECONDS", 10)
	if err != nil {
		return Config{}, err
	}
	ttlSeconds, err := integer("SQL_AGENT_REVIEW_TTL_SECONDS", 900)
	if err != nil {
		return Config{}, err
	}
	modelSeconds, err := integer("MODEL_TIMEOUT_SECONDS", 45)
	if err != nil {
		return Config{}, err
	}
	judgeSeconds, err := integer("JUDGE_TIMEOUT_SECONDS", 25)
	if err != nil {
		return Config{}, err
	}
	limits := map[string]int{}
	defaults := sqlagent.DefaultLoopLimits()
	for key, fallback := range map[string]int{"SQL_AGENT_MAX_STEPS": defaults.MaxSteps, "SQL_AGENT_MAX_TOOL_CALLS": defaults.MaxToolCalls, "SQL_AGENT_TOKEN_BUDGET": defaults.MaxTokens, "SQL_AGENT_MAX_OUTPUT_TOKENS": defaults.MaxOutputTokens, "SQL_AGENT_CONTEXT_BYTES": defaults.MaxContextBytes, "SQL_AGENT_LOOP_TIMEOUT_SECONDS": int(defaults.Timeout / time.Second), "SQL_AGENT_MAX_ESTIMATED_ROWS": 100000, "SQL_AGENT_MAX_QUERY_COST": 10000, "SQL_AGENT_REQUESTS_PER_MINUTE": 20, "SQL_AGENT_USER_CONCURRENCY": 2, "SQL_AGENT_GLOBAL_CONCURRENCY": 8} {
		value, parseErr := integer(key, fallback)
		if parseErr != nil {
			return Config{}, parseErr
		}
		limits[key] = value
	}
	summarize, err := strconv.ParseBool(get("SQL_AGENT_SUMMARIZE_RESULTS", "false"))
	if err != nil {
		return Config{}, errors.New("SQL_AGENT_SUMMARIZE_RESULTS must be a boolean")
	}
	retrievalJudge, err := strconv.ParseBool(get("SQL_AGENT_RETRIEVAL_JUDGE", "true"))
	if err != nil {
		return Config{}, errors.New("SQL_AGENT_RETRIEVAL_JUDGE must be a boolean")
	}
	cookieSecure, err := strconv.ParseBool(get("SQL_AGENT_COOKIE_SECURE", "false"))
	if err != nil {
		return Config{}, errors.New("SQL_AGENT_COOKIE_SECURE must be a boolean")
	}
	tracing, err := strconv.ParseBool(get("LANGSMITH_TRACING", "false"))
	if err != nil {
		return Config{}, errors.New("LANGSMITH_TRACING must be a boolean")
	}
	langsmith := telemetry.Config{Enabled: tracing, Endpoint: strings.TrimRight(get("LANGSMITH_ENDPOINT", "https://api.smith.langchain.com"), "/"), Key: get("LANGSMITH_API_KEY", ""), Project: get("LANGSMITH_PROJECT", "sql-agent"), Workspace: get("LANGSMITH_WORKSPACE_ID", "")}
	hybridEnabled, err := strconv.ParseBool(get("SQL_AGENT_HYBRID_RETRIEVAL", "false"))
	if err != nil {
		return Config{}, errors.New("SQL_AGENT_HYBRID_RETRIEVAL must be a boolean")
	}
	dimensions, err := integer("EMBEDDING_DIMENSIONS", 1024)
	if err != nil {
		return Config{}, err
	}
	hybridSeconds, err := integer("HYBRID_TIMEOUT_SECONDS", 8)
	if err != nil {
		return Config{}, err
	}
	topK, err := integer("HYBRID_TOP_K", 12)
	if err != nil {
		return Config{}, err
	}
	rrfK, err := integer("HYBRID_RRF_K", 60)
	if err != nil {
		return Config{}, err
	}
	minScore, err := strconv.ParseFloat(get("HYBRID_MIN_SCORE", "0.2"), 64)
	if err != nil {
		return Config{}, errors.New("HYBRID_MIN_SCORE must be numeric")
	}
	hybrid := retrieval.Config{Enabled: hybridEnabled, EmbeddingURL: strings.TrimRight(get("EMBEDDING_BASE_URL", "https://dashscope.aliyuncs.com/compatible-mode/v1"), "/"), Model: get("EMBEDDING_MODEL", "text-embedding-v4"), EmbeddingKey: get("EMBEDDING_API_KEY", ""), Dimensions: dimensions, QdrantURL: strings.TrimRight(get("QDRANT_URL", "http://127.0.0.1:6333"), "/"), QdrantKey: get("QDRANT_API_KEY", ""), Collection: get("QDRANT_COLLECTION", "sql_agent_retrieval"), Timeout: time.Duration(hybridSeconds) * time.Second, TopK: topK, RRFK: rrfK, MinScore: minScore}
	if err := hybrid.Validate(); err != nil {
		return Config{}, err
	}
	if tracing {
		endpoint, err := url.Parse(langsmith.Endpoint)
		if err != nil || endpoint.Host == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || langsmith.Key == "" || strings.TrimSpace(langsmith.Project) == "" {
			return Config{}, errors.New("LangSmith tracing requires a valid LANGSMITH_ENDPOINT, LANGSMITH_PROJECT and LANGSMITH_API_KEY")
		}
	}
	location, err := time.LoadLocation(get("SQL_AGENT_TIMEZONE", "Asia/Shanghai"))
	if err != nil {
		return Config{}, errors.New("invalid SQL_AGENT_TIMEZONE")
	}
	cfg := Config{
		Hybrid:    hybrid,
		LangSmith: langsmith,
		JudgeURL:  strings.TrimRight(get("JUDGE_BASE_URL", "https://dashscope.aliyuncs.com/compatible-mode/v1"), "/"),
		JudgeName: get("JUDGE_MODEL_NAME", "qwen-plus"), JudgeKey: get("JUDGE_API_KEY", ""), JudgeTimeout: time.Duration(judgeSeconds) * time.Second,
		RetrievalJudge: retrievalJudge,
		UsersFile:      get("SQL_AGENT_USERS_FILE", "data/accounts/users.json"), CookieSecure: cookieSecure,
		KnowledgePath: get("SQL_AGENT_KNOWLEDGE", "config/knowledge.json"),
		Addr:          get("SQL_AGENT_ADDR", "127.0.0.1:8081"), CatalogPath: get("SQL_AGENT_CATALOG", "config/catalog.json"),
		AuthFile: get("SQL_AGENT_AUTH_FILE", "config/api_keys.local.json"), StateDir: get("SQL_AGENT_STATE_DIR", "data/reviews"), TraceDir: get("SQL_AGENT_TRACE_DIR", "data/traces"),
		MaxRows: maxRows, QueryTimeout: time.Duration(querySeconds) * time.Second, ReviewTTL: time.Duration(ttlSeconds) * time.Second, ModelTimeout: time.Duration(modelSeconds) * time.Second, Location: location,
		ModelURL: strings.TrimRight(get("MODEL_BASE_URL", "https://api.deepseek.com/v1"), "/"), ModelName: get("MODEL_NAME", "deepseek-chat"), ModelKey: get("MODEL_API_KEY", ""), MCPEntry: get("MCP_ENTRY", ""),
		MySQL:      MySQLConfig{Host: get("MYSQL_HOST", "127.0.0.1"), Port: get("MYSQL_PORT", "3306"), Username: get("MYSQL_USERNAME", ""), Password: get("MYSQL_PASSWORD", ""), Database: get("MYSQL_DATABASE", ""), TLS: get("MYSQL_TLS", "false")},
		DataSource: get("SQL_AGENT_DATASOURCE_ID", "business"), PolicyVersion: get("SQL_AGENT_POLICY_VERSION", "1"),
		Loop:             sqlagent.LoopLimits{MaxSteps: limits["SQL_AGENT_MAX_STEPS"], MaxToolCalls: limits["SQL_AGENT_MAX_TOOL_CALLS"], MaxTokens: limits["SQL_AGENT_TOKEN_BUDGET"], MaxOutputTokens: limits["SQL_AGENT_MAX_OUTPUT_TOKENS"], MaxContextBytes: limits["SQL_AGENT_CONTEXT_BYTES"], Timeout: time.Duration(limits["SQL_AGENT_LOOP_TIMEOUT_SECONDS"]) * time.Second},
		MaxEstimatedRows: limits["SQL_AGENT_MAX_ESTIMATED_ROWS"], MaxQueryCost: limits["SQL_AGENT_MAX_QUERY_COST"], RequestsPerMinute: limits["SQL_AGENT_REQUESTS_PER_MINUTE"], UserConcurrency: limits["SQL_AGENT_USER_CONCURRENCY"], GlobalConcurrency: limits["SQL_AGENT_GLOBAL_CONCURRENCY"], SummarizeResults: summarize,
	}
	// Qwen uses an explicit project credential. Never pick up a global provider
	// key or reuse the planner's MODEL_API_KEY implicitly.
	if maxRows < 1 || maxRows > 10000 || querySeconds < 1 || querySeconds > 60 || ttlSeconds < 1 || ttlSeconds > 86400 || modelSeconds < 1 || modelSeconds > 120 || judgeSeconds < 1 || judgeSeconds > 120 {
		return Config{}, errors.New("SQL/model limits are outside supported ranges")
	}
	if err := cfg.ValidateLimits(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) ValidateLimits() error {
	if c.Loop.MaxSteps < 1 || c.Loop.MaxSteps > 24 || c.Loop.MaxToolCalls < 1 || c.Loop.MaxToolCalls > 24 || c.Loop.MaxTokens < 1024 || c.Loop.MaxTokens > 1000000 || c.Loop.MaxOutputTokens < 128 || c.Loop.MaxOutputTokens > 8192 || c.Loop.MaxContextBytes < 1024 || c.Loop.MaxContextBytes > 256000 || c.Loop.Timeout < time.Second || c.Loop.Timeout > 90*time.Second || c.MaxEstimatedRows < 1 || c.MaxQueryCost < 1 || c.RequestsPerMinute < 1 || c.RequestsPerMinute > 600 || c.UserConcurrency < 1 || c.GlobalConcurrency < c.UserConcurrency || c.GlobalConcurrency > 128 || strings.TrimSpace(c.DataSource) == "" || strings.TrimSpace(c.PolicyVersion) == "" {
		return errors.New("invalid agent budget, data source or concurrency limits")
	}
	return nil
}

// DataSourceFingerprint excludes passwords and binds pending approvals to the
// environment, target database, execution identity, transport and policy version.
func (c Config) DataSourceFingerprint() string {
	data, _ := json.Marshal([]any{c.DataSource, c.MySQL.Host, c.MySQL.Port, c.MySQL.Database, c.MySQL.Username, c.MySQL.TLS, c.MCPEntry, "mcp-server-mysql@1.0.42", "mysql-wire-precision-v2", c.PolicyVersion, c.MaxEstimatedRows, c.MaxQueryCost, "dbpolicy-v1"})
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (c Config) Validate() error {
	if _, _, err := net.SplitHostPort(c.Addr); err != nil {
		return errors.New("invalid SQL_AGENT_ADDR")
	}
	if c.CatalogPath == "" || c.AuthFile == "" || c.StateDir == "" || c.TraceDir == "" {
		return errors.New("SQL configuration paths cannot be empty")
	}
	endpoint, err := url.Parse(c.ModelURL)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return errors.New("invalid MODEL_BASE_URL")
	}
	if c.ModelName == "" {
		return errors.New("MODEL_NAME is required")
	}
	if endpoint.Scheme == "https" && c.ModelKey == "" {
		return errors.New("MODEL_API_KEY is required for a remote HTTPS model")
	}
	if err := c.ValidateJudge(); err != nil {
		return err
	}
	return c.MySQL.Validate()
}

func (c Config) ValidateJudge() error {
	if !c.RetrievalJudge {
		return nil
	}
	endpoint, err := url.Parse(c.JudgeURL)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return errors.New("invalid JUDGE_BASE_URL")
	}
	if strings.TrimSpace(c.JudgeName) == "" {
		return errors.New("JUDGE_MODEL_NAME is required")
	}
	if c.JudgeTimeout < time.Second || c.JudgeTimeout > 120*time.Second {
		return errors.New("JUDGE_TIMEOUT_SECONDS must be between 1 and 120")
	}
	if endpoint.Scheme == "https" && strings.TrimSpace(c.JudgeKey) == "" {
		return errors.New("Qwen retrieval evaluator is not configured: set JUDGE_API_KEY in the project .env; global provider and planner credentials will not be reused")
	}
	return nil
}

func (c MySQLConfig) Validate() error {
	for _, item := range []struct{ name, value string }{{"MYSQL_HOST", c.Host}, {"MYSQL_USERNAME", c.Username}, {"MYSQL_DATABASE", c.Database}} {
		value := strings.ToLower(strings.TrimSpace(item.value))
		if value == "" || strings.HasPrefix(value, "your-") || strings.HasPrefix(value, "your_") {
			return fmt.Errorf("%s is not configured", item.name)
		}
	}
	port, err := strconv.Atoi(c.Port)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("invalid MYSQL_PORT")
	}
	if c.TLS != "" && c.TLS != "true" && c.TLS != "false" {
		return errors.New("MYSQL_TLS must be true or false")
	}
	return nil
}
