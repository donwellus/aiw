// Package daemonevents grava eventos de auditoria do ciclo de vida do daemon,
// independentemente da telemetria configurada. O arquivo canônico é
// .aiw/control/daemon-events.jsonl.
package daemonevents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

const (
	EventDraining       = "daemon.draining"
	EventDrainTimeout   = "daemon.drain_timeout"
	EventStopped        = "daemon.stopped"
	EventStarted        = "daemon.started"
	EventCleanupDone    = "cleanup.done"
	EventCleanupSkipped = "cleanup.skipped"
)

// Event é uma linha de daemon-events.jsonl.
type Event struct {
	Time      time.Time      `json:"time"`
	Name      string         `json:"name"`
	PID       int            `json:"pid,omitempty"`
	RequestID string         `json:"request_id,omitempty"`
	Meta      map[string]any `json:"meta,omitempty"`
}

// Path retorna o caminho do arquivo de auditoria.
func Path(cfg *config.Config) string {
	return filepath.Join(cfg.DataDir(), "control", "daemon-events.jsonl")
}

// Append grava o evento em JSONL. O timestamp é normalizado em UTC.
func Append(cfg *config.Config, event Event) error {
	if cfg == nil {
		return nil
	}
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	} else {
		event.Time = event.Time.UTC()
	}
	path := Path(cfg)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := file.Write(append(data, '\n')); err != nil {
		return err
	}
	return nil
}

// Emit grava na auditoria e, quando tel != nil, também registra na telemetria.
func Emit(ctx context.Context, cfg *config.Config, tel telemetry.Client, event Event) error {
	if tel != nil {
		meta := event.Meta
		if meta == nil {
			meta = map[string]any{}
		}
		meta["pid"] = event.PID
		if event.RequestID != "" {
			meta["request_id"] = event.RequestID
		}
		trace := tel.Start(ctx, telemetry.TraceInfo{Name: event.Name, Metadata: meta})
		trace.Event(event.Name, meta)
		trace.End(meta, nil)
	}
	return Append(cfg, event)
}

// RecordWithConfig grava na auditoria e emite telemetria usando a config.
func RecordWithConfig(ctx context.Context, cfg *config.Config, event Event) error {
	if cfg == nil {
		return nil
	}
	client := telemetry.New(cfg.Telemetry)
	defer client.Close(ctx)
	return Emit(ctx, cfg, client, event)
}
