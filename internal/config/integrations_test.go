package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOptionalIntegrationsRequireExplicitDedicatedKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "integrations.env")
	for _, key := range []string{"LANGSMITH_TRACING", "SQL_AGENT_HYBRID_RETRIEVAL", "EMBEDDING_API_KEY", "LANGSMITH_API_KEY"} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
	if err := os.WriteFile(path, []byte("MODEL_API_KEY=planner-secret\nJUDGE_API_KEY=judge-secret\nDASHSCOPE_API_KEY=global-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.Hybrid.Enabled || cfg.LangSmith.Enabled || cfg.Hybrid.EmbeddingKey != "" || cfg.LangSmith.Key != "" {
		t.Fatal("integrations unexpectedly enabled or reused credentials", err)
	}
	t.Setenv("SQL_AGENT_HYBRID_RETRIEVAL", "true")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "EMBEDDING_API_KEY") {
		t.Fatal("missing embedding key accepted", err)
	}
	t.Setenv("EMBEDDING_API_KEY", "dedicated-embedding")
	cfg, err = Load(path)
	if err != nil || cfg.Hybrid.EmbeddingKey != "dedicated-embedding" {
		t.Fatal("explicit embedding key ignored", err)
	}
	t.Setenv("LANGSMITH_TRACING", "true")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "LANGSMITH_API_KEY") {
		t.Fatal("missing tracing key accepted", err)
	}
	t.Setenv("LANGSMITH_API_KEY", "dedicated-tracing")
	cfg, err = Load(path)
	if err != nil || cfg.LangSmith.Key != "dedicated-tracing" {
		t.Fatal("explicit tracing key ignored", err)
	}
	t.Setenv("EMBEDDING_BASE_URL", "https://user:secret@host/v1")
	if _, err := Load(path); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("unsafe embedding endpoint exposed", err)
	}
}
