package service

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"sql-agent/internal/llm"
	"strings"
	"time"
)

// Session stores conversation context, never database result rows or hidden reasoning.
type Session struct {
	ID          string        `json:"session_id"`
	Owner       string        `json:"-"`
	Role        string        `json:"-"`
	Scope       string        `json:"-"`
	Messages    []llm.Message `json:"messages"`
	LastQueryID string        `json:"last_query_id,omitempty"`
	UpdatedAt   time.Time     `json:"updated_at"`
	Busy        bool          `json:"busy"`
	Resolved    bool          `json:"resolved,omitempty"`
}

// Private fields need explicit persistence while remaining absent from API JSON.
type storedSession struct {
	Session
	Owner string `json:"owner"`
	Role  string `json:"role"`
	Scope string `json:"scope"`
}

func (s *Store) readSession(id string) (Session, error) {
	if !validID(id) {
		return Session{}, ErrNotFound
	}
	data, err := os.ReadFile(filepath.Join(s.directory, "sessions", id+".json"))
	if os.IsNotExist(err) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	var saved storedSession
	if len(data) > 128000 || json.Unmarshal(data, &saved) != nil || saved.ID != id || saved.Owner == "" || saved.Role == "" || saved.Scope == "" {
		return Session{}, errInvalidState
	}
	result := saved.Session
	result.Owner, result.Role, result.Scope = saved.Owner, saved.Role, saved.Scope
	return result, nil
}
func (s *Store) writeSession(session Session) error {
	directory := filepath.Join(s.directory, "sessions")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(storedSession{Session: session, Owner: session.Owner, Role: session.Role, Scope: session.Scope})
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".session-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err = file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(directory, session.ID+".json")); err != nil {
		return err
	}
	s.indexSession(session)
	return nil
}
func (s *Store) recoverSessions() error {
	paths, err := filepath.Glob(filepath.Join(s.directory, "sessions", "*.json"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		id := strings.TrimSuffix(filepath.Base(path), ".json")
		if !validID(id) {
			continue
		}
		session, err := s.readSession(id)
		if err != nil {
			if errors.Is(err, errInvalidState) {
				if err := s.quarantine(path); err == nil {
					continue
				}
			}
			return err
		}
		if session.Busy {
			session.Busy = false
			if err := s.writeSession(session); err != nil {
				return err
			}
		}
		s.indexSession(session)
	}
	return nil
}
func authorizeSession(session Session, p identity.Principal, scope string, now time.Time) error {
	if session.Owner != p.Subject || session.Role != p.Role || session.Scope != scope {
		return ErrNotFound
	}
	if now.Sub(session.UpdatedAt) > 24*time.Hour {
		return ErrExpired
	}
	return nil
}
func (s *Store) ClaimSession(id string, p identity.Principal, scope string, now time.Time) (Session, error) {
	return s.claimSessionWithHistory(id, p, scope, now, nil)
}

func (s *Store) claimSessionWithHistory(id string, p identity.Principal, scope string, now time.Time, initial []llm.Message) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return Session{}, errors.New("state store is closed")
	}
	var session Session
	if id == "" {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return Session{}, err
		}
		session = Session{ID: hex.EncodeToString(random[:]), Owner: p.Subject, Role: p.Role, Scope: scope, UpdatedAt: now}
		for _, message := range initial {
			if (message.Role != "user" && message.Role != "assistant") || len(message.ToolCalls) != 0 || message.ToolCallID != "" {
				return Session{}, errors.New("invalid initial business history")
			}
			session.Messages = append(session.Messages, llm.Message{Role: message.Role, Content: shortText(message.Content, 7000)})
		}
		session.Messages = compactHistory(session.Messages)
	} else {
		var err error
		session, err = s.readSession(id)
		if err != nil {
			return Session{}, err
		}
		if err := authorizeSession(session, p, scope, now); err != nil {
			return Session{}, err
		}
	}
	if session.Busy {
		return Session{}, ErrConflict
	}
	session.Busy = true
	if err := s.writeSession(session); err != nil {
		return Session{}, err
	}
	return session, nil
}
func (s *Store) ReadSession(id string, p identity.Principal, scope string, now time.Time) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return Session{}, errors.New("state store is closed")
	}
	session, err := s.readSession(id)
	if err != nil {
		return Session{}, err
	}
	if err := authorizeSession(session, p, scope, now); err != nil {
		return Session{}, err
	}
	return session, nil
}
func (s *Store) FinishSession(session Session, question string, record Record, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return errors.New("state store is closed")
	}
	current, err := s.readSession(session.ID)
	if err != nil {
		return err
	}
	if current.Owner != session.Owner || current.Scope != session.Scope || !current.Busy {
		return ErrConflict
	}
	current.Busy = false
	current.UpdatedAt = now
	if record.Status == "routing_resolved" {
		current.Resolved = true
	}
	if record.Trace != nil {
		// These are planning snapshots. Execution outcome is loaded separately when continuing.
		snapshot := map[string]any{"planning_status": record.Status, "clarification": record.Trace.Plan.Question, "sql": record.Trace.SQL, "plan": record.Trace.Plan.Tables, "error_code": record.Trace.ErrorCode}
		if record.Trace.ConfidenceRouting {
			snapshot = map[string]any{"planning_status": record.Status, "confidence_route": true, "clarification": record.Trace.Plan.Question}
		}
		reply, _ := json.Marshal(snapshot)
		current.Messages = append(current.Messages, llm.Message{Role: "user", Content: shortText(question, 7000)}, llm.Message{Role: "assistant", Content: shortText(string(reply), 7000)})
		current.Messages = compactHistory(current.Messages)
		current.LastQueryID = record.Trace.ID
	}
	return s.writeSession(current)
}
func compactHistory(messages []llm.Message) []llm.Message {
	for len(messages) > 24 {
		messages = messages[2:]
	}
	for len(messages) > 2 {
		data, _ := json.Marshal(messages)
		if len(data) <= 16000 {
			break
		}
		messages = messages[2:]
	}
	for {
		data, _ := json.Marshal(messages)
		if len(data) <= 16000 {
			break
		}
		for i := range messages {
			messages[i].Content = shortText(messages[i].Content, len(messages[i].Content)/2)
		}
	}
	return messages
}
func shortText(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	var b strings.Builder
	for _, r := range value {
		if b.Len()+len(string(r)) > maxBytes-64 {
			break
		}
		b.WriteRune(r)
	}
	return b.String() + "\n[内容因会话窗口上限截断]"
}
