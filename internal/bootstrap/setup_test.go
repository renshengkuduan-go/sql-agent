package bootstrap

import (
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"strings"
	"testing"
)

func TestSetupUsesOnlyStandaloneTemplate(t *testing.T) {
	parent := t.TempDir()
	if err := os.WriteFile(filepath.Join(parent, ".env"), []byte("QWEN_KEY=parent-secret\nAUTH_MYSQL_PASSWORD=parent-auth\n"), 0600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "sql-agent")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	if err := os.WriteFile(".env.example", []byte("MODEL_NAME=standalone-model\nMODEL_API_KEY=\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Setup(Options{Subject: "admin", Role: "admin", TokenPath: "data/token.txt"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(".env")
	if err != nil || !strings.Contains(string(data), "standalone-model") || strings.Contains(string(data), "parent-") {
		t.Fatal("parent configuration reached standalone setup")
	}
}

func TestSetupCreatesUsablePrivateCredentialsWithoutOverwritingEnv(t *testing.T) {
	directory := t.TempDir()
	t.Chdir(directory)
	if err := os.WriteFile(".env.example", []byte("MODEL_NAME=test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	options := Options{Subject: "local-admin", Role: "admin", TokenPath: filepath.Join("data", "token.txt")}
	if err := Setup(options); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(options.TokenPath)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := identity.Read("config/api_keys.local.json")
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := keys.Authenticate(strings.TrimSpace(string(data))); !ok || p.Role != "admin" {
		t.Fatal("generated API key cannot authenticate")
	}
	if err := os.WriteFile(".env", []byte("MODEL_NAME=edited\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Setup(options); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(".env")
	if string(data) != "MODEL_NAME=edited\n" {
		t.Fatal("existing local settings were overwritten")
	}
}
