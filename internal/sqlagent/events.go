package sqlagent

import (
	"context"
	"sql-agent/internal/telemetry"
)

// Event exposes stage outcomes, never prompts, credentials, result rows or reasoning.
type Event struct {
	Stage      string `json:"stage"`
	Status     string `json:"status"`
	Tool       string `json:"tool,omitempty"`
	Code       string `json:"code,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

type observerKey struct{}

func WithObserver(ctx context.Context, observe func(Event)) context.Context {
	return context.WithValue(ctx, observerKey{}, observe)
}

func Emit(ctx context.Context, event Event) {
	telemetry.RecordEvent(ctx, event.Stage, event.Tool, event.Status, event.Code, event.DurationMS)
	if observe, ok := ctx.Value(observerKey{}).(func(Event)); ok {
		observe(event)
	}
}
