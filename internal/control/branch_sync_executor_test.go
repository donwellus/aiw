package control

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func newSyncBranchExecutor(t *testing.T) (*Executor, *config.Config, *OperationStore, *state.Store) {
	t.Helper()
	base := t.TempDir()
	origin := filepath.Join(base, "origin.git")
	recoveryGit(t, base, "init", "--bare", origin)
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "init", "-b", "main")
	recoveryGit(t, repo, "config", "user.email", "test@example.com")
	recoveryGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "add", "-A")
	recoveryGit(t, repo, "commit", "-m", "initial")
	recoveryGit(t, repo, "remote", "add", "origin", origin)
	recoveryGit(t, repo, "push", "-u", "origin", "main")
	recoveryGit(t, repo, "remote", "set-head", "origin", "main")

	cfg := &config.Config{
		Root:     repo,
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
		Codebase: config.CodebaseConfig{
			Path:         repo,
			Remote:       "origin",
			TestCommands: []string{"true"},
		},
		Sources: map[string]config.SourceConfig{
			"folder": {Driver: "folder"},
		},
		Delivery: config.DeliveryConfig{ResolveConflicts: "auto"},
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(cfg, store, ops, runner.New(cfg, store, pipeline.New(cfg)), slog.New(slog.NewTextHandler(io.Discard, nil)), telemetry.NewRecorder(), false)
	return executor, cfg, ops, store
}

func saveSyncBranchRun(t *testing.T, cfg *config.Config, runID string, wt *worktree.Worktree) *pipeline.RunState {
	t.Helper()
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:               runID,
		Task:             source.Task{Source: "folder", ExternalID: "task-" + runID, Title: runID, ClaimKey: "folder:task-" + runID},
		Source:           "folder",
		Ref:              source.Ref{Source: "folder", ID: "task-" + runID},
		Repo:             cfg.Root,
		Worktree:         wt.Path,
		Branch:           wt.Branch,
		BaseCommit:       wt.BaseCommit,
		BaseBranch:       "main",
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		Status:           "paused",
		Stage:            "deliver",
		Gates:            map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts:        map[string]string{},
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestEnqueueAcceptsSyncBranch(t *testing.T) {
	cfg := testConfig(t)
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := ops.Enqueue(ActionSyncBranch, "run-sync", map[string]any{"strategy": "merge"})
	if err != nil {
		t.Fatal(err)
	}
	if operation.Action != ActionSyncBranch {
		t.Fatalf("action = %s", operation.Action)
	}
	if _, err := ops.Enqueue("desconhecida", "run", nil); err == nil {
		t.Fatal("ação desconhecida deveria falhar")
	}
}

func TestRunSyncBranchSucceeds(t *testing.T) {
	ctx := context.Background()
	executor, cfg, ops, _ := newSyncBranchExecutor(t)
	wt, err := worktree.Create(ctx, cfg.Root, cfg.DataDir(), "run-sync-ok", "")
	if err != nil {
		t.Fatal(err)
	}
	run := saveSyncBranchRun(t, cfg, "run-sync-ok", wt)
	if err := os.WriteFile(filepath.Join(cfg.Root, "change.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, cfg.Root, "add", "-A")
	recoveryGit(t, cfg.Root, "commit", "-m", "main change")
	recoveryGit(t, cfg.Root, "push", "origin", "main")

	operation, err := ops.Enqueue(ActionSyncBranch, run.ID, map[string]any{"strategy": "merge", "force": false, "budget_usd": 0.0})
	if err != nil {
		t.Fatal(err)
	}
	executor.execute(ctx, operation)

	stored, err := ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusSucceeded {
		t.Fatalf("status = %s, erro = %s, result = %+v", stored.Status, stored.Error, stored.Result)
	}
	if stored.Result["result"] != "synced" || stored.Result["pushed"] != true {
		t.Fatalf("result = %+v", stored.Result)
	}
	reloaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.BaseCommit == "" || reloaded.CIFix == nil || reloaded.CIFix.LastHeadSource != "branch_sync" {
		t.Fatalf("run.json não atualizado: %+v", reloaded)
	}
}

func TestRunSyncBranchBusyWhenClaimHeld(t *testing.T) {
	ctx := context.Background()
	executor, cfg, ops, store := newSyncBranchExecutor(t)
	wt, err := worktree.Create(ctx, cfg.Root, cfg.DataDir(), "run-sync-busy", "")
	if err != nil {
		t.Fatal(err)
	}
	run := saveSyncBranchRun(t, cfg, "run-sync-busy", wt)
	claimKey := source.IdentityKey(run.Ref, &run.Task)
	claim, acquired, err := store.ClaimByKey(claimKey, run.Task.Source, run.Task.ExternalID, run.ID, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("claim: %v acquired=%v", err, acquired)
	}
	defer func() { _ = claim.Release() }()

	operation, err := ops.Enqueue(ActionSyncBranch, run.ID, map[string]any{"strategy": "merge"})
	if err != nil {
		t.Fatal(err)
	}
	executor.execute(ctx, operation)

	stored, err := ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusFailed || stored.Result["result"] != "busy" {
		t.Fatalf("status = %s result = %+v", stored.Status, stored.Result)
	}
	if !strings.Contains(stored.Error, "busy") {
		t.Fatalf("error = %q", stored.Error)
	}
	reloaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.BaseCommit != run.BaseCommit || reloaded.BranchSync != nil {
		t.Fatalf("run.json mudou em busy: %+v", reloaded)
	}
}
