// Package project anchors command IO to the standalone application directory.
package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Enter uses an explicit root, a packaged executable's project, or the current
// SQL Agent module. A different Go module is a boundary, never a fallback root.
func Enter(explicit string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	root, err := resolve(explicit, cwd, executable)
	if err != nil {
		return err
	}
	return os.Chdir(root)
}

func resolve(explicit, cwd, executable string) (string, error) {
	if explicit != "" {
		if !filepath.IsAbs(explicit) {
			explicit = filepath.Join(cwd, explicit)
		}
		root := filepath.Clean(explicit)
		if isRoot(root) {
			return root, nil
		}
		return "", errors.New("-root must point to a SQL Agent project containing .sql-agent-root or go.mod with module sql-agent")
	}
	for _, start := range []string{filepath.Dir(executable), cwd} {
		for directory := filepath.Clean(start); ; directory = filepath.Dir(directory) {
			if isRoot(directory) {
				return directory, nil
			}
			if _, err := os.Stat(filepath.Join(directory, "go.mod")); err == nil {
				break
			}
			if parent := filepath.Dir(directory); parent == directory {
				break
			}
		}
	}
	return "", errors.New("SQL Agent project root not found; run from its own directory or pass -root <sql-agent-directory>")
}

func isRoot(directory string) bool {
	if marker, err := os.ReadFile(filepath.Join(directory, ".sql-agent-root")); err == nil && strings.TrimSpace(string(marker)) == "sql-agent" {
		return true
	}
	module, err := os.ReadFile(filepath.Join(directory, "go.mod"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(module), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "module" {
			return strings.Trim(fields[1], "\"") == "sql-agent"
		}
	}
	return false
}
