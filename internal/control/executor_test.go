package control

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

func newTestExecutor(t *testing.T, controlWorkers int) (*Executor, *OperationStore) {
	t.Helper()
	cfg := testConfig(t)
	cfg.Defaults.ControlWorkers = controlWorkers
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(cfg, nil, ops, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	executor.poll = 5 * time.Millisecond
	executor.cancelPoll = 5 * time.Millisecond
	return executor, ops
}

func waitClosed(t *testing.T, ch <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal(message)
	}
}

func TestExecutorRunsDistinctRunsConcurrently(t *testing.T) {
	executor, ops := newTestExecutor(t, 3)
	opA, err := ops.Enqueue(ActionResume, "run-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	opB, err := ops.Enqueue(ActionResume, "run-b", nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 4)
	release := make(chan struct{})
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		started <- operation.RunID
		select {
		case <-release:
			return map[string]any{"run_id": operation.RunID}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.Run(ctx)
	}()

	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case runID := <-started:
			seen[runID] = true
		case <-time.After(3 * time.Second):
			t.Fatal("timeout aguardando execuções concorrentes")
		}
	}
	if !seen["run-a"] || !seen["run-b"] {
		t.Fatalf("execuções = %+v, esperado run-a e run-b", seen)
	}
	for _, op := range []*Operation{opA, opB} {
		current, err := ops.Get(op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status != StatusRunning {
			t.Fatalf("operação %s deveria estar running: %s", op.ID, current.Status)
		}
	}
	close(release)
	cancel()
	waitClosed(t, done, "executor não retornou")
}

func TestExecutorSerializesSameRun(t *testing.T) {
	executor, ops := newTestExecutor(t, 3)
	first, err := ops.Enqueue(ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	second, err := ops.Enqueue(ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 4)
	releaseFirst := make(chan struct{})
	releaseSecond := make(chan struct{})
	var calls atomic.Int32
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		started <- operation.ID
		release := releaseSecond
		if calls.Add(1) == 1 {
			release = releaseFirst
		}
		select {
		case <-release:
			return map[string]any{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.Run(ctx)
	}()

	select {
	case id := <-started:
		if id != first.ID {
			t.Fatalf("primeira execução = %s, esperado %s", id, first.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout aguardando primeira execução")
	}
	time.Sleep(100 * time.Millisecond)
	current, err := ops.Get(second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != StatusQueued {
		t.Fatalf("segunda operação da mesma run deveria permanecer queued: %s", current.Status)
	}
	close(releaseFirst)
	select {
	case id := <-started:
		if id != second.ID {
			t.Fatalf("segunda execução = %s, esperado %s", id, second.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout aguardando segunda execução")
	}
	close(releaseSecond)
	cancel()
	waitClosed(t, done, "executor não retornou")
}

func TestExecutorRespectsControlWorkersLimit(t *testing.T) {
	executor, ops := newTestExecutor(t, 2)
	for i := 0; i < 4; i++ {
		if _, err := ops.Enqueue(ActionResume, "run-limit-"+string(rune('a'+i)), nil); err != nil {
			t.Fatal(err)
		}
	}
	started := make(chan string, 8)
	release := make(chan struct{})
	var active, peak atomic.Int32
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		current := active.Add(1)
		for {
			observed := peak.Load()
			if current <= observed || peak.CompareAndSwap(observed, current) {
				break
			}
		}
		started <- operation.RunID
		select {
		case <-release:
		case <-ctx.Done():
		}
		active.Add(-1)
		return map[string]any{}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.Run(ctx)
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("timeout aguardando execuções")
		}
	}
	select {
	case <-started:
		t.Fatal("mais de control_workers executaram simultaneamente")
	case <-time.After(100 * time.Millisecond):
	}
	if got := peak.Load(); got > 2 {
		t.Fatalf("pico de execuções = %d, esperado <= 2", got)
	}
	cancel()
	waitClosed(t, done, "executor não retornou")
}

func TestExecutorCancellationReleasesLease(t *testing.T) {
	executor, ops := newTestExecutor(t, 2)
	operation, err := ops.Enqueue(ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.Run(ctx)
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout aguardando início")
	}
	if _, err := ops.Cancel(operation.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		current, err := ops.Get(operation.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == StatusCanceled {
			if current.FinishedAt == nil {
				t.Fatal("FinishedAt ausente em operação cancelada")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("operação não foi cancelada: %s", current.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	waitClosed(t, done, "executor não retornou")

	acquired, err := ops.AcquireLease("run-1")
	if err != nil {
		t.Fatal(err)
	}
	if !acquired {
		t.Fatal("lease da run deveria ter sido liberado após o cancelamento")
	}
	ops.ReleaseLease("run-1")
}

func TestExecutorFIFOWithBlockedRun(t *testing.T) {
	executor, ops := newTestExecutor(t, 1)
	if acquired, err := ops.AcquireLease("run-locked"); err != nil || !acquired {
		t.Fatalf("lease run-locked: %v %v", acquired, err)
	}
	defer ops.ReleaseLease("run-locked")
	_, err := ops.Enqueue(ActionResume, "run-locked", nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	oldOp, err := ops.Enqueue(ActionResume, "run-old", nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	newOp, err := ops.Enqueue(ActionResume, "run-new", nil)
	if err != nil {
		t.Fatal(err)
	}
	order := make(chan string, 4)
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		order <- operation.ID
		return map[string]any{}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.Run(ctx)
	}()

	var got []string
	for i := 0; i < 2; i++ {
		select {
		case id := <-order:
			got = append(got, id)
		case <-time.After(3 * time.Second):
			t.Fatalf("timeout aguardando execuções (obtidas: %v)", got)
		}
	}
	if got[0] != oldOp.ID || got[1] != newOp.ID {
		t.Fatalf("ordem FIFO = %v, esperado [%s %s]", got, oldOp.ID, newOp.ID)
	}
	cancel()
	waitClosed(t, done, "executor não retornou")
}
