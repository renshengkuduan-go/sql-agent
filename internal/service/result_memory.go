package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sql-agent/internal/identity"
	"sql-agent/internal/llm"
	"sql-agent/internal/sqlagent"
	"strings"
	"time"
)

const ResultMemoryTTL = 10 * time.Minute
const maxResultMemoryBytes = 4 << 20

// ResultMemory is a successful answer snapshot, separate from SQL examples and
// conversation windows. Reading a snapshot never extends its freshness window.
type ResultMemory struct {
	Owner     string             `json:"owner"`
	Role      string             `json:"role"`
	Scope     string             `json:"scope"`
	Key       string             `json:"key"`
	Question  string             `json:"question"`
	SourceID  string             `json:"source_id"`
	QueryID   string             `json:"query_id"`
	Data      json.RawMessage    `json:"data"`
	Answer    string             `json:"answer"`
	Analysis  *sqlagent.Analysis `json:"analysis,omitempty"`
	SavedAt   time.Time          `json:"saved_at"`
	ExpiresAt time.Time          `json:"expires_at"`
}

func memoryHash(value any) string {
	data, _ := json.Marshal(value)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// Exact text and business context are deliberate: semantic similarity alone
// cannot establish equality of filters, metric definitions or time ranges.
func ResultMemoryKey(question string, history []llm.Message) string {
	if len(history) == 0 {
		history = nil
	}
	return memoryHash([]any{strings.TrimSpace(question), history})
}

func (s *Store) resultMemoryDirectory(p identity.Principal) string {
	return filepath.Join(s.directory, "result-memory", memoryHash([]string{p.Subject, p.Role}))
}

func (s *Store) resultMemoryPath(p identity.Principal, scope, key string) string {
	return filepath.Join(s.resultMemoryDirectory(p), memoryHash([]string{scope, key})+".json")
}

func (s *Store) ReadResultMemory(p identity.Principal, scope, key string, now time.Time) (ResultMemory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return ResultMemory{}, errors.New("state store is closed")
	}
	file, err := os.Open(s.resultMemoryPath(p, scope, key))
	if os.IsNotExist(err) {
		return ResultMemory{}, ErrNotFound
	}
	if err != nil {
		return ResultMemory{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxResultMemoryBytes+1))
	var memory ResultMemory
	if err != nil || len(data) > maxResultMemoryBytes || json.Unmarshal(data, &memory) != nil ||
		memory.Owner != p.Subject || memory.Role != p.Role || memory.Scope != scope || memory.Key != key ||
		!validID(memory.QueryID) || memory.SourceID == "" || len(memory.Data) == 0 || !json.Valid(memory.Data) ||
		memory.SavedAt.IsZero() || !memory.ExpiresAt.After(memory.SavedAt) || memory.ExpiresAt.Sub(memory.SavedAt) > ResultMemoryTTL {
		return ResultMemory{}, errInvalidState
	}
	if now.Before(memory.SavedAt) || !now.Before(memory.ExpiresAt) {
		return ResultMemory{}, ErrExpired
	}
	return memory, nil
}

func (s *Store) SaveResultMemory(p identity.Principal, scope, key string, memory ResultMemory) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return errors.New("state store is closed")
	}
	if p.Subject == "" || p.Role == "" || scope == "" || key == "" || !validID(memory.QueryID) ||
		memory.SourceID == "" || !json.Valid(memory.Data) || memory.SavedAt.IsZero() ||
		!memory.ExpiresAt.After(memory.SavedAt) || memory.ExpiresAt.Sub(memory.SavedAt) > ResultMemoryTTL {
		return errInvalidState
	}
	memory.Owner, memory.Role, memory.Scope, memory.Key = p.Subject, p.Role, scope, key
	data, err := json.Marshal(memory)
	if err != nil || len(data) > maxResultMemoryBytes {
		return errors.New("result memory capacity exceeded")
	}
	path := s.resultMemoryPath(p, scope, key)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".result-*")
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
	// Bound retained snapshots, including old scopes and expired entries.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	type retained struct {
		path     string
		modified time.Time
	}
	var files []retained
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			files = append(files, retained{filepath.Join(filepath.Dir(path), entry.Name()), info.ModTime()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].modified.After(files[j].modified) })
	for i := 200; i < len(files); i++ {
		if err := os.Remove(files[i].path); err != nil {
			return err
		}
	}
	return nil
}

// ForgetResultMemory removes every context alias of a refreshed snapshot.
func (s *Store) ForgetResultMemory(p identity.Principal, scope, queryID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return errors.New("state store is closed")
	}
	paths, err := filepath.Glob(filepath.Join(s.resultMemoryDirectory(p), "*.json"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		var memory ResultMemory
		err = json.NewDecoder(io.LimitReader(file, maxResultMemoryBytes)).Decode(&memory)
		file.Close()
		if err == nil && memory.Owner == p.Subject && memory.Role == p.Role && memory.Scope == scope && memory.QueryID == queryID {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// ResultMemoryScope uses metadata only in production, never an LLM or DB call.
func (s *Service) ResultMemoryScope(ctx context.Context, p identity.Principal) (string, error) {
	engine, err := s.metadataEngine(ctx)
	if err != nil {
		return "", err
	}
	location := engine.Location
	if location == nil {
		location = time.UTC
	}
	return memoryHash([]any{"answer-memory-v1", sqlagent.PromptVersion, engine.ContextScope(p.Role), engine.MaxRows,
		engine.QueryTimeout, location.String(), s.now().In(location).Format("2006-01-02")}), nil
}

// ReplayResult keeps the current conversation's ownership and context while
// referencing the original executed query. It never creates execution approval.
func (s *Service) ReplayResult(ctx context.Context, p identity.Principal, sessionID, question, queryID string, history []llm.Message) (Record, error) {
	engine, err := s.metadataEngine(ctx)
	if err != nil {
		return Record{}, err
	}
	record, err := s.Get(p, queryID)
	if err != nil {
		return Record{}, err
	}
	if record.ResultMemoryRejected || record.Status != "executed" || record.Trace.Status != "executed" || !record.Trace.ConfidenceRouting || record.Trace.ContextScope != engine.ContextScope(p.Role) {
		return Record{}, ErrNotFound
	}
	session, err := s.Store.claimSessionWithHistory(sessionID, p, engine.ContextScope(p.Role), s.now(), history)
	if err != nil {
		return Record{}, err
	}
	if err := s.Store.FinishSession(session, question, record, s.now()); err != nil {
		return Record{}, err
	}
	record.SessionID = session.ID
	return record, nil
}
