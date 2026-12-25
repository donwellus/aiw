package daemonrestart

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/process"
)

// CancelOptions controla o cancelamento de um restart gracioso em andamento.
type CancelOptions struct {
	RequestID string
}

// CancelResult resume o cancelamento efetivado.
type CancelResult struct {
	RequestID   string                     `json:"request_id"`
	OldPID      int                        `json:"old_pid"`
	Status      string                     `json:"status"`
	Message     string                     `json:"message"`
	ResumedRuns []control.DrainResumeEntry `json:"resumed_runs,omitempty"`
	Warning     string                     `json:"warning,omitempty"`
}

// Cancel cancela um restart gracioso em andamento mantendo o daemon antigo
// vivo com o mesmo PID e sem iniciar um novo daemon. As validações, a
// marcação canceled e a remoção do drain ocorrem sob o lock de transição; o
// drain.lock do processo do restart nunca é adquirido aqui.
func Cancel(ctx context.Context, cfg *config.Config, opts CancelOptions) (CancelResult, error) {
	if cfg == nil {
		return CancelResult{}, errors.New("config ausente")
	}
	dataDir := cfg.DataDir()
	drain, ok := draining.Read(dataDir)
	if !ok || !draining.Active(dataDir) {
		return CancelResult{}, errors.New("nenhum restart em andamento para cancelar")
	}
	if drain.Reason == "stop" {
		return CancelResult{}, errors.New("drenagem ativa é de daemon stop; --cancel cobre apenas daemon restart")
	}
	if drain.Reason != "restart" || strings.TrimSpace(drain.RequestID) == "" {
		return CancelResult{}, errors.New("nenhum restart em andamento para cancelar")
	}
	if opts.RequestID != "" && opts.RequestID != drain.RequestID {
		return CancelResult{}, fmt.Errorf("--request %s não corresponde ao restart em andamento (%s)", opts.RequestID, drain.RequestID)
	}

	lock, err := draining.AcquireTransitionLock(dataDir)
	if err != nil {
		return CancelResult{}, err
	}
	released := false
	release := func() {
		if !released {
			lock.Release()
			released = true
		}
	}
	defer release()

	drain, ok = draining.Read(dataDir)
	if !ok || !draining.Active(dataDir) {
		return CancelResult{}, errors.New("nenhum restart em andamento para cancelar")
	}
	if drain.Reason == "stop" {
		return CancelResult{}, errors.New("drenagem ativa é de daemon stop; --cancel cobre apenas daemon restart")
	}
	if drain.Reason != "restart" || strings.TrimSpace(drain.RequestID) == "" {
		return CancelResult{}, errors.New("nenhum restart em andamento para cancelar")
	}
	if opts.RequestID != "" && opts.RequestID != drain.RequestID {
		return CancelResult{}, fmt.Errorf("--request %s não corresponde ao restart em andamento (%s)", opts.RequestID, drain.RequestID)
	}
	id := drain.RequestID
	state, ok := LoadState(cfg, id)
	if !ok || state.Status != StatusRunning {
		status := ""
		if ok {
			status = state.Status
		}
		if status != "" {
			return CancelResult{}, fmt.Errorf("nenhum restart em andamento para cancelar (estado do restart: %s)", status)
		}
		return CancelResult{}, errors.New("nenhum restart em andamento para cancelar")
	}
	oldPID := state.OldPID
	if oldPID <= 0 {
		oldPID = drain.PID
	}
	if oldPID <= 0 {
		return CancelResult{}, errors.New("restart em andamento sem PID do daemon antigo")
	}
	if !process.Alive(oldPID) {
		return CancelResult{}, fmt.Errorf("daemon antigo (pid %d) já encerrou; o novo daemon já está subindo; cancelar deixaria o projeto sem daemon", oldPID)
	}
	if !drain.CommittedAt.IsZero() {
		return CancelResult{}, fmt.Errorf("daemon antigo (pid %d) já concluiu a drenagem; cancelamento recusado para não deixar o projeto sem daemon", oldPID)
	}

	now := time.Now().UTC()
	message := fmt.Sprintf("restart cancelado; daemon %d mantido vivo com a configuração atual", oldPID)
	state.Status = StatusCanceled
	state.Message = message
	state.FinishedAt = now
	if err := writeStateRaw(cfg, state); err != nil {
		return CancelResult{}, fmt.Errorf("atualizando estado do restart: %w", err)
	}
	if err := draining.Clear(dataDir); err != nil {
		return CancelResult{}, fmt.Errorf("removendo draining.json: %w", err)
	}
	release()

	result := CancelResult{
		RequestID: id,
		OldPID:    oldPID,
		Status:    StatusCanceled,
		Message:   message,
	}
	if err := daemonevents.RecordWithConfig(ctx, cfg, daemonevents.Event{
		Name:      daemonevents.EventDrainCanceled,
		PID:       oldPID,
		RequestID: id,
		Meta:      map[string]any{"reason": "restart", "message": message},
	}); err != nil {
		result.Warning = fmt.Sprintf("falha ao registrar evento daemon.drain_canceled: %v", err)
	}
	resumed, err := control.ResumeDrainPaused(ctx, cfg, id)
	result.ResumedRuns = resumed.Runs
	if err != nil {
		if result.Warning != "" {
			result.Warning += "; "
		}
		result.Warning += "falha ao retomar runs pausadas pela drenagem: " + err.Error()
	}
	return result, nil
}
