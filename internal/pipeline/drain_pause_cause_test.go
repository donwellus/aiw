package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/telemetry"
)

func TestPauseRequestedErrorCompatibility(t *testing.T) {
	t.Parallel()
	err := &PauseRequestedError{DrainRequestID: "rs-1"}
	if !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("errors.Is(err, ErrPauseRequested) = false: %v", err)
	}
	if err.Error() != ErrPauseRequested.Error() {
		t.Fatalf("mensagem = %q", err.Error())
	}
}

func TestPauseRequestedAssociatesDrainRequestID(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t, 0)
	runDir := f.p.runDir(f.run)
	sources := PauseSources{RunMarker: true, DrainFile: true, cancelMarker: true}
	ctx := WithPauseSources(context.Background(), sources)

	if err := draining.Write(f.p.Cfg.DataDir(), draining.State{RequestID: "rs-1", PID: 1, Reason: "restart"}); err != nil {
		t.Fatal(err)
	}
	if err := f.p.stopRequested(ctx, runDir); !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("err = %v; esperado ErrPauseRequested", err)
	} else {
		var pauseErr *PauseRequestedError
		if !errors.As(err, &pauseErr) || pauseErr.DrainRequestID != "rs-1" {
			t.Fatalf("erro sem drain request id: %v", err)
		}
	}

	// Drain de stop não associa request id.
	if err := draining.Write(f.p.Cfg.DataDir(), draining.State{RequestID: "rs-stop", PID: 1, Reason: "stop"}); err != nil {
		t.Fatal(err)
	}
	if err := f.p.stopRequested(ctx, runDir); !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("err = %v; esperado ErrPauseRequested", err)
	} else {
		var pauseErr *PauseRequestedError
		if errors.As(err, &pauseErr) {
			t.Fatalf("drain stop não deveria carregar request id: %+v", pauseErr)
		}
	}

	// Pausa explícita do usuário prevalece e não associa drain.
	if err := draining.Write(f.p.Cfg.DataDir(), draining.State{RequestID: "rs-1", PID: 1, Reason: "restart"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, PauseMarker), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.p.stopRequested(ctx, runDir); !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("err = %v; esperado ErrPauseRequested", err)
	} else {
		var pauseErr *PauseRequestedError
		if errors.As(err, &pauseErr) {
			t.Fatalf("PAUSE da run deveria prevalecer sobre drain: %+v", pauseErr)
		}
	}
	_ = os.Remove(filepath.Join(runDir, PauseMarker))
	if err := pause.Set(f.p.Cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}
	if err := f.p.stopRequested(ctx, runDir); !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("err = %v; esperado ErrPauseRequested", err)
	} else {
		var pauseErr *PauseRequestedError
		if errors.As(err, &pauseErr) {
			t.Fatalf("pausa global deveria prevalecer sobre drain: %+v", pauseErr)
		}
	}
}

func TestRunDrainRestartPersistsCauseAndResumeClears(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	if err := draining.Write(cfg.DataDir(), draining.State{RequestID: "rs-cause", PID: 1, Reason: "restart"}); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{DrainFile: true})
	if !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("err = %v; esperado ErrPauseRequested", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" || run.DrainPauseRequestID != "rs-cause" {
		t.Fatalf("run = status %q drain_pause_request_id %q", run.Status, run.DrainPauseRequestID)
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), res.RunID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), `"drain_request_id":"rs-cause"`) {
		t.Fatalf("evento run.pause_requested sem drain_request_id:\n%s", events)
	}

	if err := draining.Clear(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	p2 := New(cfg)
	p2.Telemetry = telemetry.NewRecorder()
	resumed, err := p2.Resume(context.Background(), res.RunID, Options{AutoApprove: true, DrainFile: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Status != "succeeded" {
		t.Fatalf("resumed status = %q", resumed.Status)
	}
	after, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if after.DrainPauseRequestID != "" {
		t.Fatalf("DrainPauseRequestID deveria ser limpo: %q", after.DrainPauseRequestID)
	}
}

func TestRunDrainStopDoesNotPersistDrainCause(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	if err := draining.Write(cfg.DataDir(), draining.State{RequestID: "rs-stop", PID: 1, Reason: "stop"}); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{DrainFile: true})
	if !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("err = %v; esperado ErrPauseRequested", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" || run.DrainPauseRequestID != "" {
		t.Fatalf("run pausada por stop não deveria ter causa de drain: %+v", run)
	}
}
