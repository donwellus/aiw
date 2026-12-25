package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
)

func drainCancelConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{Root: t.TempDir()}
}

func saveDrainRun(t *testing.T, cfg *config.Config, id, status, requestID string) *pipeline.RunState {
	t.Helper()
	run := &pipeline.RunState{
		ID:                  id,
		Source:              "folder",
		Status:              status,
		Stage:               "implement",
		DrainPauseRequestID: requestID,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestResumeDrainPausedSelectsOnlyMatchingRequest(t *testing.T) {
	cfg := drainCancelConfig(t)
	saveDrainRun(t, cfg, "run-drain", "paused", "req-1")
	userRun := saveDrainRun(t, cfg, "run-user-pause", "paused", "req-1")
	if err := os.WriteFile(filepath.Join(cfg.RunsDir(), userRun.ID, pipeline.PauseMarker), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	saveDrainRun(t, cfg, "run-gate", "paused", "")
	saveDrainRun(t, cfg, "run-needs", "needs_input", "req-1")
	saveDrainRun(t, cfg, "run-other-drain", "paused", "req-2")
	saveDrainRun(t, cfg, "run-delivery", "paused", "")
	if _, err := os.Stat(pause.Path(cfg.DataDir())); !os.IsNotExist(err) {
		t.Fatalf("PAUSE global não deveria existir antes: %v", err)
	}

	result, err := ResumeDrainPaused(context.Background(), cfg, "req-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Runs) != 2 {
		t.Fatalf("runs = %+v; esperado run-drain e run-user-pause", result.Runs)
	}
	byID := map[string]DrainResumeEntry{}
	for _, entry := range result.Runs {
		byID[entry.RunID] = entry
	}
	drainEntry := byID["run-drain"]
	if drainEntry.Status != DrainResumeEnqueued || drainEntry.OperationID == "" {
		t.Fatalf("run-drain = %+v", drainEntry)
	}
	if byID["run-user-pause"].Status != DrainResumeSkippedUserPause {
		t.Fatalf("run-user-pause = %+v", byID["run-user-pause"])
	}

	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := ops.List(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 1 || operations[0].Action != ActionResume || operations[0].RunID != "run-drain" {
		t.Fatalf("operations = %+v", operations)
	}
	if operations[0].ID != drainEntry.OperationID {
		t.Fatalf("operation_id = %q, esperado %q", operations[0].ID, drainEntry.OperationID)
	}
	if operations[0].Args["drain_cancel"] != true {
		t.Fatalf("args = %+v", operations[0].Args)
	}

	loaded, err := pipeline.LoadRun(cfg, "run-user-pause")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || loaded.DrainPauseRequestID != "req-1" {
		t.Fatalf("run com PAUSE foi alterada: %+v", loaded)
	}
	if _, err := os.Stat(filepath.Join(cfg.RunsDir(), userRun.ID, pipeline.PauseMarker)); err != nil {
		t.Fatalf("marcador PAUSE da run deveria permanecer: %v", err)
	}
	if _, err := os.Stat(pause.Path(cfg.DataDir())); !os.IsNotExist(err) {
		t.Fatalf("cancelamento não deveria criar .aiw/PAUSE: %v", err)
	}
	for _, id := range []string{"run-gate", "run-needs", "run-other-drain", "run-delivery"} {
		loaded, err := pipeline.LoadRun(cfg, id)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Status == "running" || loaded.Status == "succeeded" {
			t.Fatalf("%s não deveria ser retomada: %+v", id, loaded)
		}
	}

	// Segunda chamada é idempotente: operação ativa torna a run busy.
	again, err := ResumeDrainPaused(context.Background(), cfg, "req-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range again.Runs {
		if entry.RunID == "run-drain" && entry.Status != DrainResumeBusy {
			t.Fatalf("segunda chamada = %+v; esperado busy", entry)
		}
	}
	operations, err = ops.List(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 1 {
		t.Fatalf("não deveria enfileirar duplicata: %+v", operations)
	}
}

func TestResumeDrainPausedSkipsGlobalPause(t *testing.T) {
	cfg := drainCancelConfig(t)
	saveDrainRun(t, cfg, "run-drain", "paused", "req-1")
	if err := pause.Set(cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}
	result, err := ResumeDrainPaused(context.Background(), cfg, "req-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Runs) != 1 || result.Runs[0].Status != DrainResumeSkippedGlobalPause {
		t.Fatalf("runs = %+v", result.Runs)
	}
	if !pause.Active(cfg.DataDir()) {
		t.Fatal("pausa global deveria ser preservada")
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := ops.List(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 0 {
		t.Fatalf("nenhuma operação deveria ser enfileirada com pausa global: %+v", operations)
	}
}

func TestResumeDrainPausedEmptyRequestIsNoop(t *testing.T) {
	cfg := drainCancelConfig(t)
	saveDrainRun(t, cfg, "run-drain", "paused", "")
	result, err := ResumeDrainPaused(context.Background(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Runs) != 0 {
		t.Fatalf("runs = %+v", result.Runs)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal("erro inesperado")
	}
}
