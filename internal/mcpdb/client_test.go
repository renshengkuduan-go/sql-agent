package mcpdb

import (
	"os"
	"path/filepath"
	"sql-agent/internal/config"
	"strings"
	"testing"
)

func TestDatabaseHelperDoesNotInheritModelSecrets(t *testing.T) {
	env := databaseEnvironment([]string{"PATH=bin", "MODEL_API_KEY=model-secret", "DASHSCOPE_API_KEY=global-secret", "API_TOKEN=api-secret", "MYSQL_PASS=old"}, config.MySQLConfig{Host: "localhost", Password: "db-secret", Port: "3306"})
	joined := strings.Join(env, "\n")
	for _, secret := range []string{"model-secret", "global-secret", "api-secret", "MYSQL_PASS=old"} {
		if strings.Contains(joined, secret) {
			t.Fatal("unrelated secret inherited by database helper")
		}
	}
	if !strings.Contains(joined, "MYSQL_PASS=db-secret") || !strings.Contains(joined, "PATH=bin") {
		t.Fatal("database process environment is incomplete")
	}
}

func TestPinnedPackageEntry(t *testing.T) {
	cache := t.TempDir()
	directory := filepath.Join(cache, "_npx", "test", "node_modules", "mcp-server-mysql")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(directory, "package.json")
	_ = os.WriteFile(manifest, []byte(`{"name":"mcp-server-mysql","version":"0.0.1"}`), 0600)
	_ = os.WriteFile(filepath.Join(directory, "index.js"), []byte("// fixture"), 0600)
	if entry, err := findMCPEntry(cache); err != nil || entry != "" {
		t.Fatal("unapproved package version accepted")
	}
	_ = os.WriteFile(manifest, []byte(`{"name":"mcp-server-mysql","version":"1.0.42"}`), 0600)
	if entry, err := findMCPEntry(cache); err != nil || entry == "" {
		t.Fatal("pinned package was not found")
	}
}
