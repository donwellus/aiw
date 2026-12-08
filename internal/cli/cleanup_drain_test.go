package cli

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/cleanup"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/state"
)

type drainFixture struct {
	cfg         *config.Config
	dataDir     string
	pool        *runner.Pool
	worker      *cleanup.Worker
	exec        *control.Executor
	started     chan cleanup.Job
	release     chan struct{}
	releaseOnce sync.Once
}

func (f *drainFixture) unblock() {
	f.releaseOnce.Do(func() { close(f.release) })
}

func newDrainFixture(t *testing.T) *drainFixture {
	t.Helper()
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pool := runner.New(cfg, store, pipeline.New(cfg)).StartPool(ctx, 1, 0, nil, nil)
	started := make(chan cleanup.Job, 4)
	release := make(chan struct{})
	worker := cleanup.NewWorker(ctx, cfg, store, cleanup.State{}, logger, cleanup.WorkerOptions{
		Runner: func(ctx context.Context, st cleanup.State, job cleanup.Job) (*clean.Result, error) {
			started <- job
			<-release
			return &clean.Result{}, nil
		},
	})
	exec := control.NewExecutor(cfg, store, ops, nil, logger, nil, false)
	fixture := &drainFixture{
		cfg:     cfg,
		dataDir: cfg.DataDir(),
		pool:    pool,
		worker:  worker,
		exec:    exec,
		started: started,
		release: release,
	}
	t.Cleanup(func() {
		fixture.unblock()
		worker.Shutdown(context.Background())
		pool.Stop()
		pool.Wait()
	})
	return fixture
}

func TestWaitDrainWaitsCleanupInFlight(t *testing.T) {
	fixture := newDrainFixture(t)
	if err := draining.Write(fixture.dataDir, draining.State{Reason: "teste"}); err != nil {
		t.Fatal(err)
	}
	if !fixture.worker.EnqueueOnSuccess("run-1") {
		t.Fatal("enqueue")
	}
	<-fixture.started

	done := make(chan drainOutcome, 1)
	go func() {
		done <- waitDrain(context.Background(), fixture.dataDir, fixture.pool, fixture.worker, fixture.exec, 5*time.Millisecond)
	}()
	select {
	case outcome := <-done:
		t.Fatalf("waitDrain retornou com job em voo: %v", outcome)
	case <-time.After(30 * time.Millisecond):
	}
	fixture.unblock()
	select {
	case outcome := <-done:
		if outcome != drainCompleted {
			t.Fatalf("outcome = %v", outcome)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitDrain não concluiu")
	}
}

func TestWaitDrainAbortsAndReenablesCleanup(t *testing.T) {
	fixture := newDrainFixture(t)
	if err := draining.Write(fixture.dataDir, draining.State{Reason: "teste"}); err != nil {
		t.Fatal(err)
	}
	if !fixture.worker.EnqueueOnSuccess("run-1") {
		t.Fatal("enqueue")
	}
	<-fixture.started

	done := make(chan drainOutcome, 1)
	go func() {
		done <- waitDrain(context.Background(), fixture.dataDir, fixture.pool, fixture.worker, fixture.exec, 5*time.Millisecond)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for fixture.worker.Accepting() {
		if time.Now().After(deadline) {
			t.Fatal("waitDrain não chamou BeginDrain")
		}
		time.Sleep(time.Millisecond)
	}
	if err := draining.Clear(fixture.dataDir); err != nil {
		t.Fatal(err)
	}
	select {
	case outcome := <-done:
		if outcome != drainAborted {
			t.Fatalf("outcome = %v", outcome)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitDrain não abortou")
	}
	if !fixture.worker.Accepting() {
		t.Fatal("AbortDrain deveria reabilitar enqueues")
	}
}
