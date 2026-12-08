package cli

import (
	"context"
	"io"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/cleanup"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/runner"
)

func cleanupTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newCleanupRuntimeConfig(t *testing.T, enabled bool, interval time.Duration) *config.Config {
	t.Helper()
	onSuccess := true
	d := config.Duration(interval)
	return &config.Config{
		Root: t.TempDir(),
		Cleanup: config.CleanupConfig{
			Enabled:   enabled,
			OnSuccess: &onSuccess,
			Interval:  &d,
		},
	}
}

func waitRuntimeIdle(t *testing.T, runtime *cleanupRuntime) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.Idle() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("runtime não ficou idle")
}

func TestCleanupRuntimeHandleOutcomeEnqueuesSucceeded(t *testing.T) {
	cfg := newCleanupRuntimeConfig(t, true, 10*time.Minute)
	started := make(chan cleanup.Job, 4)
	runtime := newCleanupRuntime(context.Background(), cfg, nil, nil, cleanupTestLogger(), time.Second, cleanup.WorkerOptions{
		Runner: func(ctx context.Context, st cleanup.State, job cleanup.Job) (*clean.Result, error) {
			started <- job
			return &clean.Result{}, nil
		},
	})
	defer runtime.Shutdown(context.Background())

	runtime.HandleOutcome(runner.Outcome{Status: "succeeded", RunID: "run-1"})
	job := <-started
	if job.Kind != cleanup.JobOnSuccess || job.RunID != "run-1" {
		t.Fatalf("job inesperado: %+v", job)
	}
	waitRuntimeIdle(t, runtime)

	for _, outcome := range []runner.Outcome{
		{Status: "failed", RunID: "run-2"},
		{Status: "paused", RunID: "run-3"},
		{Status: "succeeded", RunID: ""},
	} {
		runtime.HandleOutcome(outcome)
	}
	select {
	case job := <-started:
		t.Fatalf("outcome não elegível enfileirou: %+v", job)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestCleanupRuntimeHandleOutcomeSkipsPausedAndDraining(t *testing.T) {
	cfg := newCleanupRuntimeConfig(t, true, 10*time.Minute)
	started := make(chan cleanup.Job, 4)
	runtime := newCleanupRuntime(context.Background(), cfg, nil, nil, cleanupTestLogger(), time.Second, cleanup.WorkerOptions{
		Runner: func(ctx context.Context, st cleanup.State, job cleanup.Job) (*clean.Result, error) {
			started <- job
			return &clean.Result{}, nil
		},
	})
	defer runtime.Shutdown(context.Background())

	if err := pause.Set(cfg.DataDir(), "teste"); err != nil {
		t.Fatal(err)
	}
	runtime.HandleOutcome(runner.Outcome{Status: "succeeded", RunID: "run-paused"})
	select {
	case job := <-started:
		t.Fatalf("pausa não deveria enfileirar: %+v", job)
	case <-time.After(20 * time.Millisecond):
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok || record.Reason == "" || record.Trigger != "on_success" {
		t.Fatalf("skip de pausa não registrado: %+v", record)
	}

	if err := pause.Clear(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	if err := draining.Write(cfg.DataDir(), draining.State{Reason: "teste"}); err != nil {
		t.Fatal(err)
	}
	runtime.HandleOutcome(runner.Outcome{Status: "succeeded", RunID: "run-draining"})
	select {
	case job := <-started:
		t.Fatalf("drain não deveria enfileirar: %+v", job)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestCleanupRuntimeHandleOutcomeIsNonBlocking(t *testing.T) {
	cfg := newCleanupRuntimeConfig(t, true, 10*time.Minute)
	release := make(chan struct{})
	started := make(chan cleanup.Job, 4)
	runtime := newCleanupRuntime(context.Background(), cfg, nil, nil, cleanupTestLogger(), time.Second, cleanup.WorkerOptions{
		QueueSize: 1,
		Runner: func(ctx context.Context, st cleanup.State, job cleanup.Job) (*clean.Result, error) {
			started <- job
			<-release
			return &clean.Result{}, nil
		},
	})
	defer runtime.Shutdown(context.Background())

	runtime.HandleOutcome(runner.Outcome{Status: "succeeded", RunID: "run-1"})
	<-started
	done := make(chan struct{})
	go func() {
		for i := 0; i < 50; i++ {
			runtime.HandleOutcome(runner.Outcome{Status: "succeeded", RunID: "run-flood"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("callback bloqueou no enqueue")
	}
	close(release)
	waitRuntimeIdle(t, runtime)
}

func TestCleanupRuntimeSweepLoopTicks(t *testing.T) {
	cfg := newCleanupRuntimeConfig(t, true, 10*time.Minute)
	started := make(chan cleanup.Job, 4)
	release := make(chan struct{})
	runtime := newCleanupRuntime(context.Background(), cfg, nil, nil, cleanupTestLogger(), time.Second, cleanup.WorkerOptions{
		Runner: func(ctx context.Context, st cleanup.State, job cleanup.Job) (*clean.Result, error) {
			started <- job
			<-release
			return &clean.Result{}, nil
		},
	})
	defer runtime.Shutdown(context.Background())

	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runtime.SweepLoop(ctx, ticks)

	ticks <- time.Now()
	if job := <-started; job.Kind != cleanup.JobSweep {
		t.Fatalf("job inesperado: %+v", job)
	}
	ticks <- time.Now()
	select {
	case job := <-started:
		t.Fatalf("sweep ativo deveria coalescer: %+v", job)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	waitRuntimeIdle(t, runtime)
}

func TestCleanupRuntimeSweepLoopSkipsPausedAndDraining(t *testing.T) {
	cfg := newCleanupRuntimeConfig(t, true, 10*time.Minute)
	started := make(chan cleanup.Job, 4)
	runtime := newCleanupRuntime(context.Background(), cfg, nil, nil, cleanupTestLogger(), time.Second, cleanup.WorkerOptions{
		Runner: func(ctx context.Context, st cleanup.State, job cleanup.Job) (*clean.Result, error) {
			started <- job
			return &clean.Result{}, nil
		},
	})
	defer runtime.Shutdown(context.Background())

	if err := pause.Set(cfg.DataDir(), "teste"); err != nil {
		t.Fatal(err)
	}
	if runtime.SweepTick() {
		t.Fatal("tick com pausa não deveria enfileirar")
	}
	select {
	case job := <-started:
		t.Fatalf("sweep executou durante pausa: %+v", job)
	case <-time.After(20 * time.Millisecond):
	}
	if err := pause.Clear(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	if err := draining.Write(cfg.DataDir(), draining.State{Reason: "teste"}); err != nil {
		t.Fatal(err)
	}
	if runtime.SweepTick() {
		t.Fatal("tick com drain não deveria enfileirar")
	}
}

func TestCleanupRuntimeShutdownProcessesOncePending(t *testing.T) {
	cfg := newCleanupRuntimeConfig(t, true, 10*time.Minute)
	started := make(chan cleanup.Job, 4)
	runtime := newCleanupRuntime(context.Background(), cfg, nil, nil, cleanupTestLogger(), time.Second, cleanup.WorkerOptions{
		Runner: func(ctx context.Context, st cleanup.State, job cleanup.Job) (*clean.Result, error) {
			started <- job
			return &clean.Result{}, nil
		},
	})
	runtime.HandleOutcome(runner.Outcome{Status: "succeeded", RunID: "run-once"})
	runtime.Shutdown(context.Background())
	select {
	case job := <-started:
		if job.RunID != "run-once" {
			t.Fatalf("job inesperado: %+v", job)
		}
	default:
		t.Fatal("shutdown deveria processar on_success pendente")
	}
	if runtime.Enabled() == false {
		t.Fatal("enabled deveria permanecer true para leitura")
	}
}

func TestCleanupRuntimeShutdownAfterLocalDrain(t *testing.T) {
	cfg := newCleanupRuntimeConfig(t, true, 10*time.Minute)
	started := make(chan cleanup.Job, 4)
	release := make(chan struct{})
	ctxErr := make(chan error, 1)
	var localDrain atomic.Bool
	localDrain.Store(true)
	runtime := newCleanupRuntime(context.Background(), cfg, nil, localDrain.Load, cleanupTestLogger(), time.Second, cleanup.WorkerOptions{
		Runner: func(ctx context.Context, st cleanup.State, job cleanup.Job) (*clean.Result, error) {
			started <- job
			if job.RunID == "run-1" {
				<-release
				return &clean.Result{}, nil
			}
			ctxErr <- ctx.Err()
			return &clean.Result{}, nil
		},
	})

	// Estado livre é necessário para aceitar os jobs antes do drain.
	localDrain.Store(false)
	runtime.state = cleanup.State{
		Draining: func() bool {
			return localDrain.Load() || draining.Active(cfg.DataDir())
		},
	}
	runtime.HandleOutcome(runner.Outcome{Status: "succeeded", RunID: "run-1"})
	<-started
	runtime.HandleOutcome(runner.Outcome{Status: "succeeded", RunID: "run-2"})
	localDrain.Store(true)
	runtime.BeginDrain()

	shutdownDone := make(chan struct{})
	go func() {
		runtime.Shutdown(context.Background())
		close(shutdownDone)
	}()
	close(release)
	job := <-started
	if job.RunID != "run-2" {
		t.Fatalf("job inesperado: %+v", job)
	}
	if err := <-ctxErr; err != nil {
		t.Fatalf("shutdown deveria usar contexto vivo: %v", err)
	}
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown não concluiu")
	}
}

func TestCleanupFailureNonFatal(t *testing.T) {
	cfg := newCleanupRuntimeConfig(t, true, 10*time.Minute)
	var calls atomic.Int32
	runtime := newCleanupRuntime(context.Background(), cfg, nil, nil, cleanupTestLogger(), time.Second, cleanup.WorkerOptions{
		Runner: func(ctx context.Context, st cleanup.State, job cleanup.Job) (*clean.Result, error) {
			if calls.Add(1) == 1 {
				return nil, io.ErrUnexpectedEOF
			}
			return &clean.Result{}, nil
		},
	})
	defer runtime.Shutdown(context.Background())

	runtime.HandleOutcome(runner.Outcome{Status: "succeeded", RunID: "run-fail"})
	waitRuntimeIdle(t, runtime)
	runtime.HandleOutcome(runner.Outcome{Status: "succeeded", RunID: "run-ok"})
	waitRuntimeIdle(t, runtime)
	if calls.Load() != 2 {
		t.Fatalf("worker parou após erro: %d", calls.Load())
	}
}

func TestCleanupRuntimeSweepDisabledWithoutEnabled(t *testing.T) {
	cfg := newCleanupRuntimeConfig(t, false, 10*time.Minute)
	runtime := newCleanupRuntime(context.Background(), cfg, nil, nil, cleanupTestLogger(), time.Second, cleanup.WorkerOptions{
		Runner: func(context.Context, cleanup.State, cleanup.Job) (*clean.Result, error) {
			return &clean.Result{}, nil
		},
	})
	defer runtime.Shutdown(context.Background())
	if runtime.Enabled() || runtime.SweepEnabled() {
		t.Fatal("automação desligada")
	}
	if runtime.SweepTick() {
		t.Fatal("tick não deveria enfileirar")
	}
	if _, err := os.Stat(cfg.DataDir() + "/control/cleanup.json"); !os.IsNotExist(err) {
		t.Fatalf("arquivo criado com enabled=false: %v", err)
	}
}
