package mcpdb

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const mysqlMCPVersion = "1.0.42"
const mcpStartupTimeout = 60 * time.Second

//go:embed precision.mjs
var precisionBootstrap string

// Launch Node directly after resolving the pinned npm package. In particular,
// a long-running npx.cmd -> npm -> node tree cannot be reliably closed by the
// MCP SDK's single-process transport on Windows. Owning the actual Node process
// lets the SDK close/terminate only this helper without killing other processes.
func newMCPCommand(ctx context.Context, explicitEntry string) (*exec.Cmd, error) {
	if explicitEntry != "" {
		entry, err := filepath.Abs(explicitEntry)
		if err != nil {
			return nil, errors.New("invalid MCP_ENTRY")
		}
		if info, err := os.Stat(entry); err != nil || info.IsDir() {
			return nil, errors.New("MCP_ENTRY must be an existing JavaScript entry point")
		}
		node, err := exec.LookPath("node")
		if err != nil {
			return nil, errors.New("Node.js executable was not found")
		}
		return exec.Command(node, entry), nil
	}
	npm, npx := "npm", "npx"
	if runtime.GOOS == "windows" {
		npm, npx = "npm.cmd", "npx.cmd"
	}
	resolveCtx, cancel := context.WithTimeout(ctx, mcpStartupTimeout)
	defer cancel()
	resolve := exec.CommandContext(resolveCtx, npm, "config", "get", "cache")
	resolve.Env = baseEnvironment(os.Environ())
	output, err := resolve.Output()
	if err != nil {
		return nil, errors.New("cannot resolve npm cache; check Node.js and npm installation")
	}
	cache := strings.TrimSpace(string(output))
	if !filepath.IsAbs(cache) {
		return nil, errors.New("npm returned an invalid cache path")
	}
	entry, err := findMCPEntry(cache)
	if err != nil {
		return nil, err
	}
	if entry == "" {
		// Install/cache the pinned package using a short-lived command; do not
		// run the persistent database server behind the npm launcher.
		warm := exec.CommandContext(resolveCtx, npx, "-y", "--package=mcp-server-mysql@"+mysqlMCPVersion, "--", "node", "--version")
		warm.Env = baseEnvironment(os.Environ())
		warm.Stderr = os.Stderr
		if err := warm.Run(); err != nil {
			return nil, errors.New("cannot prepare pinned MySQL MCP package")
		}
		entry, err = findMCPEntry(cache)
		if err != nil || entry == "" {
			return nil, errors.New("pinned MySQL MCP package was not found in npm cache")
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return nil, errors.New("Node.js executable was not found")
	}
	return exec.Command(node, "--import", "data:text/javascript;base64,"+base64.StdEncoding.EncodeToString([]byte(precisionBootstrap)), entry), nil
}

func findMCPEntry(cache string) (string, error) {
	paths, err := filepath.Glob(filepath.Join(cache, "_npx", "*", "node_modules", "mcp-server-mysql", "package.json"))
	if err != nil {
		return "", err
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var manifest struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		if json.Unmarshal(data, &manifest) != nil || manifest.Name != "mcp-server-mysql" || manifest.Version != mysqlMCPVersion {
			continue
		}
		entry := filepath.Join(filepath.Dir(path), "index.js")
		if info, err := os.Stat(entry); err == nil && !info.IsDir() {
			return entry, nil
		}
	}
	return "", nil
}
