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
	executor := NewExecutor(cfg, store, ops, runner.New(cfg, store, pipeline.New(cfg)), logger, recorder, nil)
	return executor, cfg, ops, recorder
}

func newConcurrencyExecutor(t *testing.T, controlWorkers int) (*Executor, *OperationStore) {
	t.Helper()
	cfg := testConfig(t)
	cfg.Defaults.ControlWorkers = controlWorkers
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(cfg, store, ops, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
	executor.poll = 5 * time.Millisecond
	executor.cancelPoll = 5 * time.Millisecond
	return executor, ops
}

func seedResumeCandidates(t *testing.T, executor *Executor, records ...state.TaskRecord) {
	t.Helper()
	for _, record := range records {
		if err := executor.store.Put(record); err != nil {
			t.Fatal(err)
		}
	}
}

func resumeAllCandidates() []state.TaskRecord {
	return []state.TaskRecord{
		{Source: "folder", ID: "a", Status: "paused", RunID: "run-a"},
		{Source: "folder", ID: "b", Status: "todo", RunID: "run-b"},
		{Source: "folder", ID: "c", Status: "waiting_network", RunID: "run-c"},
		{Source: "folder", ID: "d", Status: "blocked", RunID: "run-blocked"},
	}
}

func childOperations(t *testing.T, ops *OperationStore, parentID string) []Operation {
	t.Helper()
	operations, err := ops.List(0)
	if err != nil {
		t.Fatal(err)
	}
	children := make([]Operation, 0)
	for _, operation := range operations {
		if operation.ID == parentID || operation.Action != ActionResume {
			continue
		}
		children = append(children, operation)
	}
	return children
}

func waitOperationStatus(t *testing.T, ops *OperationStore, id, status string) *Operation {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		operation, err := ops.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if operation.Status == status {
			return operation
		}
		if time.Now().After(deadline) {
			t.Fatalf("operação %s não atingiu %s: %s", id, status, operation.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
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

func TestResumeAllEnqueuesChildResumeOperations(t *testing.T) {
	executor, ops := newConcurrencyExecutor(t, 3)
	seedResumeCandidates(t, executor, resumeAllCandidates()...)
	parent, err := ops.Enqueue(ActionResumeAll, "", map[string]any{"auto": true, "budget_usd": 12.5})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := ops.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != parent.ID {
		t.Fatalf("claim do pai = %+v %v", claimed, err)
	}
	if executor.runner != nil {
		t.Fatal("o executor de fan-out não deve ter runner real")
	}
	executor.execute(context.Background(), claimed)

	stored, err := ops.Get(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusSucceeded {
		t.Fatalf("pai = %s, esperado succeeded: %+v", stored.Status, stored)
	}
	if count, _ := stored.Result["count"].(float64); count != 3 {
		t.Fatalf("count = %v, esperado 3", stored.Result["count"])
	}
	runs, ok := stored.Result["runs"].([]any)
	if !ok || len(runs) != 3 {
		t.Fatalf("runs = %#v", stored.Result["runs"])
	}
	children := childOperations(t, ops, parent.ID)
	if len(children) != 3 {
		t.Fatalf("filhas = %d, esperado 3: %+v", len(children), children)
	}
	byID := map[string]Operation{}
	for _, child := range children {
		byID[child.ID] = child
	}
	wantRuns := []string{"run-a", "run-b", "run-c"}
	for i, raw := range runs {
		entry, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("runs[%d] inesperada: %#v", i, raw)
		}
		if entry["run_id"] != wantRuns[i] {
			t.Fatalf("runs[%d].run_id = %v, esperado %s", i, entry["run_id"], wantRuns[i])
		}
		if entry["status"] != resumeAllStatusEnqueued {
			t.Fatalf("runs[%d].status = %v", i, entry["status"])
		}
		operationID, _ := entry["operation_id"].(string)
		child, found := byID[operationID]
		if !found {
			t.Fatalf("runs[%d].operation_id = %q sem filha correspondente", i, operationID)
		}
		if child.RunID != wantRuns[i] {
			t.Fatalf("filha %s run_id = %s, esperado %s", child.ID, child.RunID, wantRuns[i])
		}
		if child.Args["auto"] != true {
			t.Fatalf("filha %s auto = %v", child.ID, child.Args["auto"])
		}
		if child.Args["budget_usd"] != 12.5 {
			t.Fatalf("filha %s budget_usd = %v", child.ID, child.Args["budget_usd"])
		}
	}
	for _, child := range children {
		if child.RunID == "run-blocked" {
			t.Fatalf("run blocked não deveria gerar filha: %+v", child)
		}
	}
}

func TestResumeAllChildrenRunConcurrently(t *testing.T) {
	executor, ops := newConcurrencyExecutor(t, 3)
	seedResumeCandidates(t, executor, resumeAllCandidates()[:3]...)
	parent, err := ops.Enqueue(ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 8)
	release := make(chan struct{})
	var active, peak atomic.Int32
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		if operation.Action == ActionResumeAll {
			return executor.runResumeAll(ctx, operation)
		}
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
			active.Add(-1)
			return nil, ctx.Err()
		}
		active.Add(-1)
		return map[string]any{"run_id": operation.RunID, "status": "succeeded"}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.Run(ctx)
	}()

	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		select {
		case runID := <-started:
			seen[runID] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("timeout aguardando filhas; vistas: %v", seen)
		}
	}
	if len(seen) != 3 {
		t.Fatalf("filhas iniciadas = %v, esperado run-a, run-b e run-c", seen)
	}
	if got := peak.Load(); got != 3 {
		t.Fatalf("pico de concorrência = %d, esperado 3", got)
	}
	close(release)
	for _, child := range childOperations(t, ops, parent.ID) {
		waitOperationStatus(t, ops, child.ID, StatusSucceeded)
	}
	cancel()
	waitClosed(t, done, "executor não retornou")
}

func TestResumeAllChildrenRunSequentially(t *testing.T) {
	executor, ops := newConcurrencyExecutor(t, 1)
	seedResumeCandidates(t, executor, resumeAllCandidates()[:3]...)
	parent, err := ops.Enqueue(ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var active, peak atomic.Int32
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		if operation.Action == ActionResumeAll {
			return executor.runResumeAll(ctx, operation)
		}
		current := active.Add(1)
		for {
			observed := peak.Load()
			if current <= observed || peak.CompareAndSwap(observed, current) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		active.Add(-1)
		return map[string]any{"run_id": operation.RunID, "status": "succeeded"}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.Run(ctx)
	}()

	waitOperationStatus(t, ops, parent.ID, StatusSucceeded)
	children := childOperations(t, ops, parent.ID)
	if len(children) != 3 {
		t.Fatalf("filhas = %d, esperado 3", len(children))
	}
	for _, child := range children {
		waitOperationStatus(t, ops, child.ID, StatusSucceeded)
	}
	if got := peak.Load(); got != 1 {
		t.Fatalf("pico de concorrência = %d, esperado 1", got)
	}
	cancel()
	waitClosed(t, done, "executor não retornou")
}

func TestResumeAllSlowChildDoesNotBlockOthers(t *testing.T) {
	executor, ops := newConcurrencyExecutor(t, 2)
	seedResumeCandidates(t, executor,
		state.TaskRecord{Source: "folder", ID: "a", Status: "paused", RunID: "run-a"},
		state.TaskRecord{Source: "folder", ID: "b", Status: "todo", RunID: "run-slow"},
		state.TaskRecord{Source: "folder", ID: "c", Status: "todo", RunID: "run-c"},
	)
	parent, err := ops.Enqueue(ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	startedSlow := make(chan struct{}, 1)
	releaseSlow := make(chan struct{})
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		if operation.Action == ActionResumeAll {
			return executor.runResumeAll(ctx, operation)
		}
		if operation.RunID == "run-slow" {
			startedSlow <- struct{}{}
			select {
			case <-releaseSlow:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return map[string]any{"run_id": operation.RunID, "status": "succeeded"}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.Run(ctx)
	}()

	select {
	case <-startedSlow:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout aguardando a filha lenta iniciar")
	}
	children := childOperations(t, ops, parent.ID)
	if len(children) != 3 {
		t.Fatalf("filhas = %d, esperado 3", len(children))
	}
	for _, child := range children {
		if child.RunID == "run-slow" {
			stored := waitOperationStatus(t, ops, child.ID, StatusRunning)
			if stored.Status != StatusRunning {
				t.Fatalf("filha lenta deveria seguir running: %+v", stored)
			}
			continue
		}
		waitOperationStatus(t, ops, child.ID, StatusSucceeded)
	}
	for _, child := range children {
		if child.RunID == "run-slow" {
			stored, err := ops.Get(child.ID)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Status != StatusRunning {
				t.Fatalf("filha lenta deveria continuar running enquanto as rápidas concluíram: %s", stored.Status)
			}
		}
	}
	close(releaseSlow)
	for _, child := range children {
		waitOperationStatus(t, ops, child.ID, StatusSucceeded)
	}
	cancel()
	waitClosed(t, done, "executor não retornou")
}

func TestResumeAllParentResult(t *testing.T) {
	executor, ops := newConcurrencyExecutor(t, 2)
	seedResumeCandidates(t, executor,
		state.TaskRecord{Source: "folder", ID: "a", Status: "paused", RunID: "run-a"},
		state.TaskRecord{Source: "folder", ID: "b", Status: "todo", RunID: "run-b"},
		state.TaskRecord{Source: "folder", ID: "c", Status: "todo", RunID: "../run-c"},
	)
	parent, err := ops.Enqueue(ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := ops.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != parent.ID {
		t.Fatalf("claim do pai = %+v %v", claimed, err)
	}
	if _, err := ops.Enqueue(ActionResume, "run-b", nil); err != nil {
		t.Fatal(err)
	}
	executor.execute(context.Background(), claimed)

	stored, err := ops.Get(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusSucceeded {
		t.Fatalf("pai = %s, esperado succeeded: %+v", stored.Status, stored)
	}
	if count, _ := stored.Result["count"].(float64); count != 3 {
		t.Fatalf("count = %v, esperado 3", stored.Result["count"])
	}
	runs, ok := stored.Result["runs"].([]any)
	if !ok || len(runs) != 3 {
		t.Fatalf("runs = %#v", stored.Result["runs"])
	}
	first := runs[0].(map[string]any)
	if first["run_id"] != "run-a" || first["status"] != resumeAllStatusEnqueued || first["operation_id"] == "" {
		t.Fatalf("runs[0] = %+v", first)
	}
	second := runs[1].(map[string]any)
	if second["run_id"] != "run-b" || second["status"] != resumeAllStatusBusy {
		t.Fatalf("runs[1] = %+v", second)
	}
	if second["reason"] != busyRunReason("run-b") {
		t.Fatalf("runs[1].reason = %v", second["reason"])
	}
	if _, ok := second["operation_id"]; ok {
		t.Fatalf("busy não deveria ter operation_id: %+v", second)
	}
	third := runs[2].(map[string]any)
	if third["run_id"] != "../run-c" || third["status"] != resumeAllStatusIgnored {
		t.Fatalf("runs[2] = %+v", third)
	}
	if third["error"] != "run_id inválido" {
		t.Fatalf("runs[2].error = %v", third["error"])
	}
	if _, ok := third["operation_id"]; ok {
		t.Fatalf("ignored não deveria ter operation_id: %+v", third)
	}

	children := childOperations(t, ops, parent.ID)
	counts := map[string]int{}
	for _, child := range children {
		counts[child.RunID]++
	}
	if counts["run-a"] != 1 || counts["run-b"] != 1 || counts["run-c"] != 0 {
		t.Fatalf("filhas por run = %v", counts)
	}
}

func TestResumeAllFanOutUnderGlobalLease(t *testing.T) {
	executor, ops := newConcurrencyExecutor(t, 1)
	seedResumeCandidates(t, executor, resumeAllCandidates()[:2]...)
	parent, err := ops.Enqueue(ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := ops.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != parent.ID {
		t.Fatalf("claim do pai = %+v %v", claimed, err)
	}
	result, err := executor.runResumeAll(context.Background(), claimed)
	if err != nil {
		t.Fatal(err)
	}
	if next, err := ops.ClaimNext(); err != nil || next != nil {
		t.Fatalf("filhas não deveriam ser claimáveis com o global ativo: %+v %v", next, err)
	}
	if operation, ok, err := ops.EnqueueIfIdle(ActionResume, "outra-run", nil, nil); err != nil || ok || operation != nil {
		t.Fatalf("enqueue externo deveria ser recusado durante o fan-out: %+v %v %v", operation, ok, err)
	}
	if err := ops.Finish(parent.ID, StatusSucceeded, result, ""); err != nil {
		t.Fatal(err)
	}
	stored, err := ops.Get(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusSucceeded {
		t.Fatalf("resultado do pai não está legível após Finish: %+v", stored)
	}
	if runs, ok := stored.Result["runs"].([]any); !ok || len(runs) != 2 {
		t.Fatalf("resultado do pai = %#v", stored.Result)
	}

	child, err := ops.ClaimNext()
	if err != nil || child == nil {
		t.Fatalf("filha deveria ser claimável após liberar o global: %+v %v", child, err)
	}
	if child.Action != ActionResume {
		t.Fatalf("claim após o pai = %s, esperado resume", child.Action)
	}
	if operation, ok, err := ops.EnqueueIfIdle(ActionResume, child.RunID, nil, nil); err != nil || ok || operation != nil {
		t.Fatalf("resume individual da run ocupada deveria ser recusado: %+v %v %v", operation, ok, err)
	}
	if operation, ok, err := ops.EnqueueIfIdle(ActionResume, "outra-run", nil, nil); err != nil || !ok || operation == nil {
		t.Fatalf("resume de outra run deveria ser aceito: %+v %v %v", operation, ok, err)
	}
	if err := ops.Finish(child.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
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
