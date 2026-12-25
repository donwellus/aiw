package control

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/worktree"
)

func runControlOp(t *testing.T, executor *Executor, ops *OperationStore, action, runID string, args map[string]any) *Operation {
	t.Helper()
	op, err := ops.Enqueue(action, runID, args)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := ops.ClaimNext()
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	executor.execute(context.Background(), claimed)
	stored, err := ops.Get(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestControlResumeEnvFileFailureIsNotSwallowed(t *testing.T) {
	executor, cfg, ops, _ := newTestExecutor(t)
	cfg.EnvFile = ".aiw/env"
	run := saveTestRun(t, cfg, "run-env-resume", "paused")
	marker := filepath.Join(t.TempDir(), "test-ran")
	_ = marker // o preflight falha antes de qualquer teste

	stored := runControlOp(t, executor, ops, ActionResume, run.ID, nil)
	if stored.Status != StatusFailed {
		t.Fatalf("operação deveria falhar: %+v", stored)
	}
	if !strings.Contains(stored.Error, "env_file") || !strings.Contains(stored.Error, ".aiw/env") {
		t.Fatalf("erro = %q", stored.Error)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || !strings.Contains(loaded.Error, ".aiw/env") {
		t.Fatalf("run = %q %q", loaded.Status, loaded.Error)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("teste não deveria rodar")
	}
}

func TestControlSyncBranchEnvFileFailure(t *testing.T) {
	ctx := context.Background()
	executor, cfg, ops, _ := newSyncBranchExecutor(t)
	cfg.EnvFile = ".aiw/env"
	wt, err := worktree.Create(ctx, cfg.Root, cfg.DataDir(), "run-control-env-sync", "")
	if err != nil {
		t.Fatal(err)
	}
	run := saveSyncBranchRun(t, cfg, "run-control-env-sync", wt)
	marker := filepath.Join(t.TempDir(), "sync-test-ran")
	cfg.Codebase.TestCommands = []string{"touch '" + marker + "'"}

	stored := runControlOp(t, executor, ops, ActionSyncBranch, run.ID, map[string]any{"strategy": "merge"})
	if stored.Status != StatusFailed {
		t.Fatalf("operação deveria falhar: %+v", stored)
	}
	if !strings.Contains(stored.Error, "env_file") || !strings.Contains(stored.Error, ".aiw/env") {
		t.Fatalf("erro = %q", stored.Error)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || !strings.Contains(loaded.Error, ".aiw/env") {
		t.Fatalf("run = %q %q", loaded.Status, loaded.Error)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("teste não deveria rodar")
	}
}

func TestControlMergeEnvFileFailure(t *testing.T) {
	f := newControlDeliveryFixture(t, "local", "auto")
	f.cfg.EnvFile = ".aiw/env"
	run := f.seedPausedRun(t, "run-control-env-merge", "local", false)
	marker := filepath.Join(t.TempDir(), "merge-test-ran")
	f.cfg.Codebase.TestCommands = []string{"touch '" + marker + "'"}

	stored := runControlOp(t, f.executor, f.ops, ActionMerge, run.ID, nil)
	if stored.Status != StatusFailed {
		t.Fatalf("operação deveria falhar: %+v", stored)
	}
	if !strings.Contains(stored.Error, "env_file") || !strings.Contains(stored.Error, ".aiw/env") {
		t.Fatalf("erro = %q", stored.Error)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || !strings.Contains(loaded.Error, ".aiw/env") {
		t.Fatalf("run = %q %q", loaded.Status, loaded.Error)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("teste não deveria rodar")
	}
}

func TestControlDeliveryPollEnvFileFailure(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "delegated")
	f.cfg.EnvFile = ".aiw/env"
	run := f.seedPollRun(t, "run-control-env-poll", nil)

	stored := runControlOp(t, f.executor, f.ops, ActionDeliveryPoll, run.ID, nil)
	if stored.Status != StatusFailed {
		t.Fatalf("operação deveria falhar: %+v", stored)
	}
	if !strings.Contains(stored.Error, "env_file") || !strings.Contains(stored.Error, ".aiw/env") {
		t.Fatalf("erro = %q", stored.Error)
	}
	if stored.Result["result"] != "error" {
		t.Fatalf("result = %+v", stored.Result)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || !strings.Contains(loaded.Error, ".aiw/env") {
		t.Fatalf("run = %q %q", loaded.Status, loaded.Error)
	}
}
