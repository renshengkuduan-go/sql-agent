package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/telemetry"
)

type exampleFile struct {
	Owner    string             `json:"owner"`
	Role     string             `json:"role"`
	Scope    string             `json:"scope"`
	Examples []sqlagent.Example `json:"examples"`
}

func (s *Store) examplePath(p identity.Principal, scope string) string {
	data, _ := json.Marshal([]string{p.Subject, p.Role, scope})
	hash := sha256.Sum256(data)
	return filepath.Join(s.directory, "examples", hex.EncodeToString(hash[:])+".json")
}

func (s *Store) readExamples(p identity.Principal, scope string) (exampleFile, error) {
	file := exampleFile{Owner: p.Subject, Role: p.Role, Scope: scope}
	data, err := os.ReadFile(s.examplePath(p, scope))
	if os.IsNotExist(err) {
		return file, nil
	}
	if err != nil {
		return file, err
	}
	if len(data) > 2<<20 || sqlagent.DecodeJSON(string(data), &file) != nil || file.Owner != p.Subject || file.Role != p.Role || file.Scope != scope || len(file.Examples) > 200 {
		return exampleFile{}, errors.New("invalid example memory")
	}
	return file, nil
}

func (s *Store) SearchExamples(p identity.Principal, scope, query string, limit int) ([]sqlagent.Example, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil, errors.New("state store is closed")
	}
	file, err := s.readExamples(p, scope)
	if err != nil {
		return nil, err
	}
	return sqlagent.RankExamples(query, file.Examples, limit), nil
}

func (s *Store) ExampleCandidates(p identity.Principal, scope string) ([]sqlagent.Example, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil, errors.New("state store is closed")
	}
	file, err := s.readExamples(p, scope)
	return file.Examples, err
}

// Feedback is explicit business-correctness feedback after a successful execution.
// The atomic examples file is the source of truth, so a retry is idempotent.
func (s *Service) Feedback(ctx context.Context, p identity.Principal, id string, correct bool) (err error) {
	ctx, span := telemetry.Start(ctx, "feedback.confirmed_example", "tool", map[string]any{"query_id": id, "correct": correct})
	defer func() { span.End(map[string]any{"saved": err == nil}, err) }()
	engine, err := s.Engine(ctx)
	if err != nil {
		return errors.New("SQL configuration unavailable")
	}
	scope := engine.ContextScope(p.Role)
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	if s.Store.lock == nil {
		return errors.New("state store is closed")
	}
	record, err := s.Store.read(id)
	if err != nil {
		return err
	}
	if record.Owner != p.Subject || record.Trace.Role != p.Role {
		return ErrNotFound
	}
	if record.Status != "executed" || record.Trace.Status != "executed" {
		return ErrConflict
	}
	// Examples survive model changes, but cannot cross data/authorization boundaries.
	if record.Trace.CatalogHash != engine.Catalog.Fingerprint() || record.Trace.ContextScope != scope {
		return ErrConflict
	}
	if correct {
		if err := record.Trace.Plan.Validate(engine.Catalog.ForRole(p.Role)); err != nil {
			return ErrConflict
		}
		if _, err := sqlagent.GuardSQL(record.Trace.SQL, engine.Catalog.ForRole(p.Role), record.Trace.Plan, record.Trace.MaxRows); err != nil {
			return ErrConflict
		}
	}
	file, err := s.Store.readExamples(p, scope)
	if err != nil {
		return err
	}
	var examples []sqlagent.Example
	for _, example := range file.Examples {
		if example.QueryID != id {
			examples = append(examples, example)
		}
	}
	if correct {
		if len(record.Trace.Question) > 8000 || len(record.Trace.SQL) > 8000 {
			return errors.New("query is too large for example memory")
		}
		example := sqlagent.Example{QueryID: id, Question: record.Trace.Question, SQL: record.Trace.SQL, Tables: record.Trace.Plan.Tables}
		encoded, _ := json.Marshal(example)
		if len(encoded) > 12000 {
			return errors.New("query is too large for example memory")
		}
		examples = append([]sqlagent.Example{example}, examples...)
		if len(examples) > 200 {
			examples = examples[:200]
		}
	}
	file.Examples = examples
	data, err := json.Marshal(file)
	if err != nil || len(data) > 2<<20 {
		return errors.New("example memory capacity exceeded")
	}
	path := s.Store.examplePath(p, scope)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".examples-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, writeErr := temp.Write(data)
	syncErr := temp.Sync()
	closeErr := temp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	// Negative feedback also prevents direct reuse of this executed result,
	// including aliases saved concurrently by a different answer request.
	record.ResultMemoryRejected = !correct
	return s.Store.write(record, false)
}
