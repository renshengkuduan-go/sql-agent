package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sql-agent/internal/config"
	"sql-agent/internal/datasource"
	"sql-agent/internal/identity"
	"sql-agent/internal/project"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/testlab"
	"strings"
	"time"

	mysql "github.com/go-sql-driver/mysql"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	apply := flag.Bool("apply", false, "create and populate NEW lab databases; existing names cause an abort")
	suite := flag.String("suite", "base", "dataset suite: base or extended")
	envPath := flag.String("env", ".env", "project environment file")
	verify := flag.Bool("verify", false, "verify existing lab databases without changing them")
	owner := flag.String("owner", "admin", "register personal connections for this enabled administrator; empty skips registration")
	root := flag.String("root", "", "project root")
	out := flag.String("out", "", "private reports and exported catalogs; defaults depend on suite")
	flag.Parse()
	if *suite != "base" && *suite != "extended" {
		return errors.New("-suite must be base or extended")
	}
	if *out == "" {
		*out = "data/testlab"
		if *suite == "extended" {
			*out = "data/testlab-v2"
		}
	}
	if *apply && *verify {
		return errors.New("-apply and -verify cannot be combined")
	}
	if err := project.Enter(*root); err != nil {
		return err
	}
	cfg, err := config.Load(*envPath)
	if err != nil {
		return err
	}
	if err := cfg.MySQL.Validate(); err != nil {
		return err
	}
	connection := mysql.NewConfig()
	connection.Net, connection.Addr = "tcp", net.JoinHostPort(cfg.MySQL.Host, cfg.MySQL.Port)
	connection.User, connection.Passwd, connection.TLSConfig = cfg.MySQL.Username, cfg.MySQL.Password, cfg.MySQL.TLS
	connection.Timeout, connection.ReadTimeout, connection.WriteTimeout = 5*time.Second, 30*time.Second, 30*time.Second
	connection.Params = map[string]string{"charset": "utf8mb4"}
	readerConnection := *connection
	readerDB, err := sql.Open("mysql", readerConnection.FormatDSN())
	if err != nil {
		return errors.New("cannot inspect application reader identity")
	}
	var readerAccount string
	if err := readerDB.QueryRowContext(context.Background(), "SELECT CURRENT_USER()").Scan(&readerAccount); err != nil {
		readerDB.Close()
		return safeDBError("inspect application reader identity", err)
	}
	readerDB.Close()
	adminUser := strings.TrimSpace(os.Getenv("SQL_LAB_ADMIN_USER"))
	if adminUser != "" {
		connection.User, connection.Passwd = adminUser, os.Getenv("SQL_LAB_ADMIN_PASSWORD")
	}
	db, err := sql.Open("mysql", connection.FormatDSN())
	if err != nil {
		return errors.New("cannot open configured MySQL instance")
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var version, account string
	if err := db.QueryRowContext(ctx, "SELECT VERSION(), CURRENT_USER()").Scan(&version, &account); err != nil {
		return safeDBError("connect to configured MySQL", err)
	}
	fmt.Printf("Target: %s; account: %s; MySQL: %s\n", connection.Addr, account, version)
	labs := testlab.Labs()
	if *suite == "extended" {
		labs = testlab.ExtendedLabs()
	}
	for _, lab := range labs {
		var exists int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?", lab.Database).Scan(&exists); err != nil {
			return safeDBError("inspect lab namespace", err)
		}
		fmt.Printf("%s (%s): existing=%t\n", lab.Database, lab.Title, exists > 0)
		if *apply && exists > 0 {
			return fmt.Errorf("refusing to modify existing database %s; use -verify for read-only validation", lab.Database)
		}
		if *verify && exists == 0 {
			return fmt.Errorf("lab database %s does not exist", lab.Database)
		}
	}
	if !*apply && !*verify {
		fmt.Println("Inspection only. Use -apply to create the new databases, or -verify to recheck them.")
		return nil
	}
	var principal identity.Principal
	if *apply && *owner != "" {
		users, err := (&identity.UserStore{Path: cfg.UsersFile}).Read()
		if err != nil {
			return errors.New("cannot inspect connection owner")
		}
		for _, user := range users {
			if user.Username == *owner && user.Enabled && user.Role == "admin" {
				principal = user.Principal()
				break
			}
		}
		if principal.Subject == "" {
			return errors.New("connection owner must be an existing enabled administrator")
		}
	}
	if err := os.MkdirAll(*out, 0700); err != nil {
		return err
	}
	manager := &datasource.Manager{Config: cfg, Directory: filepath.Join(filepath.Dir(cfg.UsersFile), "connections")}
	defer manager.Close()
	results := []testlab.Result{}
	for _, lab := range labs {
		if *apply {
			if _, err := db.ExecContext(ctx, "CREATE DATABASE `"+lab.Database+"` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci"); err != nil {
				return safeDBError("create "+lab.Database, err)
			}
		}
		labConfig := *connection
		labConfig.DBName = lab.Database
		business, err := sql.Open("mysql", labConfig.FormatDSN())
		if err != nil {
			return errors.New("cannot open lab database")
		}
		var result testlab.Result
		if *apply {
			result, err = testlab.Create(ctx, business, lab, *out)
		} else {
			result, err = testlab.Verify(ctx, business, lab, *out)
		}
		_ = business.Close()
		if err != nil {
			return safeDBError("populate/verify "+lab.Database+" (created data retained for inspection)", err)
		}
		if *apply && adminUser != "" {
			parts := strings.Split(readerAccount, "@")
			if len(parts) != 2 || !regexp.MustCompile(`^[A-Za-z0-9_.$-]+$`).MatchString(parts[0]) || !regexp.MustCompile(`^[A-Za-z0-9_.:%-]+$`).MatchString(parts[1]) {
				return errors.New("reader identity cannot be safely granted automatically")
			}
			statement := "GRANT SELECT, SHOW VIEW ON `" + lab.Database + "`.* TO '" + parts[0] + "'@'" + parts[1] + "'"
			if _, err := db.ExecContext(ctx, statement); err != nil {
				return safeDBError("grant read-only access to new lab", err)
			}
		}
		if *apply && principal.Subject != "" {
			// Discover using the actual app reader after its grants are applied,
			// and retain the reviewed business rules in the registered connection.
			manager.Discover = func(discoverCtx context.Context, dbConfig config.MySQLConfig) (sqlagent.Catalog, error) {
				readConfig := readerConnection
				readConfig.DBName = dbConfig.Database
				readDB, err := sql.Open("mysql", readConfig.FormatDSN())
				if err != nil {
					return sqlagent.Catalog{}, err
				}
				defer readDB.Close()
				catalog, err := sqlagent.DiscoverCatalog(discoverCtx, readDB, dbConfig.Database)
				catalog.Rules = lab.Rules
				return catalog, err
			}
			password := cfg.MySQL.Password
			item, err := manager.Save(ctx, principal, "", datasource.Change{Name: "测试 · " + lab.Title, Scope: "personal", Host: cfg.MySQL.Host, Port: cfg.MySQL.Port, Username: cfg.MySQL.Username, Password: &password, Database: lab.Database, TLS: cfg.MySQL.TLS})
			if err != nil {
				return fmt.Errorf("%s created and verified, but connection registration failed", lab.Database)
			}
			result.ConnectionID = item.ID
		}
		results = append(results, result)
		if err := writeReport(filepath.Join(*out, "manifest.json"), results); err != nil {
			return err
		}
		fmt.Printf("Verified %s: %d base tables, %d views, %d rows, %d result oracles, %d integrity checks\n", lab.Database, len(result.Rows), result.Views, result.TotalRows, len(result.Oracles), len(result.Checks))
	}
	if *apply && principal.Subject != "" {
		fmt.Printf("Personal connections registered for %s.\n", *owner)
	}
	fmt.Printf("Report: %s\n", filepath.Join(*out, "manifest.json"))
	return nil
}

func writeReport(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0600)
}

func safeDBError(stage string, err error) error {
	var failure *mysql.MySQLError
	if errors.As(err, &failure) {
		return fmt.Errorf("%s: MySQL error %d (check database privileges and schema compatibility)", stage, failure.Number)
	}
	return fmt.Errorf("%s: %w", stage, err)
}
