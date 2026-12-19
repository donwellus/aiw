package cleanup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
	return stdout.String()
}

func newCleanupProject(t *testing.T) (*config.Config, *state.Store) {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".aiw/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-m", "initial")
	cfg := &config.Config{
		Root:     root,
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	return cfg, store
}

func enableCleanup(cfg *config.Config) {
	onSuccess := true
	interval := config.Duration(10 * time.Minute)
	cfg.Cleanup = config.CleanupConfig{
		Enabled:   true,
		OnSuccess: &onSuccess,
		Interval:  &interval,
	}
}

func addEligibleRun(t *testing.T, cfg *config.Config, store *state.Store, id, taskID string) *pipeline.RunState {
	t.Helper()
	ctx := context.Background()
	wt, err := worktree.Create(ctx, cfg.Root, cfg.DataDir(), id, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, taskID+".txt"), []byte(taskID+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(ctx, "aiw: "+taskID); err != nil {
		t.Fatal(err)
	}
	key := "folder:" + cfg.Root + ":" + taskID
	run := &pipeline.RunState{
		ID:        id,
		Task:      source.Task{Source: "folder", ExternalID: taskID, Title: taskID, ClaimKey: key},
		Source:    "folder",
		Ref:       source.Ref{Source: "folder", ID: taskID, ClaimKey: key},
		Repo:      wt.Repo,
		Worktree:  wt.Path,
		Branch:    wt.Branch,
		Status:    "succeeded",
		PRMerged:  true,
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: taskID, Status: "succeeded", RunID: id, Key: key}); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestOnSuccessDisabledIsNoOp(t *testing.T) {
	cases := []struct {
		name     string
		enabled  bool
		onOff    bool
		wantSkip bool
	}{
		{name: "enabled false", enabled: false},
		{name: "on_success false", enabled: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, store := newCleanupProject(t)
			enableCleanup(cfg)
			cfg.Cleanup.Enabled = tc.enabled
			if tc.name == "on_success false" {
				off := false
				cfg.Cleanup.OnSuccess = &off
			}
			run := addEligibleRun(t, cfg, store, "run-noop", "task-noop")

			result, err := OnSuccess(context.Background(), cfg, store, run.ID, State{})
			if err != nil {
				t.Fatal(err)
			}
			if result != nil {
				t.Fatalf("esperado no-op, veio %+v", result)
			}
			if _, err := os.Stat(run.Worktree); err != nil {
				t.Fatalf("worktree removido: %v", err)
			}
			if _, err := os.Stat(clean.RecordPath(cfg)); !os.IsNotExist(err) {
				t.Fatalf("cleanup.json criado com automação desligada: %v", err)
			}
		})
	}
}

func TestOnSuccessCleansOnlyTargetAndRecords(t *testing.T) {
	cfg, store := newCleanupProject(t)
	enableCleanup(cfg)
	target := addEligibleRun(t, cfg, store, "run-target", "task-target")
	other := addEligibleRun(t, cfg, store, "run-other", "task-other")

	result, err := OnSuccess(context.Background(), cfg, store, target.ID, State{})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || result.Summary.Runs != 1 || result.Summary.WorktreesRemoved != 1 {
		t.Fatalf("resultado inesperado: %+v", result)
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok || record.Trigger != "on_success" || record.RunID != target.ID {
		t.Fatalf("record inesperado: %+v", record)
	}
	if _, err := os.Stat(target.Worktree); !os.IsNotExist(err) {
		t.Fatalf("worktree alvo permaneceu: %v", err)
	}
	if _, err := os.Stat(other.Worktree); err != nil {
		t.Fatalf("worktree de outra run foi removido: %v", err)
	}
}

func TestOnSuccessBlockedByPauseAndDrain(t *testing.T) {
	cfg, store := newCleanupProject(t)
	enableCleanup(cfg)
	run := addEligibleRun(t, cfg, store, "run-blocked", "task-blocked")

	for _, st := range []State{
		{Paused: func() bool { return true }},
		{Draining: func() bool { return true }},
	} {
		result, err := OnSuccess(context.Background(), cfg, store, run.ID, st)
		if err != nil {
			t.Fatal(err)
		}
		if result == nil || result.Actions[0].WorktreeAction != "skip" {
			t.Fatalf("bloqueio deveria gerar skip: %+v", result)
		}
		if _, err := os.Stat(run.Worktree); err != nil {
			t.Fatalf("worktree removido durante bloqueio: %v", err)
		}
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok || record.Reason == "" {
		t.Fatalf("record de skip inesperado: %+v", record)
	}
}

func TestOnSuccessRecordsCleanupError(t *testing.T) {
	cfg, store := newCleanupProject(t)
	enableCleanup(cfg)
	run := addEligibleRun(t, cfg, store, "run-error", "task-error")

	original := runClean
	runClean = func(context.Context, *config.Config, *state.Store, clean.Options) (*clean.Result, error) {
		return nil, errors.New("falha simulada")
	}
	defer func() { runClean = original }()

	result, err := OnSuccess(context.Background(), cfg, store, run.ID, State{})
	if err == nil {
		t.Fatal("erro deveria ser devolvido ao caller")
	}
	if result == nil || result.Summary.Errors != 1 {
		t.Fatalf("resultado de erro inesperado: %+v", result)
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok || len(record.Errors) == 0 || !strings.Contains(record.Errors[0], "falha simulada") {
		t.Fatalf("record sem erro: %+v", record)
	}
	if _, statErr := os.Stat(run.Worktree); statErr != nil {
		t.Fatalf("run/worktree alterados pelo erro: %v", statErr)
	}
	stored, loadErr := pipeline.LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if stored.Status != "succeeded" {
		t.Fatalf("status alterado: %s", stored.Status)
	}
}

func TestSweepCleansOldEligibleAndSkipsActive(t *testing.T) {
	cfg, store := newCleanupProject(t)
	enableCleanup(cfg)
	eligible := addEligibleRun(t, cfg, store, "run-old", "task-old")
	active := addEligibleRun(t, cfg, store, "run-active", "task-active")
	active.Status = "running"
	active.PRMerged = false
	if err := pipeline.SaveRun(cfg, active); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: active.Task.ExternalID, Status: "running", RunID: active.ID, Key: active.Task.ClaimKey}); err != nil {
		t.Fatal(err)
	}

	result, err := Sweep(context.Background(), cfg, store, State{})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || result.Summary.Runs != 1 || result.Summary.WorktreesRemoved != 1 {
		t.Fatalf("sweep inesperado: %+v", result)
	}
	if _, err := os.Stat(eligible.Worktree); !os.IsNotExist(err) {
		t.Fatalf("run elegível não foi limpa: %v", err)
	}
	if _, err := os.Stat(active.Worktree); err != nil {
		t.Fatalf("run ativa foi limpa: %v", err)
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok || record.Trigger != "sweep" {
		t.Fatalf("record de sweep inesperado: %+v", record)
	}
}

func TestSweepDisabledDoesNotRun(t *testing.T) {
	cfg, store := newCleanupProject(t)
	enableCleanup(cfg)
	cfg.Cleanup.Interval = nil
	zero := config.Duration(0)
	cfg.Cleanup.Interval = &zero
	run := addEligibleRun(t, cfg, store, "run-sweep-off", "task-sweep-off")

	result, err := Sweep(context.Background(), cfg, store, State{})
	if err != nil {
		t.Fatal(err)
	}
	if result != nil {
		t.Fatalf("sweep com interval 0 deveria ser no-op: %+v", result)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("worktree removido: %v", err)
	}
}

func TestSweepBlockedDoesNotRun(t *testing.T) {
	cfg, store := newCleanupProject(t)
	enableCleanup(cfg)
	run := addEligibleRun(t, cfg, store, "run-sweep-blocked", "task-sweep-blocked")

	result, err := Sweep(context.Background(), cfg, store, State{Draining: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || result.Summary.Runs != 0 {
		t.Fatalf("sweep bloqueado inesperado: %+v", result)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("worktree removido: %v", err)
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok || record.Trigger != "sweep" || record.Reason == "" {
		t.Fatalf("record de bloqueio inesperado: %+v", record)
	}
}

func setupRemoteOnlyBaseForCleanup(t *testing.T, cfg *config.Config, run *pipeline.RunState, remote, base string) {
	t.Helper()
	baseSHA := strings.TrimSpace(runGit(t, cfg.Root, "rev-parse", "main"))
	runGit(t, cfg.Root, "update-ref", "refs/remotes/"+remote+"/"+base, baseSHA)
	run.BaseBranch = base
	run.CodebaseRemote = remote
	run.CodebaseProvider = "github"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
}

func TestOnSuccessSquashMergedWithoutLocalBase(t *testing.T) {
	cfg, store := newCleanupProject(t)
	enableCleanup(cfg)
	run := addEligibleRun(t, cfg, store, "run-no-local-base", "task-no-local-base")
	setupRemoteOnlyBaseForCleanup(t, cfg, run, "upstream", "release")
	runGit(t, cfg.Root, "merge", "--squash", run.Branch)
	runGit(t, cfg.Root, "commit", "-m", "squash no local base")

	result, err := OnSuccess(context.Background(), cfg, store, run.ID, State{})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || result.Summary.BranchesDeleted != 1 || result.Summary.Errors != 0 {
		t.Fatalf("resultado inesperado: %+v", result)
	}
	if len(result.Actions) != 1 || result.Actions[0].Error != "" || result.Actions[0].BranchAction != "delete" {
		t.Fatalf("ação inesperada: %+v", result.Actions)
	}
	if ok, err := worktree.BranchExists(context.Background(), cfg.Root, run.Branch); err != nil || ok {
		t.Fatalf("branch deveria ter sido apagada: %v %v", ok, err)
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok || record.Summary.Errors != 0 || len(record.Errors) != 0 || len(record.Actions) != 1 || record.Actions[0].Error != "" {
		t.Fatalf("cleanup.json inesperado: %+v ok=%v", record, ok)
	}
	events, err := os.ReadFile(daemonevents.Path(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), daemonevents.EventCleanupDone) || !strings.Contains(string(events), `"error":""`) {
		t.Fatalf("evento cleanup.done sem error esperado: %s", events)
	}
}

func TestSweepSquashMergedWithoutLocalBase(t *testing.T) {
	cfg, store := newCleanupProject(t)
	enableCleanup(cfg)
	run := addEligibleRun(t, cfg, store, "run-sweep-no-base", "task-sweep-no-base")
	setupRemoteOnlyBaseForCleanup(t, cfg, run, "upstream", "release")
	runGit(t, cfg.Root, "merge", "--squash", run.Branch)
	runGit(t, cfg.Root, "commit", "-m", "squash sweep no local base")

	result, err := Sweep(context.Background(), cfg, store, State{})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || result.Summary.Runs != 1 || result.Summary.BranchesDeleted != 1 || result.Summary.Errors != 0 {
		t.Fatalf("resultado inesperado: %+v", result)
	}
	if len(result.Actions) != 1 || result.Actions[0].Error != "" || result.Actions[0].BranchAction != "delete" {
		t.Fatalf("ação inesperada: %+v", result.Actions)
	}
	if ok, err := worktree.BranchExists(context.Background(), cfg.Root, run.Branch); err != nil || ok {
		t.Fatalf("branch deveria ter sido apagada: %v %v", ok, err)
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok || record.Trigger != "sweep" || record.Summary.Errors != 0 || len(record.Errors) != 0 || len(record.Actions) != 1 || record.Actions[0].Error != "" {
		t.Fatalf("cleanup.json inesperado: %+v ok=%v", record, ok)
	}
	events, err := os.ReadFile(daemonevents.Path(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), daemonevents.EventCleanupDone) || !strings.Contains(string(events), `"error":""`) {
		t.Fatalf("evento cleanup.done sem error esperado: %s", events)
	}
}
