package cleanup

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/state"
)

// JobKind identifica o gatilho de um job de cleanup.
type JobKind string

const (
	JobOnSuccess JobKind = "on_success"
	JobSweep     JobKind = "sweep"
)

// Job é uma unidade de trabalho enfileirada.
type Job struct {
	Kind  JobKind
	RunID string
}

// Runner é a seam de execução; em produção usa OnSuccess/Sweep.
type Runner func(ctx context.Context, st State, job Job) (*clean.Result, error)

// WorkerOptions configura o worker serializado.
type WorkerOptions struct {
	ShutdownTimeout time.Duration
	Runner          Runner
	QueueSize       int
}

const (
	defaultQueueSize       = 32
	defaultShutdownTimeout = 2 * time.Minute
)

// Worker executa no máximo um job de cleanup por vez, em goroutine dedicada,
// com fila em memória. Callbacks do pool e o ticker apenas enfileiram.
type Worker struct {
	cfg   *config.Config
	store *state.Store
	state State
	log   *slog.Logger
	opts  WorkerOptions

	mu           sync.Mutex
	cond         *sync.Cond
	pending      []Job
	running      *Job
	accepting    bool
	draining     bool
	shuttingDown bool
	closed       bool
	stopped      bool
	sweepQueued  bool
	sweepRunning bool
	baseCtx      context.Context
	shutdownCtx  context.Context
	done         chan struct{}
}

// NewWorker inicia o loop do worker. O loop só encerra via Shutdown.
func NewWorker(ctx context.Context, cfg *config.Config, store *state.Store, st State, log *slog.Logger, opts WorkerOptions) *Worker {
	if ctx == nil {
		ctx = context.Background()
	}
	if log == nil {
		log = slog.Default()
	}
	if opts.ShutdownTimeout <= 0 {
		opts.ShutdownTimeout = defaultShutdownTimeout
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = defaultQueueSize
	}
	if opts.Runner == nil {
		opts.Runner = defaultRunner(cfg, store)
	}
	w := &Worker{
		cfg:       cfg,
		store:     store,
		state:     st,
		log:       log,
		opts:      opts,
		accepting: true,
		baseCtx:   ctx,
		done:      make(chan struct{}),
	}
	w.cond = sync.NewCond(&w.mu)
	go w.loop()
	return w
}

func defaultRunner(cfg *config.Config, store *state.Store) Runner {
	return func(ctx context.Context, st State, job Job) (*clean.Result, error) {
		switch job.Kind {
		case JobSweep:
			return Sweep(ctx, cfg, store, st)
		default:
			return OnSuccess(ctx, cfg, store, job.RunID, st)
		}
	}
}

// EnqueueOnSuccess agenda a limpeza de uma run. Devolve false quando o worker
// está drenando/fechado, bloqueado por pausa/drain ou com fila cheia.
func (w *Worker) EnqueueOnSuccess(runID string) bool {
	if runID == "" {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.accepting || w.closed || w.stopped {
		return false
	}
	if blocked, _ := w.state.Blocked(); blocked {
		return false
	}
	if len(w.pending) >= w.opts.QueueSize {
		return false
	}
	w.pending = append(w.pending, Job{Kind: JobOnSuccess, RunID: runID})
	w.cond.Signal()
	return true
}

// EnqueueSweep agenda uma varredura. Sweeps pendentes/ativos são coalescidos.
func (w *Worker) EnqueueSweep() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.accepting || w.closed || w.stopped {
		return false
	}
	if w.sweepQueued || w.sweepRunning {
		return true
	}
	if blocked, _ := w.state.Blocked(); blocked {
		return false
	}
	if len(w.pending) >= w.opts.QueueSize {
		return false
	}
	w.sweepQueued = true
	w.pending = append(w.pending, Job{Kind: JobSweep})
	w.cond.Signal()
	return true
}

// BeginDrain para de aceitar jobs e congela os pendentes. Devolve true quando
// não há job em execução. Idempotente.
func (w *Worker) BeginDrain() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.accepting = false
	w.draining = true
	w.cond.Broadcast()
	return w.running == nil
}

// DiscardPending descarta jobs ainda na fila (ex.: drain persistido concluído).
func (w *Worker) DiscardPending() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = nil
	w.sweepQueued = false
	w.cond.Broadcast()
}

// AbortDrain volta a aceitar jobs após um drain cancelado.
func (w *Worker) AbortDrain() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.accepting = true
	w.draining = false
	w.cond.Broadcast()
}

// Idle informa que não há job em execução nem pendente.
func (w *Worker) Idle() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running == nil && len(w.pending) == 0
}

// Accepting informa se o worker ainda aceita novos jobs.
func (w *Worker) Accepting() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.accepting && !w.closed && !w.stopped
}

// ShuttingDown informa que Shutdown foi iniciado.
func (w *Worker) ShuttingDown() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

// Shutdown encerra o worker. Com contexto vivo, processa os on_success já
// aceitos com contexto próprio (bypass de pausa/drain) e descarta sweeps
// pendentes. Com contexto cancelado, descarta tudo e apenas aguarda o job em
// voo, limitado por ShutdownTimeout.
func (w *Worker) Shutdown(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	w.mu.Lock()
	if w.closed {
		// Uma chamada concorrente pode ter deixado o loop em cond.Wait sem
		// broadcast (ex.: falha antes do sinal); acordar aqui evita esperar o
		// ShutdownTimeout inteiro.
		w.cond.Broadcast()
		w.mu.Unlock()
		w.waitDone(nil)
		return
	}
	w.closed = true
	w.accepting = false
	force := ctx.Err() != nil
	if force {
		w.pending = nil
		w.sweepQueued = false
		// Sem o broadcast o loop fica preso em cond.Wait quando não há job em
		// voo (fila vazia ou pendentes congelados por BeginDrain) e Shutdown
		// só retorna no timeout.
		w.cond.Broadcast()
		w.mu.Unlock()
		w.waitDone(nil)
		return
	}
	filtered := make([]Job, 0, len(w.pending))
	for _, job := range w.pending {
		if job.Kind == JobOnSuccess {
			filtered = append(filtered, job)
		}
	}
	w.pending = filtered
	w.sweepQueued = false
	w.shuttingDown = true
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.opts.ShutdownTimeout)
	w.shutdownCtx = shutdownCtx
	w.cond.Broadcast()
	w.mu.Unlock()

	w.waitDone(cancel)
	cancel()
}

func (w *Worker) waitDone(cancel context.CancelFunc) {
	timeout := w.opts.ShutdownTimeout
	if timeout <= 0 {
		timeout = defaultShutdownTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-w.done:
	case <-timer.C:
	}
	if cancel != nil {
		cancel()
	}
}

func (w *Worker) loop() {
	defer close(w.done)
	for {
		w.mu.Lock()
		for {
			if w.stopped {
				w.mu.Unlock()
				return
			}
			if w.closed && len(w.pending) == 0 && w.running == nil {
				w.stopped = true
				w.cond.Broadcast()
				w.mu.Unlock()
				return
			}
			if len(w.pending) > 0 && w.running == nil && (!w.draining || w.shuttingDown) {
				break
			}
			w.cond.Wait()
		}
		job := w.pending[0]
		w.pending = w.pending[1:]
		if job.Kind == JobSweep {
			w.sweepQueued = false
			w.sweepRunning = true
		}
		running := job
		w.running = &running
		execCtx := w.baseCtx
		execState := w.state
		if w.shuttingDown {
			execCtx = w.shutdownCtx
			execState = State{}
		}
		w.mu.Unlock()

		w.log.Info("cleanup iniciado", "trigger", job.Kind, "run_id", job.RunID)
		result, err := w.opts.Runner(execCtx, execState, job)
		w.logResult(job, result, err)

		w.mu.Lock()
		w.running = nil
		if job.Kind == JobSweep {
			w.sweepRunning = false
		}
		w.cond.Broadcast()
		w.mu.Unlock()
	}
}

func (w *Worker) logResult(job Job, result *clean.Result, err error) {
	if err != nil {
		w.log.Warn("cleanup falhou", "trigger", job.Kind, "run_id", job.RunID, "error", err)
		return
	}
	if result == nil {
		return
	}
	skipped := result.Summary.WorktreesSkipped + result.Summary.BranchesSkipped
	w.log.Info("cleanup concluído",
		"trigger", job.Kind,
		"run_id", job.RunID,
		"worktrees_removed", result.Summary.WorktreesRemoved,
		"branches_deleted", result.Summary.BranchesDeleted,
		"skipped", skipped,
		"errors", result.Summary.Errors,
	)
}
