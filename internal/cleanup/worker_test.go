package cleanup

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/clean"
)

func waitIdle(t *testing.T, worker *Worker) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if worker.Idle() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("worker não ficou idle")
}

func waitBeginDrain(t *testing.T, worker *Worker) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if worker.BeginDrain() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("BeginDrain não concluiu")
}

func TestWorkerCoalescesPendingSweeps(t *testing.T) {
	started := make(chan Job, 8)
	release := make(chan struct{})
	runner := func(ctx context.Context, st State, job Job) (*clean.Result, error) {
		started <- job
		<-release
		return &clean.Result{}, nil
	}
	worker := NewWorker(context.Background(), nil, nil, State{}, nil, WorkerOptions{Runner: runner})
	defer worker.Shutdown(context.Background())

	for i := 0; i < 3; i++ {
		if !worker.EnqueueSweep() {
			t.Fatal("sweep deveria enfileirar/coalescer")
		}
	}
	job := <-started
	if job.Kind != JobSweep {
		t.Fatalf("job inesperado: %+v", job)
	}
	select {
	case extra := <-started:
		t.Fatalf("sweep duplicado iniciou: %+v", extra)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	waitIdle(t, worker)

	if !worker.EnqueueSweep() {
		t.Fatal("novo sweep deveria ser aceito após o primeiro terminar")
	}
	if next := <-started; next.Kind != JobSweep {
		t.Fatalf("job inesperado: %+v", next)
	}
	waitIdle(t, worker)
}

func TestWorkerCoalescesActiveSweep(t *testing.T) {
	started := make(chan Job, 8)
	release := make(chan struct{})
	runner := func(ctx context.Context, st State, job Job) (*clean.Result, error) {
		started <- job
		<-release
		return &clean.Result{}, nil
	}
	worker := NewWorker(context.Background(), nil, nil, State{}, nil, WorkerOptions{Runner: runner})
	defer worker.Shutdown(context.Background())

	if !worker.EnqueueSweep() {
		t.Fatal("sweep deveria enfileirar")
	}
	<-started
	if !worker.EnqueueSweep() {
		t.Fatal("sweep ativo deveria coalescer")
	}
	select {
	case extra := <-started:
		t.Fatalf("sweep duplicado iniciou: %+v", extra)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	waitIdle(t, worker)

	if !worker.EnqueueSweep() {
		t.Fatal("novo sweep deveria ser aceito")
	}
	<-started
	waitIdle(t, worker)
}

func TestWorkerBeginDrainFreezesPendingAndWaitsRunning(t *testing.T) {
	started := make(chan Job, 8)
	release := make(chan struct{})
	runner := func(ctx context.Context, st State, job Job) (*clean.Result, error) {
		started <- job
		<-release
		return &clean.Result{}, nil
	}
	worker := NewWorker(context.Background(), nil, nil, State{}, nil, WorkerOptions{Runner: runner})
	defer worker.Shutdown(context.Background())

	if !worker.EnqueueOnSuccess("run-1") {
		t.Fatal("enqueue r1")
	}
	<-started
	if !worker.EnqueueOnSuccess("run-2") {
		t.Fatal("enqueue r2")
	}
	if worker.BeginDrain() {
		t.Fatal("BeginDrain com job em voo deveria devolver false")
	}
	select {
	case extra := <-started:
		t.Fatalf("pendente não deveria iniciar durante drain: %+v", extra)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	waitBeginDrain(t, worker)
	worker.DiscardPending()
	if !worker.Idle() {
		t.Fatal("worker deveria estar idle após descartar pendentes")
	}
}

func TestWorkerAbortDrainResumesPending(t *testing.T) {
	started := make(chan Job, 8)
	release := make(chan struct{})
	runner := func(ctx context.Context, st State, job Job) (*clean.Result, error) {
		started <- job
		<-release
		return &clean.Result{}, nil
	}
	worker := NewWorker(context.Background(), nil, nil, State{}, nil, WorkerOptions{Runner: runner})
	defer worker.Shutdown(context.Background())

	worker.EnqueueOnSuccess("run-1")
	<-started
	worker.EnqueueOnSuccess("run-2")
	worker.BeginDrain()
	close(release)
	waitBeginDrain(t, worker)
	worker.AbortDrain()

	job := <-started
	if job.RunID != "run-2" {
		t.Fatalf("job inesperado após abort: %+v", job)
	}
	waitIdle(t, worker)
}

func TestWorkerShutdownProcessesPendingWithLiveContext(t *testing.T) {
	baseCtx, cancelBase := context.WithCancel(context.Background())
	started := make(chan string, 4)
	releaseFirst := make(chan struct{})
	ctxErr := make(chan error, 1)
	blockedState := make(chan bool, 1)
	var paused atomic.Bool

	runner := func(ctx context.Context, st State, job Job) (*clean.Result, error) {
		if job.RunID == "run-1" {
			started <- job.RunID
			<-releaseFirst
			return &clean.Result{}, nil
		}
		started <- job.RunID
		ctxErr <- ctx.Err()
		blocked, _ := st.Blocked()
		blockedState <- blocked
		return &clean.Result{}, nil
	}
	worker := NewWorker(baseCtx, nil, nil, State{Paused: func() bool { return paused.Load() }}, nil, WorkerOptions{
		Runner:          runner,
		ShutdownTimeout: time.Second,
	})

	if !worker.EnqueueOnSuccess("run-1") {
		t.Fatal("enqueue run-1")
	}
	<-started
	if !worker.EnqueueOnSuccess("run-2") {
		t.Fatal("enqueue run-2")
	}
	paused.Store(true)
	worker.BeginDrain()
	cancelBase()

	shutdownDone := make(chan struct{})
	go func() {
		worker.Shutdown(context.Background())
		close(shutdownDone)
	}()
	waitShuttingDown(t, worker)
	close(releaseFirst)

	if job := <-started; job != "run-2" {
		t.Fatalf("job inesperado: %s", job)
	}
	if err := <-ctxErr; err != nil {
		t.Fatalf("pendente deveria rodar com contexto vivo: %v", err)
	}
	if blocked := <-blockedState; blocked {
		t.Fatal("pendente no shutdown deveria ignorar pausa/drain")
	}
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown não concluiu")
	}
}

func TestWorkerShutdownDiscardsPendingSweep(t *testing.T) {
	started := make(chan Job, 8)
	release := make(chan struct{})
	runner := func(ctx context.Context, st State, job Job) (*clean.Result, error) {
		started <- job
		<-release
		return &clean.Result{}, nil
	}
	worker := NewWorker(context.Background(), nil, nil, State{}, nil, WorkerOptions{Runner: runner})
	worker.EnqueueOnSuccess("run-1")
	<-started
	worker.EnqueueSweep()
	worker.BeginDrain()

	shutdownDone := make(chan struct{})
	go func() {
		worker.Shutdown(context.Background())
		close(shutdownDone)
	}()
	close(release)
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown não concluiu")
	}
	select {
	case extra := <-started:
		t.Fatalf("sweep pendente não deveria executar: %+v", extra)
	default:
	}
}

func TestWorkerShutdownForcedDiscardsPending(t *testing.T) {
	started := make(chan Job, 8)
	release := make(chan struct{})
	runner := func(ctx context.Context, st State, job Job) (*clean.Result, error) {
		started <- job
		<-release
		return &clean.Result{}, nil
	}
	worker := NewWorker(context.Background(), nil, nil, State{}, nil, WorkerOptions{
		Runner:          runner,
		ShutdownTimeout: time.Second,
	})
	worker.EnqueueOnSuccess("run-1")
	<-started
	worker.EnqueueOnSuccess("run-2")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	shutdownDone := make(chan struct{})
	go func() {
		worker.Shutdown(ctx)
		close(shutdownDone)
	}()
	waitShuttingDown(t, worker)
	close(release)
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown forçado não concluiu")
	}
	select {
	case extra := <-started:
		t.Fatalf("pendente não deveria executar no shutdown forçado: %+v", extra)
	default:
	}
}

// O caminho forçado precisa acordar o loop parado em cond.Wait mesmo sem job
// em voo. Sem o broadcast, Shutdown esperaria o ShutdownTimeout inteiro.
func TestWorkerShutdownForcedWakesIdleLoop(t *testing.T) {
	var calls atomic.Int32
	worker := NewWorker(context.Background(), nil, nil, State{}, nil, WorkerOptions{
		Runner: func(context.Context, State, Job) (*clean.Result, error) {
			calls.Add(1)
			return &clean.Result{}, nil
		},
		ShutdownTimeout: 5 * time.Second,
	})
	worker.BeginDrain()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		worker.Shutdown(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("Shutdown forçado ficou bloqueado sem job em execução")
	}
	if calls.Load() != 0 {
		t.Fatalf("nenhum job deveria executar: %d", calls.Load())
	}
}

// Pendentes congelados por BeginDrain também não podem segurar o Shutdown
// forçado: são descartados e o loop precisa acordar para encerrar.
func TestWorkerShutdownForcedWakesFrozenPending(t *testing.T) {
	started := make(chan Job, 8)
	release := make(chan struct{})
	runner := func(ctx context.Context, st State, job Job) (*clean.Result, error) {
		started <- job
		if job.RunID == "run-1" {
			<-release
		}
		return &clean.Result{}, nil
	}
	worker := NewWorker(context.Background(), nil, nil, State{}, nil, WorkerOptions{
		Runner:          runner,
		ShutdownTimeout: 5 * time.Second,
	})
	if !worker.EnqueueOnSuccess("run-1") {
		t.Fatal("enqueue run-1")
	}
	<-started
	if !worker.EnqueueOnSuccess("run-2") {
		t.Fatal("enqueue run-2")
	}
	worker.BeginDrain()
	close(release)
	waitBeginDrain(t, worker)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		worker.Shutdown(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("Shutdown forçado ficou bloqueado com pendente congelado")
	}
	select {
	case extra := <-started:
		t.Fatalf("pendente não deveria executar no shutdown forçado: %+v", extra)
	default:
	}
}

func TestWorkerContinuesAfterJobError(t *testing.T) {
	started := make(chan Job, 8)
	var calls atomic.Int32
	runner := func(ctx context.Context, st State, job Job) (*clean.Result, error) {
		started <- job
		if calls.Add(1) == 1 {
			return nil, errors.New("falha simulada")
		}
		return &clean.Result{}, nil
	}
	worker := NewWorker(context.Background(), nil, nil, State{}, nil, WorkerOptions{Runner: runner})
	defer worker.Shutdown(context.Background())

	worker.EnqueueSweep()
	<-started
	waitIdle(t, worker)
	worker.EnqueueSweep()
	<-started
	waitIdle(t, worker)
	if calls.Load() != 2 {
		t.Fatalf("jobs = %d", calls.Load())
	}
}

func TestWorkerRejectsEnqueueWhenDrainingOrShutdown(t *testing.T) {
	worker := NewWorker(context.Background(), nil, nil, State{}, nil, WorkerOptions{
		Runner: func(context.Context, State, Job) (*clean.Result, error) {
			return &clean.Result{}, nil
		},
	})
	worker.BeginDrain()
	if worker.EnqueueOnSuccess("run-1") {
		t.Fatal("enqueue deveria falhar durante drain")
	}
	if worker.EnqueueSweep() {
		t.Fatal("sweep deveria falhar durante drain")
	}
	worker.AbortDrain()
	if !worker.EnqueueOnSuccess("run-1") {
		t.Fatal("enqueue deveria voltar após abort")
	}
	worker.Shutdown(context.Background())
	if worker.EnqueueOnSuccess("run-2") {
		t.Fatal("enqueue deveria falhar após shutdown")
	}
}

func waitShuttingDown(t *testing.T, worker *Worker) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if worker.ShuttingDown() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("shutdown não iniciou")
}
