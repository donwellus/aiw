package ci

import (
	"context"
	"errors"
	"time"
)

var (
	ErrTransient = errors.New("ci: falha transitória")
	ErrPermanent = errors.New("ci: falha permanente")
)

const (
	DefaultMaxLogBytes = 64 * 1024
	HardMaxLogBytes    = 256 * 1024
	CaptureMaxLogBytes = 2 * 1024 * 1024
)

type LogRequest struct {
	Provider   string
	Workdir    string
	Repository string
	CheckName  string
	CheckURL   string
	Conclusion string
	RunID      string
	JobID      string
}

type LogMetadata struct {
	Provider      string    `json:"provider"`
	ProviderRunID string    `json:"provider_run_id,omitempty"`
	ProviderJobID string    `json:"provider_job_id,omitempty"`
	Check         string    `json:"check"`
	URL           string    `json:"url,omitempty"`
	Conclusion    string    `json:"conclusion,omitempty"`
	CapturedAt    time.Time `json:"captured_at"`
}

type LogResult struct {
	Metadata      LogMetadata
	Log           string
	Truncated     bool
	OriginalBytes int
	Transient     bool
	Status        string
}

type LogProvider interface {
	FetchFailureLog(ctx context.Context, req LogRequest) (LogResult, error)
}
