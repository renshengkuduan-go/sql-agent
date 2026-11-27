// Package datasource manages owned database connections and isolated query state.
package datasource

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sql-agent/internal/config"
	"sql-agent/internal/identity"
	"sql-agent/internal/service"
	"sql-agent/internal/sqlagent"
	"strings"
	"sync"
	"time"

	mysql "github.com/go-sql-driver/mysql"
)

var ErrNotFound = errors.New("connection not found")
var ErrInvalid = errors.New("invalid connection")

type Connection struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Owner      string `json:"owner"`
	Scope      string `json:"scope"`
	Host       string `json:"host"`
	Port       string `json:"port"`
	Username   string `json:"username"`
	Database   string `json:"database"`
	TLS        string `json:"tls"`
	Revision   string `json:"revision"`
	TableCount int    `json:"table_count"`
	CanManage  bool   `json:"can_manage"`
}

type Change struct {
	Name     string  `json:"name"`
	Scope    string  `json:"scope"`
	Host     string  `json:"host"`
	Port     string  `json:"port"`
	Username string  `json:"username"`
	Password *string `json:"password,omitempty"`
	Database string  `json:"database"`
	TLS      string  `json:"tls"`
}

type storedConnection struct {
	Connection
	Password string           `json:"password"`
	Catalog  sqlagent.Catalog `json:"catalog"`
	Deleted  bool             `json:"deleted,omitempty"`
}

type DiscoverFunc func(context.Context, config.MySQLConfig) (sqlagent.Catalog, error)
type ServiceFactory func(config.Config, sqlagent.Catalog, *service.Store) (*service.Service, func(), error)

type Manager struct {
	Config    config.Config
	Directory string
	// Discover can be replaced by an integration fixture without opening MySQL.
	Discover DiscoverFunc
	Open     ServiceFactory
	mu       sync.Mutex
	stores   map[string]*service.Store
}

type Handle struct {
	Connection Connection
	Catalog    sqlagent.Catalog
	Service    *service.Service
	Close      func()
}

// CatalogSource contains only discoverable metadata, never connection credentials.
type CatalogSource struct {
	ID       string
	Name     string
	Database string
	Catalog  sqlagent.Catalog
}

// Catalogs reads saved schemas without opening a runtime or touching a database.
func (m *Manager) Catalogs(p identity.Principal) ([]CatalogSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	items, err := m.read()
	if err != nil {
		return nil, err
	}
	out := []CatalogSource{}
	for _, item := range items {
		if !visible(item, p) {
			continue
		}
		catalog := item.Catalog
		for i := range catalog.Tables {
			catalog.Tables[i].AllowedRoles = []string{p.Role}
		}
		catalog = catalog.ForRole(p.Role)
		if len(catalog.Tables) > 0 {
			out = append(out, CatalogSource{ID: item.ID, Name: item.Name, Database: item.Database, Catalog: catalog})
		}
	}
	return out, nil
}

func (m *Manager) read() ([]storedConnection, error) {
	data, err := os.ReadFile(filepath.Join(m.Directory, "connections.json"))
	if os.IsNotExist(err) {
		return []storedConnection{}, nil
	}
	if err != nil {
		return nil, err
	}
	var items []storedConnection
	if len(data) > 16<<20 || json.Unmarshal(data, &items) != nil {
		return nil, errors.New("connection store unavailable")
	}
	return items, nil
}

func (m *Manager) write(items []storedConnection) error {
	if err := os.MkdirAll(m.Directory, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(m.Directory, ".connections-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	data, err := json.MarshalIndent(items, "", "  ")
	if err != nil || len(data) > 16<<20 {
		_ = f.Close()
		return errors.New("connection store capacity reached")
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(m.Directory, "connections.json"))
}

func manageable(c storedConnection, p identity.Principal) bool {
	if c.Deleted {
		return false
	}
	if c.Scope == "public" {
		return p.Role == "admin"
	}
	return c.Owner == p.Subject
}

func visible(c storedConnection, p identity.Principal) bool {
	return !c.Deleted && (c.Owner == p.Subject || c.Scope == "public")
}

func (m *Manager) List(p identity.Principal) ([]Connection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	items, err := m.read()
	if err != nil {
		return nil, err
	}
	out := []Connection{}
	for _, item := range items {
		if visible(item, p) {
			c := item.Connection
			c.CanManage = manageable(item, p)
			out = append(out, c)
		}
	}
	return out, nil
}

func (m *Manager) input(p identity.Principal, id string, input Change) (storedConnection, error) {
	var item storedConnection
	if id != "" {
		items, err := m.read()
		if err != nil {
			return item, err
		}
		found := false
		for _, candidate := range items {
			if candidate.ID == id && manageable(candidate, p) {
				item, found = candidate, true
				break
			}
		}
		if !found {
			return item, ErrNotFound
		}
	}
	if input.Scope == "" {
		input.Scope = "personal"
	}
	if input.Port == "" {
		input.Port = "3306"
	}
	if input.TLS == "" {
		input.TLS = "false"
	}
	if input.Scope != "personal" && input.Scope != "public" || input.Scope == "public" && p.Role != "admin" {
		return item, ErrInvalid
	}
	// A personal connection always stays with its creator when edited.
	if id == "" {
		item.Owner = p.Subject
	}
	item.Name, item.Scope = strings.TrimSpace(input.Name), input.Scope
	item.Host, item.Port, item.Username, item.Database, item.TLS = strings.TrimSpace(input.Host), input.Port, strings.TrimSpace(input.Username), strings.TrimSpace(input.Database), input.TLS
	if input.Password != nil {
		item.Password = *input.Password
	}
	if item.Name == "" || len(item.Name) > 160 || len(item.Host) > 253 || len(item.Username) > 128 || len(item.Database) > 128 || len(item.Password) > 1024 || strings.ContainsAny(item.Host, "/\\\x00\r\n") || item.mysql().Validate() != nil {
		return item, ErrInvalid
	}
	return item, nil
}

func (c storedConnection) mysql() config.MySQLConfig {
	return config.MySQLConfig{Host: c.Host, Port: c.Port, Username: c.Username, Password: c.Password, Database: c.Database, TLS: c.TLS}
}

func (m *Manager) Test(ctx context.Context, p identity.Principal, id string, input Change) (int, error) {
	m.mu.Lock()
	item, err := m.input(p, id, input)
	m.mu.Unlock()
	if err != nil {
		return 0, err
	}
	catalog, err := m.discover(ctx, item.mysql())
	return len(catalog.Tables), err
}

func (m *Manager) Save(ctx context.Context, p identity.Principal, id string, input Change) (Connection, error) {
	m.mu.Lock()
	item, err := m.input(p, id, input)
	m.mu.Unlock()
	if err != nil {
		return Connection{}, err
	}
	previousRevision := item.Revision
	catalog, err := m.discover(ctx, item.mysql())
	if err != nil {
		return Connection{}, err
	}
	// Roles apply to the selected connection only; ownership is checked before resolving it.
	for i := range catalog.Tables {
		catalog.Tables[i].AllowedRoles = []string{"connection"}
		for j := range catalog.Tables[i].Columns {
			catalog.Tables[i].Columns[j].AllowedRoles = nil
		}
	}
	if err := catalog.Validate(); err != nil {
		return Connection{}, err
	}
	encoded, err := json.Marshal(catalog)
	if err != nil || len(encoded) > 2<<20 {
		return Connection{}, ErrInvalid
	}
	item.Catalog, item.TableCount = catalog, len(catalog.Tables)
	token, err := identity.RandomToken()
	if err != nil {
		return Connection{}, err
	}
	item.Revision = token[:24]
	if id == "" {
		item.ID = "db_" + token[:24]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	items, err := m.read()
	if err != nil {
		return Connection{}, err
	}
	index, owned := -1, 0
	for i, candidate := range items {
		if candidate.Owner == p.Subject && !candidate.Deleted {
			owned++
		}
		if candidate.ID == id && manageable(candidate, p) && candidate.Revision == previousRevision {
			index = i
		}
	}
	if id != "" && index < 0 {
		return Connection{}, ErrNotFound
	}
	if id == "" {
		if owned >= 20 || len(items) >= 500 {
			return Connection{}, ErrInvalid
		}
		items = append(items, item)
	} else {
		items[index] = item
	}
	if err := m.write(items); err != nil {
		return Connection{}, err
	}
	item.CanManage = true
	return item.Connection, nil
}

func (m *Manager) Delete(p identity.Principal, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	items, err := m.read()
	if err != nil {
		return err
	}
	for i, item := range items {
		if item.ID == id && manageable(item, p) {
			items[i].Deleted = true
			return m.write(items)
		}
	}
	return ErrNotFound
}

var connectionID = regexp.MustCompile(`^db_[a-f0-9]{24}$`)

func (m *Manager) Resolve(p identity.Principal, id string) (Handle, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !connectionID.MatchString(id) {
		return Handle{}, ErrNotFound
	}
	items, err := m.read()
	if err != nil {
		return Handle{}, err
	}
	var item storedConnection
	found := false
	for _, candidate := range items {
		if candidate.ID == id && visible(candidate, p) {
			item, found = candidate, true
			break
		}
	}
	if !found {
		return Handle{}, ErrNotFound
	}
	cfg := m.Config
	dir := filepath.Join(m.Directory, id)
	cfg.MySQL, cfg.DataSource = item.mysql(), id+":"+item.Revision
	cfg.CatalogPath, cfg.KnowledgePath = filepath.Join(dir, item.Revision+"-catalog.json"), filepath.Join(dir, "knowledge.json")
	cfg.TraceDir = filepath.Join(dir, "traces")
	catalog := item.Catalog
	// Each request gets its own decoded catalog, so granting its role cannot affect other requests.
	for i := range catalog.Tables {
		catalog.Tables[i].AllowedRoles = []string{p.Role}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Handle{}, err
	}
	if _, err := os.Stat(cfg.CatalogPath); os.IsNotExist(err) {
		data, _ := json.Marshal(item.Catalog)
		if err := os.WriteFile(cfg.CatalogPath, data, 0600); err != nil {
			return Handle{}, err
		}
	}
	if _, err := os.Stat(cfg.KnowledgePath); os.IsNotExist(err) {
		if err := os.WriteFile(cfg.KnowledgePath, []byte(`{"version":"1","entries":[]}`), 0600); err != nil {
			return Handle{}, err
		}
	}
	if m.stores == nil {
		m.stores = map[string]*service.Store{}
	}
	store := m.stores[id]
	if store == nil {
		store, err = service.NewStore(filepath.Join(dir, "reviews"))
		if err != nil {
			return Handle{}, err
		}
		m.stores[id] = store
	}
	svc := &service.Service{Store: store, Engine: func(context.Context) (sqlagent.Engine, error) {
		return sqlagent.Engine{}, errors.New("connection runtime unavailable")
	}}
	close := func() {}
	if m.Open != nil {
		svc, close, err = m.Open(cfg, catalog, store)
		if err != nil {
			return Handle{}, err
		}
	}
	return Handle{Connection: item.Connection, Catalog: catalog, Service: svc, Close: close}, nil
}

func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var err error
	for _, store := range m.stores {
		err = errors.Join(err, store.Close())
	}
	m.stores = nil
	return err
}

func (m *Manager) discover(ctx context.Context, cfg config.MySQLConfig) (sqlagent.Catalog, error) {
	if m.Discover != nil {
		return m.Discover(ctx, cfg)
	}
	connection := mysql.NewConfig()
	connection.User, connection.Passwd = cfg.Username, cfg.Password
	connection.Net, connection.Addr = "tcp", net.JoinHostPort(cfg.Host, cfg.Port)
	connection.DBName, connection.TLSConfig = cfg.Database, cfg.TLS
	connection.Timeout, connection.ReadTimeout = 5*time.Second, 15*time.Second
	db, err := sql.Open("mysql", connection.FormatDSN())
	if err != nil {
		return sqlagent.Catalog{}, errors.New("database unavailable")
	}
	defer db.Close()
	probe, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	catalog, err := sqlagent.DiscoverCatalog(probe, db, cfg.Database)
	if err != nil {
		return sqlagent.Catalog{}, errors.New("database connection or schema discovery failed")
	}
	return catalog, nil
}
