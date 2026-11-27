// Package telemetry exports metadata-only traces without blocking SQL queries.
package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Config struct {
	Enabled                           bool
	Endpoint, Key, Project, Workspace string
}
type Run struct {
	ID               string         `json:"id"`
	TraceID          string         `json:"trace_id"`
	ParentID         string         `json:"parent_run_id,omitempty"`
	DottedOrder      string         `json:"dotted_order"`
	Name             string         `json:"name"`
	Type             string         `json:"run_type"`
	Project          string         `json:"session_name"`
	Start            time.Time      `json:"start_time"`
	End              time.Time      `json:"end_time"`
	Inputs           map[string]any `json:"inputs"`
	Outputs          map[string]any `json:"outputs"`
	Extra            map[string]any `json:"extra"`
	Error            string         `json:"error,omitempty"`
	TotalTokens      int            `json:"total_tokens,omitempty"`
	PromptTokens     int            `json:"prompt_tokens,omitempty"`
	CompletionTokens int            `json:"completion_tokens,omitempty"`
}
type Stats struct{ Exported, Failed, Dropped uint64 }
type Tracer struct {
	cfg                       Config
	client                    *http.Client
	queue                     chan []Run
	done                      chan struct{}
	ctx                       context.Context
	cancel                    context.CancelFunc
	mu                        sync.Mutex
	stopped                   bool
	exported, failed, dropped atomic.Uint64
}
type traceState struct {
	mu      sync.Mutex
	runs    []Run
	outcome map[string]any
}
type Span struct {
	tracer *Tracer
	state  *traceState
	run    Run
	root   bool
	once   sync.Once
}
type tracerKey struct{}
type spanKey struct{}

func New(cfg Config) *Tracer {
	t := &Tracer{cfg: cfg}
	if !cfg.Enabled || cfg.Key == "" {
		return t
	}
	if cfg.Endpoint == "" {
		t.cfg.Endpoint = "https://api.smith.langchain.com"
	}
	if cfg.Project == "" {
		t.cfg.Project = "sql-agent"
	}
	t.client = &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.queue = make(chan []Run, 64)
	t.done = make(chan struct{})
	t.ctx, t.cancel = context.WithCancel(context.Background())
	go func() {
		defer close(t.done)
		for runs := range t.queue {
			t.export(runs)
		}
	}()
	return t
}
func WithTracer(ctx context.Context, t *Tracer) context.Context {
	return context.WithValue(ctx, tracerKey{}, t)
}
func Hash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
func uuid() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func Start(ctx context.Context, name, kind string, inputs map[string]any) (context.Context, *Span) {
	t, _ := ctx.Value(tracerKey{}).(*Tracer)
	if t == nil || t.queue == nil {
		return ctx, nil
	}
	now := time.Now().UTC()
	id := uuid()
	s := &Span{tracer: t, run: Run{ID: id, TraceID: id, Name: name, Type: kind, Project: t.cfg.Project, Start: now, Inputs: inputs, Outputs: map[string]any{}, Extra: map[string]any{"metadata": map[string]any{"capture": "metadata_only", "service": "sql-agent"}}}}
	s.run.DottedOrder = strings.ReplaceAll(now.Format("20060102T150405.000000Z"), ".", "") + id
	if parent, _ := ctx.Value(spanKey{}).(*Span); parent != nil {
		s.state = parent.state
		s.run.TraceID = parent.run.TraceID
		s.run.ParentID = parent.run.ID
		s.run.DottedOrder = parent.run.DottedOrder + "." + s.run.DottedOrder
	} else {
		s.root = true
		s.state = &traceState{}
	}
	return context.WithValue(ctx, spanKey{}, s), s
}
func (s *Span) End(outputs map[string]any, err error) {
	if s == nil {
		return
	}
	s.once.Do(func() {
		s.run.End = time.Now().UTC()
		if outputs != nil {
			s.run.Outputs = outputs
		}
		if err != nil {
			s.run.Error = "operation_failed"
		}
		s.state.mu.Lock()
		if s.root {
			for key, value := range s.state.outcome {
				s.run.Outputs[key] = value
			}
			if status, _ := s.run.Outputs["status"].(string); status == "unavailable" || status == "error" {
				s.run.Error = "operation_failed"
			}
		}
		if s.root || len(s.state.runs) < 511 {
			s.state.runs = append(s.state.runs, s.run)
		} else {
			s.tracer.dropped.Add(1)
		}
		var runs []Run
		if s.root {
			runs = append(runs, s.state.runs...)
		}
		s.state.mu.Unlock()
		if s.root {
			s.tracer.submit(runs)
		}
	})
}

func (s *Span) Usage(input, output, total int) {
	if s != nil {
		s.run.PromptTokens = input
		s.run.CompletionTokens = output
		s.run.TotalTokens = total
	}
}

func (s *Span) Model(provider, name string) {
	if s != nil {
		metadata := s.run.Extra["metadata"].(map[string]any)
		metadata["ls_provider"] = provider
		metadata["ls_model_name"] = name
		metadata["ls_model_type"] = "chat"
	}
}

func TraceID(ctx context.Context) string {
	if s, _ := ctx.Value(spanKey{}).(*Span); s != nil {
		return s.run.TraceID
	}
	return ""
}

func Outcome(ctx context.Context, status, code string) {
	if s, _ := ctx.Value(spanKey{}).(*Span); s != nil {
		s.state.mu.Lock()
		s.state.outcome = map[string]any{"status": status, "error_code": code}
		s.state.mu.Unlock()
	}
}
func RecordEvent(ctx context.Context, stage, tool, status, code string, durationMS int64) {
	if status != "ok" && status != "error" {
		return
	}
	name := stage
	if tool != "" {
		name += "." + tool
	}
	_, s := Start(ctx, name, "tool", map[string]any{"stage": stage, "tool": tool})
	if s == nil {
		return
	}
	if durationMS > 0 {
		s.run.Start = s.run.Start.Add(-time.Duration(durationMS) * time.Millisecond)
	}
	var err error
	if status == "error" {
		err = errors.New("operation_failed")
	}
	s.End(map[string]any{"status": status, "code": code, "duration_ms": durationMS}, err)
}
func (t *Tracer) submit(runs []Run) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		t.dropped.Add(1)
		return
	}
	select {
	case t.queue <- runs:
	default:
		t.dropped.Add(1)
	}
}
func (t *Tracer) export(runs []Run) {
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].DottedOrder < runs[j].DottedOrder })
	body, err := json.Marshal(map[string]any{"post": runs})
	if err != nil || len(body) > 1<<20 {
		t.dropped.Add(1)
		return
	}
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(t.ctx, http.MethodPost, strings.TrimRight(t.cfg.Endpoint, "/")+"/runs/batch", bytes.NewReader(body))
		if err != nil {
			break
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", t.cfg.Key)
		if t.cfg.Workspace != "" {
			req.Header.Set("x-tenant-id", t.cfg.Workspace)
		}
		response, err := t.client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
			response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				t.exported.Add(uint64(len(runs)))
				return
			}
			if response.StatusCode < 500 && response.StatusCode != 429 {
				break
			}
		}
		if t.ctx.Err() != nil {
			break
		}
	}
	t.failed.Add(1)
}
func (t *Tracer) Stats() Stats {
	if t == nil {
		return Stats{}
	}
	return Stats{t.exported.Load(), t.failed.Load(), t.dropped.Load()}
}
func (t *Tracer) Close(ctx context.Context) error {
	if t == nil || t.queue == nil {
		return nil
	}
	t.mu.Lock()
	if !t.stopped {
		t.stopped = true
		close(t.queue)
	}
	t.mu.Unlock()
	select {
	case <-t.done:
		t.cancel()
		return nil
	case <-ctx.Done():
		t.cancel()
		return ctx.Err()
	}
}
