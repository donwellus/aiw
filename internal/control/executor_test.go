package control

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/telemetry"
)

func newTestExecutor(t *testing.T) (*Executor, *config.Config, *OperationStore, *telemetry.Recorder) {
	t.Helper()
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	recorder := telemetry.NewRecorder()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	executor := NewExecutor(cfg, store, ops, runner.New(cfg, store, pipeline.New(cfg)), logger, recorder, false)
	return executor, cfg, ops, recorder
}

func newConcurrencyExecutor(t *testing.T, controlWorkers int) (*Executor, *OperationStore) {
	t.Helper()
	cfg := testConfig(t)
	cfg.Defaults.ControlWorkers = controlWorkers
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(cfg, nil, ops, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, false)
	executor.poll = 5 * time.Millisecond
	executor.cancelPoll = 5 * time.Millisecond
	return executor, ops
}

func saveTestRun(t *testing.T, cfg *config.Config, runID, status string) *pipeline.RunState {
	t.Helper()
	run := &pipeline.RunState{
		ID:        runID,
		Task:      source.Task{Source: "folder", ExternalID: "task-" + runID, Title: runID},
		Source:    "folder",
		Status:    status,
		Stage:     "done",
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestExecutorPauseRetainsControlOperations(t *testing.T) {
	executor, cfg, ops, _ := newTestExecutor(t)
	actions := []struct {
		action string
		runID  string
	}{
		{ActionResume, "run-resume"},
		{ActionResumeAll, ""},
		{ActionRerun, "run-rerun"},
		{ActionRefine, "run-refine"},
		{ActionMerge, "run-merge"},
	}
	operations := make([]*Operation, 0, len(actions))
	for _, item := range actions {
		operation, err := ops.Enqueue(item.action, item.runID, nil)
		if err != nil {
			t.Fatal(err)
		}
		operations = append(operations, operation)
	}
	if err := pause.Set(cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}

	executor.tick(context.Background())

	for _, operation := range operations {
		stored, err := ops.Get(operation.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Status != StatusQueued {
			t.Fatalf("operação %s status = %s, esperado queued", stored.ID, stored.Status)
		}
		if stored.StartedAt != nil || stored.FinishedAt != nil {
			t.Fatalf("operação %s timestamps inesperados: %+v", stored.ID, stored)
		}
		if stored.Error != "" {
			t.Fatalf("operação %s com erro: %s", stored.ID, stored.Error)
		}
		if _, err := os.Stat(ops.claimPath(stored.ID)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("operação %s com claim: %v", stored.ID, err)
		}
	}
}

func TestExecutorUnpauseProcessesRetainedOperations(t *testing.T) {
	executor, cfg, ops, _ := newTestExecutor(t)
	saveTestRun(t, cfg, "run-done", "succeeded")
	operation, err := ops.Enqueue(ActionResume, "run-done", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pause.Set(cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}
	executor.tick(context.Background())
	stored, err := ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusQueued {
		t.Fatalf("status após pausa = %s, esperado queued", stored.Status)
	}

	if err := pause.Clear(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	executor.tick(context.Background())

	stored, err = ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status == StatusQueued {
		t.Fatalf("operação continuou queued após unpause: %+v", stored)
	}
	if stored.StartedAt == nil {
		t.Fatalf("operação liberada sem StartedAt: %+v", stored)
	}
}

func TestPauseDoesNotBlockCancelAndUnpause(t *testing.T) {
	_, cfg, _, _ := newTestExecutor(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	run := saveTestRun(t, cfg, "run-paused", "paused")
	marker := filepath.Join(cfg.RunsDir(), run.ID, pipeline.PauseMarker)
	if err := os.WriteFile(marker, []byte("manual\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pause.Set(cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}

	result, err := Cancel(context.Background(), cfg, store, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Canceled {
		t.Fatalf("run não cancelada: %+v", result)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker de pausa da run não removido: %v", err)
	}
	if !pause.Active(cfg.DataDir()) {
		t.Fatal("cancelamento removeu a pausa global")
	}

	unpause, err := Unpause(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if unpause.Paused || pause.Active(cfg.DataDir()) {
		t.Fatalf("pausa global ainda ativa: %+v", unpause)
	}
}

func TestExecutorPauseTelemetryTransitions(t *testing.T) {
	executor, cfg, ops, recorder := newTestExecutor(t)
	saveTestRun(t, cfg, "run-done", "succeeded")
	operation, err := ops.Enqueue(ActionResume, "run-done", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pause.Set(cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}
	executor.tick(context.Background())
	if err := pause.Clear(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	executor.tick(context.Background())

	paused := findTrace(recorder.Traces(), "control.paused")
	resumed := findTrace(recorder.Traces(), "control.resumed")
	if paused == nil || resumed == nil {
		t.Fatalf("traces ausentes: paused=%v resumed=%v", paused, resumed)
	}
	checkTraceEvent(t, paused, "control.paused", operation.ID, RetainedReason)
	checkTraceEvent(t, resumed, "control.resumed", operation.ID, ReleasedReason)
}

func findTrace(traces []*telemetry.RecordedTrace, name string) *telemetry.RecordedTrace {
	for _, trace := range traces {
		if trace.Info.Name == name {
			return trace
		}
	}
	return nil
}

func checkTraceEvent(t *testing.T, trace *telemetry.RecordedTrace, name, operationID, reason string) {
	t.Helper()
	if !trace.Ended {
		t.Fatalf("trace %s não finalizado", name)
	}
	for _, event := range trace.Events {
		if event.Name != name {
			continue
		}
		if event.Meta["operation_id"] != operationID {
			t.Fatalf("%s operation_id = %v, esperado %s", name, event.Meta["operation_id"], operationID)
		}
		if event.Meta["action"] != ActionResume {
			t.Fatalf("%s action = %v", name, event.Meta["action"])
		}
		if event.Meta["status"] != StatusQueued {
			t.Fatalf("%s status = %v, esperado queued", name, event.Meta["status"])
		}
		if event.Meta["reason"] != reason {
			t.Fatalf("%s reason = %v, esperado %s", name, event.Meta["reason"], reason)
		}
		return
	}
	t.Fatalf("trace %s sem evento %s: %+v", name, name, trace.Events)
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
	executor, ops := newConcurrencyExecutor(t, 3)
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
	executor, ops := newConcurrencyExecutor(t, 3)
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
	executor, ops := newConcurrencyExecutor(t, 2)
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
	executor, ops := newConcurrencyExecutor(t, 2)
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
	executor, ops := newConcurrencyExecutor(t, 1)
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

func TestExecutorDoesNotClaimWhileDraining(t *testing.T) {
	executor, cfg, ops, _ := newTestExecutor(t)
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		return map[string]any{}, nil
	}
	operation, err := ops.Enqueue(ActionResume, "run-drain", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := draining.Write(cfg.DataDir(), draining.State{PID: 1, Reason: "stop"}); err != nil {
		t.Fatal(err)
	}
	executor.tick(context.Background())
	stored, err := ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusQueued {
		t.Fatalf("operação não deveria ser claimada durante draining: %+v", stored)
	}
	if err := draining.Clear(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	executor.tick(context.Background())
	stored, err = ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status == StatusQueued {
		t.Fatalf("operação deveria ser claimada após limpar draining: %+v", stored)
	}
}

func TestExecutorBeginDrainBlocksNewClaims(t *testing.T) {
	executor, _, ops, _ := newTestExecutor(t)
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		return map[string]any{}, nil
	}
	if !executor.BeginDrain() {
		t.Fatal("BeginDrain deveria confirmar drain sem operações ativas")
	}
	operation, err := ops.Enqueue(ActionResume, "run-begin-drain", nil)
	if err != nil {
		t.Fatal(err)
	}
	executor.tick(context.Background())
	stored, err := ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusQueued {
		t.Fatalf("operação não deveria ser claimada após BeginDrain: %+v", stored)
	}
	executor.AbortDrain()
	executor.tick(context.Background())
	stored, err = ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status == StatusQueued {
		t.Fatalf("operação deveria ser claimada após AbortDrain: %+v", stored)
	}
}

func TestExecutorBeginDrainWaitsActive(t *testing.T) {
	executor, _, ops, _ := newTestExecutor(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		started <- struct{}{}
		<-release
		return map[string]any{}, nil
	}
	if _, err := ops.Enqueue(ActionResume, "run-begin-active", nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.tick(context.Background())
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("operação não iniciou")
	}
	if executor.BeginDrain() {
		t.Fatal("BeginDrain não deveria confirmar drain com operação ativa")
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("tick não retornou")
	}
	if !executor.BeginDrain() {
		t.Fatal("BeginDrain deveria confirmar drain após operação concluir")
	}
}

func TestExecutorActiveTracksRunning(t *testing.T) {
	executor, _, ops, _ := newTestExecutor(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		started <- struct{}{}
		<-release
		return map[string]any{}, nil
	}
	if _, err := ops.Enqueue(ActionResume, "run-active", nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.tick(context.Background())
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("operação não iniciou")
	}
	if got := executor.Active(); got != 1 {
		t.Fatalf("Active = %d, quer 1", got)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("tick não retornou")
	}
	if got := executor.Active(); got != 0 {
		t.Fatalf("Active = %d, quer 0", got)
	}
}
