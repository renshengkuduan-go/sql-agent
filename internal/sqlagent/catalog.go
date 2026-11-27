// Package sqlagent implements the independently testable SQL planning and execution boundary.
package sqlagent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Catalog is both the schema knowledge supplied to the model and the server-side
// allowlist. Empty table roles deny access; empty column roles inherit table roles.
type Catalog struct {
	Version string   `json:"version"`
	Rules   []string `json:"rules,omitempty"`
	Tables  []Table  `json:"tables"`
}

type Table struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Aliases      []string `json:"aliases,omitempty"`
	AllowedRoles []string `json:"allowed_roles"`
	Columns      []Column `json:"columns"`
}

type Column struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Description  string   `json:"description,omitempty"`
	AllowedRoles []string `json:"allowed_roles,omitempty"`
}

func LoadCatalog(path string) (Catalog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Catalog{}, fmt.Errorf("read SQL catalog: %w", err)
	}
	if len(data) > 2<<20 {
		return Catalog{}, errors.New("SQL catalog exceeds 2 MiB")
	}
	var catalog Catalog
	if err := DecodeJSON(string(data), &catalog); err != nil {
		return Catalog{}, fmt.Errorf("decode SQL catalog: %w", err)
	}
	return catalog, catalog.Validate()
}

func (c Catalog) Validate() error {
	if strings.TrimSpace(c.Version) == "" || len(c.Tables) == 0 {
		return errors.New("catalog requires a version and at least one table")
	}
	names := make(map[string]bool)
	for _, table := range c.Tables {
		key := strings.ToLower(table.Name)
		if !identifier.MatchString(table.Name) || names[key] || len(table.Columns) == 0 {
			return fmt.Errorf("invalid, duplicate or empty catalog table %q", table.Name)
		}
		names[key] = true
		columns := make(map[string]bool)
		for _, column := range table.Columns {
			key := strings.ToLower(column.Name)
			if !identifier.MatchString(column.Name) || columns[key] {
				return fmt.Errorf("invalid or duplicate catalog column %q.%q", table.Name, column.Name)
			}
			columns[key] = true
		}
	}
	return nil
}

func (c Catalog) ForRole(role string) Catalog {
	filtered := Catalog{Version: c.Version, Rules: c.Rules}
	if role == "" {
		return filtered
	}
	for _, table := range c.Tables {
		if !contains(table.AllowedRoles, role) {
			continue
		}
		copy := table
		copy.Columns = nil
		for _, column := range table.Columns {
			if len(column.AllowedRoles) == 0 || contains(column.AllowedRoles, role) {
				copy.Columns = append(copy.Columns, column)
			}
		}
		if len(copy.Columns) > 0 {
			filtered.Tables = append(filtered.Tables, copy)
		}
	}
	return filtered
}

func (c Catalog) Fingerprint() string {
	data, _ := json.Marshal(c)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (c Catalog) FindTable(name string) (Table, bool) {
	for _, table := range c.Tables {
		if strings.EqualFold(table.Name, name) {
			return table, true
		}
	}
	return Table{}, false
}

func (t Table) HasColumn(name string) bool {
	for _, column := range t.Columns {
		if strings.EqualFold(column.Name, name) {
			return true
		}
	}
	return false
}

func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

// DecodeJSON accepts a single JSON value, optionally in a Markdown code fence.
// Unknown fields and trailing values are rejected to catch model contract drift.
func DecodeJSON(text string, target any) error {
	text = stripFence(text)
	decoder := json.NewDecoder(bytes.NewBufferString(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("expected exactly one JSON value")
	}
	return nil
}

func stripFence(text string) string {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") && strings.HasSuffix(text, "```") {
		if newline := strings.IndexByte(text, '\n'); newline >= 0 {
			return strings.TrimSpace(text[newline+1 : len(text)-3])
		}
	}
	return text
}
