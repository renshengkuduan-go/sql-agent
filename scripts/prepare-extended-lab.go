//go:build ignore

// Creates an isolated, loopback-only MySQL instance with random local secrets.
// Real application .env and MySQL instance are never changed.
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/joho/godotenv"
)

const containerName = "sql-agent-extended-mysql-v2"
const labDir = "data/testlab-v2"

func randomSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("random secret unavailable")
	}
	return hex.EncodeToString(b)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if _, err := os.Stat(filepath.Join(labDir, ".env.lab")); err == nil {
		return errors.New("isolated lab already configured; refusing to replace credentials or data")
	}
	if err := os.MkdirAll(labDir, 0700); err != nil {
		return err
	}
	check := exec.Command("docker", "container", "inspect", "--format", "{{.Name}}", containerName)
	if check.Run() == nil {
		return errors.New("target test container already exists; inspect it before reuse")
	}
	rootPassword, readerPassword := randomSecret(), randomSecret()
	command := exec.Command("docker", "run", "-d", "--name", containerName, "--label", "sql-agent.lab=extended-v2", "--restart", "unless-stopped", "-p", "127.0.0.1:13316:3306", "--mount", "type=volume,source=sql-agent-extended-mysql-v2,target=/var/lib/mysql", "-e", "MYSQL_ROOT_PASSWORD", "-e", "MYSQL_ROOT_HOST", "mysql:8.4", "--mysqlx=OFF")
	command.Env = append(os.Environ(), "MYSQL_ROOT_PASSWORD="+rootPassword, "MYSQL_ROOT_HOST=%")
	if command.Run() != nil {
		return errors.New("cannot start isolated MySQL container; check Docker and port 13316")
	}
	cfg := mysql.NewConfig()
	cfg.Net = "tcp"
	cfg.Addr = "127.0.0.1:13316"
	cfg.User = "root"
	cfg.Passwd = rootPassword
	cfg.Timeout = time.Second
	cfg.ReadTimeout = 5 * time.Second
	cfg.WriteTimeout = 5 * time.Second
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return errors.New("isolated database connection unavailable")
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
	defer cancel()
	for {
		if db.PingContext(ctx) == nil {
			break
		}
		select {
		case <-ctx.Done():
			return errors.New("isolated MySQL startup timed out")
		case <-time.After(time.Second):
		}
	}
	if _, err = db.ExecContext(ctx, "CREATE USER 'go_agent_lab_reader'@'%' IDENTIFIED BY '"+readerPassword+"'"); err != nil {
		return errors.New("cannot create isolated reader account")
	}
	// seedlab verifies the reader identity before creating the new schemas.
	if _, err = db.ExecContext(ctx, "GRANT USAGE ON *.* TO 'go_agent_lab_reader'@'%'"); err != nil {
		return errors.New("cannot initialize isolated reader")
	}
	settings, err := godotenv.Read(".env")
	if err != nil {
		return errors.New("project configuration unavailable")
	}
	settings["MYSQL_HOST"], settings["MYSQL_PORT"] = "127.0.0.1", "13316"
	settings["MYSQL_USERNAME"], settings["MYSQL_PASSWORD"] = "go_agent_lab_reader", readerPassword
	settings["MYSQL_DATABASE"] = "sqlagent_lab_v2_procurement"
	settings["MYSQL_TLS"] = "false"
	settings["SQL_AGENT_ADDR"] = "127.0.0.1:8083"
	settings["SQL_AGENT_DATASOURCE_ID"] = "extended-isolated-v2"
	settings["SQL_AGENT_STATE_DIR"] = labDir + "/reviews"
	settings["SQL_AGENT_TRACE_DIR"] = labDir + "/traces"
	settings["SQL_AGENT_USERS_FILE"] = labDir + "/accounts/users.json"
	settings["SQL_AGENT_CATALOG"] = labDir + "/empty-catalog.json"
	settings["SQL_AGENT_KNOWLEDGE"] = labDir + "/knowledge.json"
	settings["SQL_AGENT_AUTH_FILE"] = "config/api_keys.local.json"
	// Keep metadata traces and vector objects separate from earlier experiments.
	settings["LANGSMITH_PROJECT"] = "sql-agent-extended-v2"
	settings["QDRANT_COLLECTION"] = "sql_agent_extended_v2"
	if err := os.MkdirAll(labDir+"/accounts", 0700); err != nil {
		return err
	}
	users, err := os.ReadFile("data/accounts/users.json")
	if err != nil {
		return errors.New("existing local test owner unavailable")
	}
	if err := os.WriteFile(labDir+"/accounts/users.json", users, 0600); err != nil {
		return err
	}
	if err := os.WriteFile(labDir+"/empty-catalog.json", []byte(`{"version":"synthetic-lab-v2-denied-default","tables":[{"name":"orders","description":"Default source denies all roles; use registered authorized catalogs","allowed_roles":[],"columns":[{"name":"id","type":"BIGINT"}]}]}`), 0600); err != nil {
		return err
	}
	if err := os.WriteFile(labDir+"/knowledge.json", []byte(`{"version":"synthetic-lab-v2","entries":[]}`), 0600); err != nil {
		return err
	}
	encoded, err := godotenv.Marshal(settings)
	if err != nil {
		return errors.New("cannot encode isolated configuration")
	}
	if err := os.WriteFile(labDir+"/.env.lab", []byte(encoded+"\n"), 0600); err != nil {
		return err
	}
	seed := exec.Command(labDir+"/seedlab.exe", "-apply", "-suite", "extended", "-env", labDir+"/.env.lab")
	seed.Env = append(os.Environ(), "SQL_LAB_ADMIN_USER=root", "SQL_LAB_ADMIN_PASSWORD="+rootPassword)
	seed.Stdout, seed.Stderr = os.Stdout, os.Stderr
	if seed.Run() != nil {
		return errors.New("isolated seed failed; container and data retained for inspection")
	}
	status := map[string]any{"container": containerName, "image": "mysql:8.4", "mysql_addr": "127.0.0.1:13316", "app_addr": "127.0.0.1:8083", "suite": "extended", "reader": "go_agent_lab_reader", "real_mysql_unchanged": true, "credentials": "random; private local configuration; never printed"}
	data, _ := json.MarshalIndent(status, "", "  ")
	if err := os.WriteFile(labDir+"/isolation.json", append(data, '\n'), 0600); err != nil {
		return err
	}
	fmt.Println("Isolated lab prepared; private configuration: data/testlab-v2/.env.lab")
	return nil
}
