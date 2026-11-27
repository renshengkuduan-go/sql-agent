package sqlagent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Step struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
}

// Trace records decisions and outcomes, not hidden reasoning or database rows.
type Trace struct {
	MonitoringTraceID string                `json:"monitoring_trace_id,omitempty"`
	SourceRouting     *SourceRouting        `json:"source_routing,omitempty"`
	ConfidenceRouting bool                  `json:"confidence_routing,omitempty"`
	Confidence        *ConfidenceDecision   `json:"confidence,omitempty"`
	EvidenceDecision  *EvidenceDecision     `json:"evidence_decision,omitempty"`
	SQLReviews        []SQLReview           `json:"sql_reviews,omitempty"`
	ID                string                `json:"id"`
	StartedAt         time.Time             `json:"started_at"`
	Question          string                `json:"question"`
	Role              string                `json:"role"`
	CatalogHash       string                `json:"catalog_hash"`
	CatalogVersion    string                `json:"catalog_version"`
	ConfigHash        string                `json:"config_hash"`
	ContextScope      string                `json:"context_scope,omitempty"`
	PromptVersion     string                `json:"prompt_version"`
	ModelVersion      string                `json:"model_version"`
	JudgeModelVersion string                `json:"judge_model_version,omitempty"`
	MaxRows           int                   `json:"max_rows"`
	QueryTimeoutMS    int64                 `json:"query_timeout_ms"`
	Timezone          string                `json:"timezone"`
	Status            string                `json:"status"`
	Plan              Plan                  `json:"plan"`
	SQL               string                `json:"sql,omitempty"`
	ResultHash        string                `json:"result_hash,omitempty"`
	ErrorCode         string                `json:"error_code,omitempty"`
	Steps             []Step                `json:"steps"`
	Actions           []Action              `json:"actions,omitempty"`
	TokenCharge       int                   `json:"token_charge,omitempty"`
	KnowledgeIDs      []string              `json:"knowledge_ids,omitempty"`
	ExampleCount      int                   `json:"example_count,omitempty"`
	ExampleIDs        []string              `json:"example_ids,omitempty"`
	Retrieval         []RetrievalEvent      `json:"retrieval,omitempty"`
	Assessments       []RetrievalAssessment `json:"retrieval_assessments,omitempty"`
	Cost              *Cost                 `json:"cost,omitempty"`
}

type Recorder interface {
	Save(*Trace) error
}

type DirectoryRecorder struct{ Directory string }

func (r DirectoryRecorder) Save(trace *Trace) error {
	if len(trace.ID) != 32 {
		return fmt.Errorf("invalid trace ID")
	}
	if _, err := hex.DecodeString(trace.ID); err != nil {
		return fmt.Errorf("invalid trace ID")
	}
	if err := os.MkdirAll(r.Directory, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(trace, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(r.Directory, ".sql-trace-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(data); err != nil {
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
	return os.Rename(file.Name(), filepath.Join(r.Directory, trace.ID+".json"))
}

func newTraceID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}
