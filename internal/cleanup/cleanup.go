// Package cleanup orquestra a limpeza automática de worktrees e branches
// locais. A decisão do que remover continua em internal/clean; este pacote
// decide quando acionar (on_success, sweep) e serializa a execução no daemon.
package cleanup

import (
	"context"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/state"
)

// State carrega os bloqueios de pausa/drain consultados antes de cada job.
type State struct {
	Paused   func() bool
	Draining func() bool
}

// Blocked informa se a automação deve ser adiada e o motivo.
func (s State) Blocked() (bool, string) {
	if s.Draining != nil && s.Draining() {
		return true, "drain ativo"
	}
	if s.Paused != nil && s.Paused() {
		return true, "pausa global ativa"
	}
	return false, ""
}

// PersistedState lê pausa/drain persistidos do root do config.
func PersistedState(cfg *config.Config) State {
	if cfg == nil {
		return State{}
	}
	return State{
		Paused:   func() bool { return pause.Active(cfg.DataDir()) },
		Draining: func() bool { return draining.Active(cfg.DataDir()) },
	}
}

// runClean é a seam de teste para simular falhas do motor de limpeza.
var runClean = clean.Run

// OnSuccess limpa somente a run alvo, após ela estar succeeded com entrega
// merged. Erros são registrados (cleanup.json + cleanup.skipped) e devolvidos
// ao caller, que deve ignorá-los para não alterar o fluxo principal.
func OnSuccess(ctx context.Context, cfg *config.Config, store *state.Store, runID string, st State) (*clean.Result, error) {
	if cfg == nil || !cfg.Cleanup.Enabled {
		return nil, nil
	}
	if !cfg.Cleanup.OnSuccessEnabled() {
		return nil, nil
	}
	if runID == "" {
		return nil, nil
	}
	if blocked, reason := st.Blocked(); blocked {
		return clean.RecordSkip(cfg, "on_success", runID, reason), nil
	}
	result, err := runClean(ctx, cfg, store, clean.Options{
		Statuses:              []string{"succeeded"},
		OnlyRunID:             runID,
		RequireMergedDelivery: true,
		Force:                 cfg.Cleanup.Force,
		KeepBranches:          cfg.Cleanup.KeepBranches,
		Record:                &clean.RecordOptions{Trigger: "on_success"},
	})
	if err != nil {
		return clean.RecordError(cfg, "on_success", runID, err), err
	}
	return result, nil
}

// Sweep varre as runs do root em busca de entregas merged antigas. Só roda com
// enabled=true e intervalo > 0.
func Sweep(ctx context.Context, cfg *config.Config, store *state.Store, st State) (*clean.Result, error) {
	if cfg == nil || !cfg.Cleanup.Enabled || cfg.Cleanup.IntervalValue() <= 0 {
		return nil, nil
	}
	if blocked, reason := st.Blocked(); blocked {
		return clean.RecordSkip(cfg, "sweep", "", reason), nil
	}
	result, err := runClean(ctx, cfg, store, clean.Options{
		Statuses:              []string{"succeeded"},
		RequireMergedDelivery: true,
		Force:                 cfg.Cleanup.Force,
		KeepBranches:          cfg.Cleanup.KeepBranches,
		Record:                &clean.RecordOptions{Trigger: "sweep"},
	})
	if err != nil {
		return clean.RecordError(cfg, "sweep", "", err), err
	}
	return result, nil
}
