package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/state"
)

const (
	DrainResumeEnqueued           = "enqueued"
	DrainResumeBlocked            = "blocked"
	DrainResumeBusy               = "busy"
	DrainResumeSkippedUserPause   = "skipped_user_pause"
	DrainResumeSkippedGlobalPause = "skipped_global_pause"
	DrainResumeError              = "error"
)

// DrainResumeEntry descreve o desfecho da retomada seletiva para uma run.
type DrainResumeEntry struct {
	RunID       string   `json:"run_id"`
	OperationID string   `json:"operation_id,omitempty"`
	Status      string   `json:"status"`
	Reason      string   `json:"reason,omitempty"`
	BlockedBy   []string `json:"blocked_by,omitempty"`
}

// DrainResumeResult agrega as runs observadas na retomada seletiva.
type DrainResumeResult struct {
	Runs []DrainResumeEntry `json:"runs,omitempty"`
}

// ResumeDrainPaused enfileira ActionResume apenas para runs atualmente
// paused cuja pausa foi causada pelo drain do requestID informado. Pausas
// explícitas do usuário (marcador PAUSE da run ou pausa global) prevalecem e
// não são alteradas; .aiw/PAUSE nunca é criado nem removido aqui.
func ResumeDrainPaused(ctx context.Context, cfg *config.Config, requestID string) (DrainResumeResult, error) {
	var result DrainResumeResult
	if cfg == nil || strings.TrimSpace(requestID) == "" {
		return result, nil
	}
	entries, err := os.ReadDir(cfg.RunsDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result, nil
		}
		return result, err
	}
	globalPaused := pause.Active(cfg.DataDir())
	var ops *OperationStore
	var store *state.Store
	var errs []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if !entry.IsDir() {
			continue
		}
		runID := entry.Name()
		run, err := pipeline.LoadRun(cfg, runID)
		if err != nil {
			continue
		}
		if run.Status != "paused" || run.DrainPauseRequestID != requestID {
			continue
		}
		if fileExists(filepath.Join(cfg.RunsDir(), runID, pipeline.PauseMarker)) {
			result.Runs = append(result.Runs, DrainResumeEntry{
				RunID:  runID,
				Status: DrainResumeSkippedUserPause,
				Reason: "marcador PAUSE da run ativo",
			})
			continue
		}
		if globalPaused {
			result.Runs = append(result.Runs, DrainResumeEntry{
				RunID:  runID,
				Status: DrainResumeSkippedGlobalPause,
				Reason: "pausa global .aiw/PAUSE ativa",
			})
			continue
		}
		if store == nil {
			opened, err := state.Open(cfg.StateDir())
			if err != nil {
				errs = append(errs, err)
				result.Runs = append(result.Runs, DrainResumeEntry{
					RunID:  runID,
					Status: DrainResumeError,
					Reason: err.Error(),
				})
				continue
			}
			store = opened
		}
		gate := runner.EvaluateDependencies(ctx, cfg, store, run)
		if gate.Blocked {
			outcome := runner.RecordBlockedResume(cfg, store, run, gate)
			result.Runs = append(result.Runs, DrainResumeEntry{
				RunID:     runID,
				Status:    DrainResumeBlocked,
				Reason:    outcome.Reason,
				BlockedBy: append([]string{}, outcome.BlockedBy...),
			})
			continue
		}
		if ops == nil {
			opened, err := OpenOperationStore(cfg)
			if err != nil {
				errs = append(errs, err)
				result.Runs = append(result.Runs, DrainResumeEntry{
					RunID:  runID,
					Status: DrainResumeError,
					Reason: err.Error(),
				})
				continue
			}
			ops = opened
		}
		operation, ok, err := ops.EnqueueIfIdle(ActionResume, runID, map[string]any{"drain_cancel": true}, nil)
		if err != nil {
			errs = append(errs, err)
			result.Runs = append(result.Runs, DrainResumeEntry{
				RunID:  runID,
				Status: DrainResumeError,
				Reason: err.Error(),
			})
			continue
		}
		if ok && operation != nil {
			result.Runs = append(result.Runs, DrainResumeEntry{
				RunID:       runID,
				OperationID: operation.ID,
				Status:      DrainResumeEnqueued,
			})
			continue
		}
		result.Runs = append(result.Runs, DrainResumeEntry{
			RunID:  runID,
			Status: DrainResumeBusy,
			Reason: "operação ativa para a run",
		})
	}
	return result, errors.Join(errs...)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
