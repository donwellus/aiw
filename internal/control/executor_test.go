package control

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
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
