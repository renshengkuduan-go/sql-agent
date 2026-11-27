package project

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCommandsCannotFallBackToAnotherProject(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "sql-agent")
	write(t, filepath.Join(parent, "go.mod"), "module go-agent\n")
	write(t, filepath.Join(parent, ".env"), "MODEL_NAME=original-project\n")
	write(t, filepath.Join(root, "go.mod"), "module sql-agent\n")
	write(t, filepath.Join(root, ".env"), "MODEL_NAME=standalone\n")
	foreignBinary := filepath.Join(t.TempDir(), "server.exe")
	if _, err := resolve("", parent, foreignBinary); err == nil {
		t.Fatal("foreign project became the SQL Agent root")
	}
	if _, err := resolve(parent, parent, foreignBinary); err == nil {
		t.Fatal("explicit root accepted a different Go module")
	}
	for _, test := range []struct{ cwd, executable string }{
		{filepath.Join(root, "cmd", "server"), foreignBinary},
		{parent, filepath.Join(root, "bin", "server.exe")},
	} {
		actual, err := resolve("", test.cwd, test.executable)
		if err != nil || actual != root {
			t.Fatalf("standalone root lost: %s %v", actual, err)
		}
	}
	actual, err := resolve(root, parent, foreignBinary)
	if err != nil || actual != root {
		t.Fatal("explicit standalone root not supported")
	}
}

func TestPackagedBinaryAndNestedForeignModule(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".sql-agent-root"), "sql-agent\n")
	foreign := filepath.Join(root, "another-project")
	write(t, filepath.Join(foreign, "go.mod"), "module another-project\n")
	executable := filepath.Join(t.TempDir(), "server.exe")
	if _, err := resolve("", foreign, executable); err == nil {
		t.Fatal("root discovery crossed a foreign module")
	}
	actual, err := resolve("", foreign, filepath.Join(root, "bin", "server.exe"))
	if err != nil || actual != root {
		t.Fatal("packaged binary failed without Go sources")
	}
}
