package service

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sql-agent/internal/sqlagent"
	"sync"
	"time"
)

var ErrNotFound = errors.New("query not found")
var ErrConflict = errors.New("query state does not permit this operation")
var ErrExpired = errors.New("query approval has expired")
var errInvalidState = errors.New("invalid persisted state")

type Record struct {
	ResultMemoryRejected bool            `json:"result_memory_rejected,omitempty"`
	Owner                string          `json:"owner"`
	Status               string          `json:"status"`
	ExpiresAt            time.Time       `json:"expires_at"`
	Trace                *sqlagent.Trace `json:"trace"`
	NextQueryID          string          `json:"next_query_id,omitempty"`
	SessionID            string          `json:"session_id,omitempty"`
}

// Store owns a process-wide OS file lock. One service instance may use a state
// directory at a time; approvals survive restart without Redis or another DB.
type Store struct {
	directory string
	mu        sync.Mutex
	lock      *os.File
	sessions  map[sessionIndexKey]map[string]SessionSummary
}

func NewStore(directory string) (*Store, error) {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(directory, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(file); err != nil {
		file.Close()
		return nil, errors.New("review state directory is already in use")
	}
	store := &Store{directory: directory, lock: file, sessions: make(map[sessionIndexKey]map[string]SessionSummary)}
	if err := store.recoverSessions(); err != nil {
		store.Close()
		return nil, err
	}
	paths, err := filepath.Glob(filepath.Join(directory, "*.json"))
	if err != nil {
		store.Close()
		return nil, err
	}
	for _, path := range paths {
		id := filepath.Base(path)
		id = id[:len(id)-5]
		if !validID(id) {
			continue
		}
		record, err := store.read(id)
		if err != nil {
			if errors.Is(err, errInvalidState) {
				if err := store.quarantine(path); err == nil {
					continue
				}
			}
			store.Close()
			return nil, errors.New("persisted review state is invalid")
		}
		if record.Status == "executing" || record.Status == "refining" {
			record.Status = record.Status + "_interrupted"
			if err := store.write(record, false); err != nil {
				store.Close()
				return nil, err
			}
		}
		if record.Status == "committing" {
			record.Status = "planning_interrupted"
			if err := store.write(record, false); err != nil {
				store.Close()
				return nil, err
			}
		}
	}
	return store, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil
	}
	err := s.lock.Close()
	s.lock = nil
	return err
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (s *Store) read(id string) (Record, error) {
	if !validID(id) {
		return Record{}, ErrNotFound
	}
	data, err := os.ReadFile(filepath.Join(s.directory, id+".json"))
	if os.IsNotExist(err) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	if len(data) > 2<<20 {
		return Record{}, errInvalidState
	}
	var record Record
	if sqlagent.DecodeJSON(string(data), &record) != nil || record.Trace == nil || record.Trace.ID != id || record.Owner == "" || record.Status == "" || record.ExpiresAt.IsZero() {
		return Record{}, errInvalidState
	}
	return record, nil
}

func (s *Store) Create(record Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return errors.New("state store is closed")
	}
	if record.Trace == nil || !validID(record.Trace.ID) || record.Owner == "" {
		return errors.New("invalid new review")
	}
	if _, err := s.read(record.Trace.ID); !errors.Is(err, ErrNotFound) {
		return ErrConflict
	}
	return s.write(record, true)
}

func (s *Store) Get(id, owner string) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return Record{}, errors.New("state store is closed")
	}
	record, err := s.read(id)
	if err != nil {
		return Record{}, err
	}
	if record.Owner != owner {
		return Record{}, ErrNotFound
	}
	return record, nil
}

// Change holds a lock only for local state IO. Network/model work is performed
// after an execution/refinement claim has been saved and the lock released.
func (s *Store) Change(id, owner string, change func(*Record) error) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return Record{}, errors.New("state store is closed")
	}
	record, err := s.read(id)
	if err != nil {
		return Record{}, err
	}
	if record.Owner != owner {
		return Record{}, ErrNotFound
	}
	changeErr := change(&record)
	if err := s.write(record, false); err != nil {
		return Record{}, err
	}
	return record, changeErr
}

func (s *Store) write(record Record, create bool) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(s.directory, record.Trace.ID+".json")
	file, err := os.CreateTemp(s.directory, ".review-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if create {
		// Publish a complete file atomically without ever replacing an existing ID.
		return os.Link(file.Name(), path)
	}
	return os.Rename(file.Name(), path)
}

// Corrupt records remain available for inspection and are never made executable.
func (s *Store) quarantine(path string) error {
	directory := filepath.Join(s.directory, "quarantine")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	target := filepath.Join(directory, filepath.Base(filepath.Dir(path))+"-"+filepath.Base(path)+"."+time.Now().UTC().Format("20060102T150405.000000000"))
	if err := os.Rename(path, target); err != nil {
		return err
	}
	log.Printf("sql-agent: quarantined invalid state file %s; manual recovery required", filepath.Base(target))
	return nil
}
