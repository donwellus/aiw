package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/worktree"
)

// drainDuringRequirements faz a drenagem começar durante a chamada de
// requirements, logo antes do validador da spec.
func drainDuringRequirements(t *testing.T, f *controlDeliveryFixture) {
	t.Helper()
	path := draining.Path(f.cfg.DataDir())
	script := filepath.Join(t.TempDir(), "requirements.sh")
	body := "#!/bin/sh\nmkdir -p '" + filepath.Dir(path) + "'\nprintf '{}' > '" + path + "'\nprintf '# Spec\\n\\nCritérios de aceite.\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	f.cfg.Engines["drainer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	f.cfg.Stages = map[string]config.StageConfig{"requirements": {Engine: "drainer"}}
}

func seedPreImplementationRun(t *testing.T, f *controlDeliveryFixture, runID, stage string) *pipeline.RunState {
	t.Helper()
	run := f.seedResumeRun(t, runID, pipeline.DeliveryModeLocal)
	run.Stage = stage
	pending := false
	for i := range run.Stages {
		pending = pending || run.Stages[i].Name == stage
		if pending {
			run.Stages[i].Status = "pending"
		}
	}
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestExecutorDrainPausesRun(t *testing.T) {
	cases := []struct {
		action string
		seed   func(t *testing.T, f *controlDeliveryFixture) *pipeline.RunState
		args   map[string]any
	}{
		{ActionResume, func(t *testing.T, f *controlDeliveryFixture) *pipeline.RunState {
			return seedPreImplementationRun(t, f, "run-drain-resume", "requirements")
		}, nil},
		{ActionRefine, func(t *testing.T, f *controlDeliveryFixture) *pipeline.RunState {
			return seedPreImplementationRun(t, f, "run-drain-refine", "architect")
		}, map[string]any{"target": TargetSpec, "feedback": "detalhar"}},
		{ActionRerun, func(t *testing.T, f *controlDeliveryFixture) *pipeline.RunState {
			return f.seedPausedRun(t, "run-drain-rerun", pipeline.DeliveryModeLocal, false)
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			f := newControlDeliveryFixture(t, pipeline.DeliveryModeLocal, "auto")
			drainDuringRequirements(t, f)
			result, err := f.executeAction(t, tc.action, tc.seed(t, f).ID, tc.args)
			if err != nil || result["status"] != "paused" || result["stage"] != "requirements" {
				t.Fatalf("result = %+v, %v; esperado paused em requirements", result, err)
			}
			runID, _ := result["run_id"].(string)
			events, err := os.ReadFile(filepath.Join(f.cfg.RunsDir(), runID, "events.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(events), "run.pause_requested") || strings.Contains(string(events), `"step":"spec-validator"`) {
				t.Fatalf("a drenagem deveria parar antes do validador:\n%s", events)
			}

			if err := draining.Clear(f.cfg.DataDir()); err != nil {
				t.Fatal(err)
			}
			f.cfg.Stages = nil
			result, err = f.executeAction(t, ActionResume, runID, nil)
			if err != nil || result["status"] != "succeeded" {
				t.Fatalf("resume = %+v, %v", result, err)
			}
		})
	}
}

func startDrain(t *testing.T, cfg *config.Config) {
	t.Helper()
	if err := draining.Write(cfg.DataDir(), draining.State{Reason: "stop"}); err != nil {
		t.Fatal(err)
	}
}

func TestExecutorSyncBranchDrainFailsWithoutConflict(t *testing.T) {
	executor, cfg, ops, _ := newSyncBranchExecutor(t)
	wt, err := worktree.Create(context.Background(), cfg.Root, cfg.DataDir(), "run-sync-drain", "")
	if err != nil {
		t.Fatal(err)
	}
	run := saveSyncBranchRun(t, cfg, "run-sync-drain", wt)
	for dir, content := range map[string]string{wt.Path: "branch\n", cfg.Root: "main\n"} {
		writeControlFile(t, filepath.Join(dir, "conflict.txt"), content)
		controlGit(t, dir, "add", "-A")
		controlGit(t, dir, "commit", "-m", "conflito")
	}
	controlGit(t, cfg.Root, "push", "origin", "main")
	operation, err := ops.Enqueue(ActionSyncBranch, run.ID, map[string]any{"strategy": "merge"})
	if err != nil {
		t.Fatal(err)
	}
	startDrain(t, cfg)
	executor.execute(context.Background(), operation)

	stored, err := ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusFailed || stored.Error != pipeline.ErrPauseRequested.Error() || stored.Result["result"] != "failed" {
		t.Fatalf("operação = %s, erro %q, result %+v", stored.Status, stored.Error, stored.Result)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || loaded.BranchSync != nil {
		t.Fatalf("run alterada: %s, %+v", loaded.Status, loaded.BranchSync)
	}
}

func TestExecutorMergeDrainKeepsDelivery(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModeLocal, "auto")
	run := f.seedResumeRun(t, "run-merge-drain", pipeline.DeliveryModeLocal)
	writeControlFile(t, filepath.Join(f.repo, "change-"+run.ID+".txt"), "main\n")
	controlGit(t, f.repo, "add", "-A")
	controlGit(t, f.repo, "commit", "-m", "conflito")
	startDrain(t, f.cfg)

	if _, err := f.executeAction(t, ActionMerge, run.ID, nil); !errors.Is(err, pipeline.ErrPauseRequested) {
		t.Fatalf("err = %v; esperado ErrPauseRequested", err)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || loaded.Delivery != nil {
		t.Fatalf("run alterada: %s, %+v", loaded.Status, loaded.Delivery)
	}
	if status := controlGit(t, run.Worktree, "status", "--porcelain"); status != "" {
		t.Fatalf("worktree alterado:\n%s", status)
	}
}
