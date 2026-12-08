package cli

import (
	"context"
	"log/slog"
	"time"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/cleanup"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/state"
)

// cleanupRuntime isola o wiring do daemon (callback do pool, ticker, drain e
// shutdown) do comando Cobra para permitir testes determinísticos.
type cleanupRuntime struct {
	cfg    *config.Config
	store  *state.Store
	state  cleanup.State
	worker *cleanup.Worker
	log    *slog.Logger
}

func newCleanupRuntime(
	ctx context.Context,
	cfg *config.Config,
	store *state.Store,
	localDrain func() bool,
	log *slog.Logger,
	shutdownTimeout time.Duration,
	opts cleanup.WorkerOptions,
) *cleanupRuntime {
	if log == nil {
		log = slog.Default()
	}
	st := cleanup.State{
		Paused: func() bool { return cfg != nil && pause.Active(cfg.DataDir()) },
		Draining: func() bool {
			return (localDrain != nil && localDrain()) || (cfg != nil && draining.Active(cfg.DataDir()))
		},
	}
	if shutdownTimeout > 0 {
		opts.ShutdownTimeout = shutdownTimeout
	}
	worker := cleanup.NewWorker(ctx, cfg, store, st, log, opts)
	return &cleanupRuntime{cfg: cfg, store: store, state: st, worker: worker, log: log}
}

// Enabled informa se a automação está ligada.
func (r *cleanupRuntime) Enabled() bool {
	return r != nil && r.cfg != nil && r.cfg.Cleanup.Enabled
}

// SweepEnabled informa se a varredura periódica está ligada (enabled e
// interval > 0).
func (r *cleanupRuntime) SweepEnabled() bool {
	return r.Enabled() && r.cfg.Cleanup.IntervalValue() > 0
}

// HandleRunID enfileira a limpeza de uma run. Nunca bloqueia no motor de clean.
func (r *cleanupRuntime) HandleRunID(runID string) {
	if !r.Enabled() || !r.cfg.Cleanup.OnSuccessEnabled() || runID == "" {
		return
	}
	if blocked, reason := r.state.Blocked(); blocked {
		clean.RecordSkip(r.cfg, "on_success", runID, reason)
		return
	}
	if !r.worker.EnqueueOnSuccess(runID) {
		r.log.Warn("cleanup não enfileirado", "trigger", "on_success", "run_id", runID)
	}
}

// HandleOutcome enfileira apenas outcomes succeeded.
func (r *cleanupRuntime) HandleOutcome(outcome runner.Outcome) {
	if outcome.Status != "succeeded" || outcome.RunID == "" {
		return
	}
	r.HandleRunID(outcome.RunID)
}

// SweepTick tenta enfileirar uma varredura. Devolve true quando enfileirou ou
// coalesceu com uma já pendente/ativa.
func (r *cleanupRuntime) SweepTick() bool {
	if !r.SweepEnabled() {
		return false
	}
	if blocked, reason := r.state.Blocked(); blocked {
		r.log.Info("cleanup sweep adiado", "reason", reason)
		return false
	}
	if !r.worker.EnqueueSweep() {
		r.log.Warn("cleanup sweep não enfileirado")
		return false
	}
	return true
}

// SweepLoop consome ticks do daemon. O ticker externo é independente do
// polling da fonte e não inicia durante pausa/drain.
func (r *cleanupRuntime) SweepLoop(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
			r.SweepTick()
		}
	}
}

// BeginDrain para de aceitar novas limpezas. Devolve true quando não há job em
// execução.
func (r *cleanupRuntime) BeginDrain() bool {
	return r.worker.BeginDrain()
}

// DiscardPending descarta a fila congelada de um drain concluído.
func (r *cleanupRuntime) DiscardPending() {
	r.worker.DiscardPending()
}

// AbortDrain reabilita o worker após drain cancelado.
func (r *cleanupRuntime) AbortDrain() {
	r.worker.AbortDrain()
}

// Shutdown drena o worker no encerramento do daemon.
func (r *cleanupRuntime) Shutdown(ctx context.Context) {
	r.worker.Shutdown(ctx)
}

// Idle informa que o worker não tem job em execução nem pendente.
func (r *cleanupRuntime) Idle() bool {
	return r.worker.Idle()
}
