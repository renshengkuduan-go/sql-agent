package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadValidatesBudgetsAndEnvironmentOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.env")
	if err := os.WriteFile(path, []byte("SQL_AGENT_MAX_STEPS=6\nSQL_AGENT_SUMMARIZE_RESULTS=false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.Loop.MaxSteps != 6 || cfg.SummarizeResults {
		t.Fatalf("defaults invalid: %+v", err)
	}
	if cfg.ModelURL != "https://api.deepseek.com/v1" || cfg.ModelName != "deepseek-chat" {
		t.Fatal("standalone default provider should be DeepSeek")
	}
	if cfg.Loop.MaxTokens != 256000 || cfg.Loop.MaxSteps != 6 || cfg.Loop.MaxToolCalls != 16 || cfg.Loop.Timeout != 90*time.Second {
		t.Fatal("default budget must leave room for SQL revision and re-review")
	}
	t.Setenv("SQL_AGENT_MAX_STEPS", "8")
	cfg, err = Load(path)
	if err != nil || cfg.Loop.MaxSteps != 8 {
		t.Fatal("process environment should take precedence")
	}
	t.Setenv("SQL_AGENT_MAX_STEPS", "0")
	if _, err := Load(path); err == nil {
		t.Fatal("zero budget should be rejected")
	}
}
func TestDataSourceFingerprintBindsTargetAndExcludesPassword(t *testing.T) {
	base := Config{DataSource: "test", PolicyVersion: "1", MaxEstimatedRows: 100, MaxQueryCost: 10, MySQL: MySQLConfig{Host: "db", Port: "3306", Username: "reader", Password: "secret", Database: "business", TLS: "true"}}
	for _, change := range []func(*Config){func(c *Config) { c.MySQL.Host = "other" }, func(c *Config) { c.MySQL.Port = "3307" }, func(c *Config) { c.MySQL.Database = "other" }, func(c *Config) { c.MySQL.Username = "other" }, func(c *Config) { c.DataSource = "prod" }, func(c *Config) { c.PolicyVersion = "2" }, func(c *Config) { c.MaxEstimatedRows++ }} {
		changed := base
		change(&changed)
		if changed.DataSourceFingerprint() == base.DataSourceFingerprint() {
			t.Fatal("execution boundary change did not invalidate identity")
		}
	}
	rotated := base
	rotated.MySQL.Password = "rotated-secret"
	if rotated.DataSourceFingerprint() != base.DataSourceFingerprint() {
		t.Fatal("password must not enter approval fingerprint")
	}
}

func TestRetrievalJudgeDefaultAndOptOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.env")
	cfg, err := Load(path)
	if err != nil || !cfg.RetrievalJudge {
		t.Fatal("retrieval evaluator should be enabled by default", err)
	}
	t.Setenv("SQL_AGENT_RETRIEVAL_JUDGE", "false")
	cfg, err = Load(path)
	if err != nil || cfg.RetrievalJudge {
		t.Fatal("retrieval evaluator opt-out ignored", err)
	}
	t.Setenv("SQL_AGENT_RETRIEVAL_JUDGE", "invalid")
	if _, err := Load(path); err == nil {
		t.Fatal("invalid judge configuration accepted")
	}
}

func TestQwenConfigIsIndependentAndDoesNotReusePlannerKey(t *testing.T) {
	t.Setenv("JUDGE_API_KEY", "")
	t.Setenv("DASHSCOPE_API_KEY", "")
	t.Setenv("MODEL_API_KEY", "planner-secret")
	path := filepath.Join(t.TempDir(), "missing.env")
	cfg, err := Load(path)
	if err != nil || cfg.JudgeURL != "https://dashscope.aliyuncs.com/compatible-mode/v1" || cfg.JudgeName != "qwen-plus" || cfg.JudgeTimeout != 25*time.Second || cfg.JudgeKey != "" {
		t.Fatal("Qwen defaults invalid or planner key reused", err)
	}
	if err := cfg.ValidateJudge(); err == nil || !strings.Contains(err.Error(), "JUDGE_API_KEY") || strings.Contains(err.Error(), "planner-secret") {
		t.Fatal("missing Qwen key did not produce safe explicit error", err)
	}
	t.Setenv("DASHSCOPE_API_KEY", "qwen-environment-key")
	cfg, err = Load(path)
	if err != nil || cfg.JudgeKey != "" || cfg.ValidateJudge() == nil {
		t.Fatal("global DashScope key must not configure this project implicitly", err)
	}
	t.Setenv("JUDGE_API_KEY", "dedicated-qwen-key")
	t.Setenv("JUDGE_MODEL_NAME", "qwen-test")
	t.Setenv("JUDGE_TIMEOUT_SECONDS", "9")
	cfg, err = Load(path)
	if err != nil || cfg.JudgeKey != "dedicated-qwen-key" || cfg.ModelKey != "planner-secret" || cfg.JudgeName != "qwen-test" || cfg.JudgeTimeout != 9*time.Second {
		t.Fatal("independent judge overrides failed", err)
	}
	for _, endpoint := range []string{"file:///private", "https://user:secret@host/v1", "https://host/v1?api_key=secret", "https://host/v1#fragment"} {
		changed := cfg
		changed.JudgeURL = endpoint
		if changed.ValidateJudge() == nil {
			t.Fatal("unsafe judge endpoint accepted")
		}
	}
	t.Setenv("JUDGE_TIMEOUT_SECONDS", "0")
	if _, err := Load(path); err == nil {
		t.Fatal("invalid judge timeout accepted")
	}
	cfg.RetrievalJudge = false
	cfg.JudgeURL = ""
	cfg.JudgeKey = ""
	if cfg.ValidateJudge() != nil {
		t.Fatal("disabled evaluator still requires credentials")
	}
}

func TestQwenKeyLoadsFromProjectEnvWithoutGlobalFallback(t *testing.T) {
	t.Setenv("JUDGE_API_KEY", "")
	if err := os.Unsetenv("JUDGE_API_KEY"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DASHSCOPE_API_KEY", "unrelated-global-key")
	t.Setenv("MODEL_API_KEY", "planner-secret")
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("JUDGE_API_KEY=project-qwen-key\nDASHSCOPE_API_KEY=legacy-file-key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.JudgeKey != "project-qwen-key" || cfg.ValidateJudge() != nil {
		t.Fatal("project Qwen key was not loaded", err)
	}
	if err := os.WriteFile(path, []byte("JUDGE_API_KEY=\nDASHSCOPE_API_KEY=legacy-file-key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil || cfg.JudgeKey != "" || cfg.ValidateJudge() == nil {
		t.Fatal("empty project Qwen key must fail without borrowing another credential", err)
	}
}
