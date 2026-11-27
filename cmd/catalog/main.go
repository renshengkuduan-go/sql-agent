package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"sql-agent/internal/config"
	"sql-agent/internal/project"
	"sql-agent/internal/sqlagent"
	"time"

	mysql "github.com/go-sql-driver/mysql"
)

func main() {
	out := flag.String("out", "config/catalog.json", "new catalog path; existing files are never overwritten")
	skills := flag.String("skills-out", "", "optional new directory for per-table SKILL.md exports")
	root := flag.String("root", "", "standalone SQL Agent project directory")
	flag.Parse()
	if err := project.Enter(*root); err != nil {
		log.Fatal(err)
	}
	if err := run(*out, *skills); err != nil {
		log.Fatal(err)
	}
}

func run(out, skills string) error {
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		return fmt.Errorf("output already exists or cannot be inspected; choose a new -out path")
	}
	if skills != "" {
		if _, err := os.Stat(skills); !os.IsNotExist(err) {
			return fmt.Errorf("skills output must be a new directory")
		}
	}
	cfg, err := config.Load(".env")
	if err != nil {
		return fmt.Errorf("load .env: %w", err)
	}
	connection := mysql.NewConfig()
	if err := cfg.MySQL.Validate(); err != nil {
		return err
	}
	connection.User, connection.Passwd = cfg.MySQL.Username, cfg.MySQL.Password
	connection.Net, connection.Addr = "tcp", net.JoinHostPort(cfg.MySQL.Host, cfg.MySQL.Port)
	connection.DBName, connection.TLSConfig = cfg.MySQL.Database, cfg.MySQL.TLS
	connection.Timeout, connection.ReadTimeout = 5*time.Second, 15*time.Second
	db, err := sql.Open("mysql", connection.FormatDSN())
	if err != nil {
		return fmt.Errorf("open business database (check MYSQL_* settings)")
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	catalog, err := sqlagent.DiscoverCatalog(ctx, db, cfg.MySQL.Database)
	if err != nil {
		return fmt.Errorf("read business schema failed (check connectivity and metadata permissions)")
	}
	data, _ := json.MarshalIndent(catalog, "", "  ")
	if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(append(data, '\n'))
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if skills != "" {
		for _, table := range catalog.Tables {
			directory := filepath.Join(skills, table.Name)
			if err := os.MkdirAll(directory, 0700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte(sqlagent.SkillMarkdown(table)), 0600); err != nil {
				return err
			}
		}
	}
	fmt.Printf("Exported %d tables to %s. All tables deny access until allowed_roles and business descriptions are reviewed.\n", len(catalog.Tables), out)
	return nil
}
