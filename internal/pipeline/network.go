package pipeline

import (
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/donwellus/aiw/internal/netcheck"
)

func (p *Pipeline) networkEnabled() bool {
	return p != nil && p.Cfg != nil && p.Cfg.Network.EnabledValue()
}

func (p *Pipeline) networkBackoff() *netcheck.Backoff {
	if p.NetworkBackoff != nil {
		return p.NetworkBackoff
	}
	cfg := p.Cfg.Network
	return netcheck.NewBackoff(cfg.InitialBackoff.Std(), cfg.MaxBackoff.Std(), cfg.JitterValue(), time.Now().UnixNano())
}

func (p *Pipeline) resetNetwork(run *RunState) {
	if run == nil {
		return
	}
	run.Network = nil
}

// handleNetworkFailure persiste o estado de rede e decide entre waiting_network
// (ainda há tentativas) e paused (limite esgotado). Retorna nil quando o erro
// não é de rede ou a classificação está desabilitada.
func (p *Pipeline) handleNetworkFailure(run *RunState, runErr error, dir string) error {
	if run == nil || !p.networkEnabled() || !netcheck.IsNetwork(runErr) {
		return nil
	}
	run.DrainPauseRequestID = ""
	now := time.Now().UTC()
	if run.Network == nil {
		run.Network = &NetworkState{}
	}
	state := run.Network
	state.Attempts++
	if transient, ok := netcheck.AsTransient(runErr); ok && transient.Op != "" {
		state.Operation = transient.Op
	} else if state.Operation == "" {
		state.Operation = "network"
	}
	state.LastError = runErr.Error()
	state.UpdatedAt = now

	max := p.Cfg.Network.MaxRetries
	if netcheck.ShouldRetry(state.Attempts, max) {
		state.NextRetryAt = now.Add(p.networkBackoff().Delay(state.Attempts))
		run.Status = "waiting_network"
		run.Error = runErr.Error()
		p.save(run, dir)
		appendEvent(dir, "network.unavailable", map[string]any{
			"operation": state.Operation,
			"error":     runErr.Error(),
			"attempt":   state.Attempts,
			"run_id":    run.ID,
		})
		appendEvent(dir, "network.retry", map[string]any{
			"operation":     state.Operation,
			"error":         runErr.Error(),
			"attempt":       state.Attempts,
			"next_retry_at": state.NextRetryAt.Format(time.RFC3339Nano),
			"run_id":        run.ID,
		})
		return fmt.Errorf("%w: %w", ErrWaitingNetwork, runErr)
	}

	state.NextRetryAt = time.Time{}
	run.Status = "paused"
	run.Error = fmt.Sprintf("limite de tentativas de rede esgotado (%d/%d): %s", state.Attempts, max, runErr.Error())
	p.save(run, dir)
	appendEvent(dir, "network.paused", map[string]any{
		"operation": state.Operation,
		"attempt":   state.Attempts,
		"reason":    run.Error,
		"run_id":    run.ID,
	})
	return fmt.Errorf("%w: %w", ErrPaused, runErr)
}

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
