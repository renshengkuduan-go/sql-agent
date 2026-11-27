package service

import (
	"context"
	"sort"
	"sql-agent/internal/identity"
	"time"
)

type SessionSummary struct {
	ID          string    `json:"session_id"`
	Title       string    `json:"title"`
	UpdatedAt   time.Time `json:"updated_at"`
	LastQueryID string    `json:"last_query_id,omitempty"`
}

type sessionIndexKey struct{ owner, role, scope string }

// Called while the Store is locked, or before it is published at startup.
func (s *Store) indexSession(session Session) {
	key := sessionIndexKey{session.Owner, session.Role, session.Scope}
	if session.Resolved {
		delete(s.sessions[key], session.ID)
		return
	}
	if s.sessions == nil {
		s.sessions = make(map[sessionIndexKey]map[string]SessionSummary)
	}
	if s.sessions[key] == nil {
		s.sessions[key] = make(map[string]SessionSummary)
	}
	title := "新会话"
	for _, message := range session.Messages {
		if message.Role == "user" {
			title = message.Content
			break
		}
	}
	if runes := []rune(title); len(runes) > 28 {
		title = string(runes[:28]) + "…"
	}
	s.sessions[key][session.ID] = SessionSummary{ID: session.ID, Title: title, UpdatedAt: session.UpdatedAt, LastQueryID: session.LastQueryID}
}

func (s *Service) Sessions(ctx context.Context, p identity.Principal) ([]SessionSummary, error) {
	engine, err := s.metadataEngine(ctx)
	if err != nil {
		return nil, err
	}
	return s.Store.ListSessions(ctx, p, engine.ContextScope(p.Role), s.now())
}

// RoutingScope holds business clarification before a data source is selected.
const RoutingScope = "business-routing-v1"

func (s *Store) ListSessions(ctx context.Context, p identity.Principal, scope string, now time.Time) ([]SessionSummary, error) {
	key := sessionIndexKey{p.Subject, p.Role, scope}
	result := []SessionSummary{}
	s.mu.Lock()
	if s.lock == nil {
		s.mu.Unlock()
		return nil, ErrConflict
	}
	for _, session := range s.sessions[key] {
		if now.Sub(session.UpdatedAt) <= 24*time.Hour {
			result = append(result, session)
		}
	}
	s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].UpdatedAt.Equal(result[j].UpdatedAt) {
			return result[i].ID < result[j].ID
		}
		return result[i].UpdatedAt.After(result[j].UpdatedAt)
	})
	if len(result) > 50 {
		result = result[:50]
	}
	return result, nil
}
