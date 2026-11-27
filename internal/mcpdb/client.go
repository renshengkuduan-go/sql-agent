package mcpdb

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sql-agent/internal/config"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Client struct {
	session   *mcp.ClientSession
	closeOnce sync.Once
	closeErr  error
}

func Connect(ctx context.Context, cfg config.MySQLConfig, entry string) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	command, err := newMCPCommand(ctx, entry)
	if err != nil {
		return nil, err
	}
	command.Env = databaseEnvironment(os.Environ(), cfg)
	command.Stderr = os.Stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "standalone-sql-agent", Version: "1.0.0"}, nil)
	connectCtx, cancel := context.WithTimeout(ctx, mcpStartupTimeout)
	defer cancel()
	session, err := client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		return nil, errors.New("MySQL MCP initialization failed")
	}
	tools, err := session.ListTools(connectCtx, &mcp.ListToolsParams{})
	if err != nil {
		_ = session.Close()
		return nil, errors.New("MySQL MCP tool discovery failed")
	}
	for _, tool := range tools.Tools {
		if tool.Name == "mysql_query" {
			return &Client{session: session}, nil
		}
	}
	_ = session.Close()
	return nil, errors.New("MySQL MCP does not expose mysql_query")
}

func (c *Client) Execute(ctx context.Context, sql string) (string, error) {
	result, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: "mysql_query", Arguments: map[string]any{"sql": sql}})
	if err != nil {
		return "", errors.New("MySQL MCP query failed")
	}
	data, err := json.Marshal(result)
	if err != nil {
		return "", errors.New("MySQL MCP result cannot be encoded")
	}
	return string(data), nil
}

func (c *Client) Close() error {
	c.closeOnce.Do(func() { c.closeErr = c.session.Close() })
	return c.closeErr
}

// Model credentials and HTTP API credentials are not inherited by the database helper.
func databaseEnvironment(inherited []string, cfg config.MySQLConfig) []string {
	env := baseEnvironment(inherited)
	return append(env, "MYSQL_HOST="+cfg.Host, "MYSQL_PORT="+cfg.Port, "MYSQL_USER="+cfg.Username, "MYSQL_PASS="+cfg.Password, "MYSQL_DB="+cfg.Database, "MYSQL_SSL="+cfg.TLS)
}

func baseEnvironment(inherited []string) []string {
	allowed := map[string]bool{}
	for _, name := range strings.Fields("PATH HOME USERPROFILE APPDATA LOCALAPPDATA TEMP TMP SYSTEMROOT WINDIR COMSPEC PATHEXT NODE_EXTRA_CA_CERTS NPM_CONFIG_CACHE HTTPS_PROXY HTTP_PROXY NO_PROXY") {
		allowed[name] = true
	}
	var env []string
	for _, entry := range inherited {
		key, _, ok := strings.Cut(entry, "=")
		if ok && allowed[strings.ToUpper(key)] {
			env = append(env, entry)
		}
	}
	return env
}
