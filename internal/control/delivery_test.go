package control

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/source/folder"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func controlGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func writeControlFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

type controlDeliveryFixture struct {
	executor *Executor
	cfg      *config.Config
	store    *state.Store
	ops      *OperationStore
	root     string
	repo     string
}

func newControlDeliveryFixture(t *testing.T, mode, merge string) *controlDeliveryFixture {
	t.Helper()
	root := t.TempDir()
	cfgYAML := fmt.Sprintf(`engines:
  fake:
    driver: fake
defaults:
  engine: fake
  timeout: 1m
  budget_usd: 1
  max_test_retries: 1
  max_review_rounds: 1
telemetry:
  provider: noop
tasks:
  driver: folder
  path: ./tasks
  done_dir: ./tasks/done
  failed_dir: ./tasks/failed
codebase:
  path: ./demo
  test_commands: ["true"]
workspace:
  default_repo: ./demo
  gates:
    spec: auto
    plan: auto
delivery:
  mode: %s
  merge: %s
  require_ci: false
`, mode, merge)
	writeControlFile(t, filepath.Join(root, ".aiw", "config.yaml"), cfgYAML)
	writeControlFile(t, filepath.Join(root, "tasks", "001.md"), `---
id: 001
title: Tarefa de controle
repo: ./demo
labels: [aiw]
acceptance:
  - O pipeline executa de ponta a ponta.
---
Implemente algo simples para validar o pipeline.
`)
	repo := filepath.Join(root, "demo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	controlGit(t, repo, "init", "-b", "main")
	controlGit(t, repo, "config", "user.email", "test@example.com")
	controlGit(t, repo, "config", "user.name", "Test")
	writeControlFile(t, filepath.Join(repo, "README.md"), "# demo\n")
	controlGit(t, repo, "add", "-A")
	controlGit(t, repo, "commit", "-m", "initial")

	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	executor := NewExecutor(cfg, store, ops, runner.New(cfg, store, pipeline.New(cfg)), logger, telemetry.NewRecorder(), nil)
	return &controlDeliveryFixture{executor: executor, cfg: cfg, store: store, ops: ops, root: root, repo: repo}
}

func (f *controlDeliveryFixture) addGitHubRemote(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "origin.git")
	controlGit(t, f.repo, "init", "--bare", bare)
	githubURL := "https://github.com/owner/repo.git"
	controlGit(t, f.repo, "config", "url."+bare+".insteadOf", githubURL)
	controlGit(t, f.repo, "remote", "add", "origin", githubURL)
	controlGit(t, f.repo, "push", "-u", "origin", "main")
	controlGit(t, f.repo, "fetch", "origin")
	controlGit(t, f.repo, "remote", "set-head", "origin", "main")
	f.cfg.Codebase.Remote = "origin"
	return bare
}

func (f *controlDeliveryFixture) loadTask(t *testing.T) (*source.Task, source.Ref) {
	t.Helper()
	driver, err := folder.New("folder", f.cfg.Root, f.cfg.Sources["folder"])
	if err != nil {
		t.Fatal(err)
	}
	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 {
		t.Fatalf("refs = %d", len(refs))
	}
	task, err := driver.Fetch(context.Background(), refs[0])
	if err != nil {
		t.Fatal(err)
	}
	return task, refs[0]
}

func (f *controlDeliveryFixture) saveStoreRecord(t *testing.T, task *source.Task, ref source.Ref, runID string) {
	t.Helper()
	if err := f.store.Put(state.TaskRecord{
		Key:         ref.ClaimKey,
		Source:      task.Source,
		ID:          task.ExternalID,
		Title:       task.Title,
		Status:      "paused",
		RunID:       runID,
		ContentHash: task.ContentHash,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *controlDeliveryFixture) seedPausedRun(t *testing.T, runID, mode string, withCodebase bool) *pipeline.RunState {
	t.Helper()
	task, ref := f.loadTask(t)
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:        runID,
		Task:      *task,
		Source:    task.Source,
		Ref:       ref,
		Repo:      f.repo,
		Status:    "paused",
		Stage:     "spec",
		Gates:     map[string]string{"spec": "pending", "plan": "pending"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if mode != "" {
		run.DeliveryMode = mode
	}
	if withCodebase {
		run.BaseBranch = "main"
		run.CodebaseRemote = "origin"
		run.CodebaseProvider = "github"
	}
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.saveStoreRecord(t, task, ref, runID)
	return run
}

func (f *controlDeliveryFixture) seedResumeRun(t *testing.T, runID, mode string) *pipeline.RunState {
	t.Helper()
	ctx := context.Background()
	task, ref := f.loadTask(t)
	wt, err := worktree.Create(ctx, f.repo, f.cfg.DataDir(), runID, "")
	if err != nil {
		t.Fatal(err)
	}
	writeControlFile(t, filepath.Join(wt.Path, "change-"+runID+".txt"), "change\n")
	controlGit(t, wt.Path, "add", "-A")
	controlGit(t, wt.Path, "commit", "-m", "implement")
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:               runID,
		Task:             *task,
		Source:           task.Source,
		Ref:              ref,
		Repo:             f.repo,
		Worktree:         wt.Path,
		Branch:           wt.Branch,
		BaseCommit:       wt.BaseCommit,
		BaseBranch:       "main",
		CodebaseProvider: "local",
		Status:           "paused",
		Stage:            "deliver",
		DeliveryMode:     mode,
		Gates:            map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts:        map[string]string{},
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	for _, name := range []string{"intake", "requirements", "architect", "implement", "test", "review", "deliver"} {
		status := "done"
		if name == "deliver" {
			status = "pending"
		}
		run.Stages = append(run.Stages, pipeline.StageState{Name: name, Status: status})
	}
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func (f *controlDeliveryFixture) executeAction(t *testing.T, action, runID string, args map[string]any) (map[string]any, error) {
	t.Helper()
	operation, err := f.ops.Enqueue(action, runID, args)
	if err != nil {
		t.Fatal(err)
	}
	return f.executor.runOperation(context.Background(), operation)
}

func TestControlResumeLocalDoesNotCreatePR(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModeLocal, "auto")
	run := f.seedResumeRun(t, "run-control-local", pipeline.DeliveryModeLocal)

	result, err := f.executeAction(t, ActionResume, run.ID, nil)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if result["status"] != "succeeded" {
		t.Fatalf("result = %+v", result)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != pipeline.DeliveryModeLocal {
		t.Fatalf("DeliveryMode = %q", loaded.DeliveryMode)
	}
	if loaded.PRURL != "" {
		t.Fatalf("PRURL = %q", loaded.PRURL)
	}
	if loaded.Delivery == nil || loaded.Delivery.Kind != "local" || loaded.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
}

func TestControlResumeNoneDoesNotDeliver(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModeNone, "auto")
	run := f.seedResumeRun(t, "run-control-none", pipeline.DeliveryModeNone)

	result, err := f.executeAction(t, ActionResume, run.ID, nil)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if result["status"] != "succeeded" {
		t.Fatalf("result = %+v", result)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != pipeline.DeliveryModeNone {
		t.Fatalf("DeliveryMode = %q", loaded.DeliveryMode)
	}
	if loaded.Delivery != nil || loaded.PRURL != "" {
		t.Fatalf("none deveria concluir sem entrega: %+v %q", loaded.Delivery, loaded.PRURL)
	}
}

func TestControlExecutorDoesNotForceCreatePR(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModeLocal, "auto")
	enabled := true
	f.cfg.Delivery.PR = &enabled
	if options := f.executor.options(nil); options.CreatePR {
		t.Fatal("executor não deveria forçar CreatePR")
	}
}

func TestControlRerunKeepsLocalMode(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModePR, "auto")
	previous := f.seedPausedRun(t, "run-rerun-local", pipeline.DeliveryModeLocal, false)

	result, err := f.executeAction(t, ActionRerun, previous.ID, nil)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	newRunID, _ := result["run_id"].(string)
	if newRunID == "" || newRunID == previous.ID {
		t.Fatalf("rerun não criou run nova: %+v", result)
	}
	if result["pr_url"] != "" {
		t.Fatalf("rerun local criou PR: %+v", result)
	}
	loaded, err := pipeline.LoadRun(f.cfg, newRunID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != pipeline.DeliveryModeLocal {
		t.Fatalf("DeliveryMode = %q", loaded.DeliveryMode)
	}
	if loaded.Delivery == nil || loaded.Delivery.Kind != "local" || loaded.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	if loaded.PRURL != "" {
		t.Fatalf("PRURL = %q", loaded.PRURL)
	}
}

func TestControlRerunKeepsNoneMode(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModePR, "auto")
	previous := f.seedPausedRun(t, "run-rerun-none", pipeline.DeliveryModeNone, false)

	result, err := f.executeAction(t, ActionRerun, previous.ID, nil)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	newRunID, _ := result["run_id"].(string)
	if newRunID == "" || newRunID == previous.ID {
		t.Fatalf("rerun não criou run nova: %+v", result)
	}
	loaded, err := pipeline.LoadRun(f.cfg, newRunID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != pipeline.DeliveryModeNone {
		t.Fatalf("DeliveryMode = %q", loaded.DeliveryMode)
	}
	if loaded.Delivery != nil || loaded.PRURL != "" {
		t.Fatalf("none deveria concluir sem entrega: %+v %q", loaded.Delivery, loaded.PRURL)
	}
}

func TestControlRerunKeepsPRMode(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModeLocal, "manual")
	f.addGitHubRemote(t)
	installControlFakeGHCreate(t, "https://github.com/owner/repo/pull/21")
	previous := f.seedPausedRun(t, "run-rerun-pr", pipeline.DeliveryModePR, true)

	result, err := f.executeAction(t, ActionRerun, previous.ID, nil)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	newRunID, _ := result["run_id"].(string)
	if newRunID == "" || newRunID == previous.ID {
		t.Fatalf("rerun não criou run nova: %+v", result)
	}
	if result["pr_url"] != "https://github.com/owner/repo/pull/21" {
		t.Fatalf("result = %+v", result)
	}
	loaded, err := pipeline.LoadRun(f.cfg, newRunID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != pipeline.DeliveryModePR || loaded.PRURL == "" {
		t.Fatalf("mode=%q pr=%q", loaded.DeliveryMode, loaded.PRURL)
	}
	if loaded.Delivery == nil || loaded.Delivery.Kind != "pull_request" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
}

func TestControlRerunBypassesTaskCheck(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModeLocal, "auto")
	previous := f.seedPausedRun(t, "run-rerun-bypass", pipeline.DeliveryModeLocal, false)
	record, found := f.store.FindByRunID(previous.ID)
	if !found || record.Status != "paused" {
		t.Fatalf("registro semeado = %+v %v", record, found)
	}

	result, err := f.executeAction(t, ActionRerun, previous.ID, nil)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	status, _ := result["status"].(string)
	if status == "skipped" || status == "paused" || status == "queued" {
		t.Fatalf("rerun deveria bypassar o Check, status = %q (%+v)", status, result)
	}
	newRunID, _ := result["run_id"].(string)
	if newRunID == "" || newRunID == previous.ID {
		t.Fatalf("rerun não criou run nova: %+v", result)
	}
}

func TestControlRerunLegacyRunBackfillsCodebase(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModeLocal, "auto")
	bare := f.addGitHubRemote(t)
	previous := f.seedPausedRun(t, "run-rerun-legacy", "", false)
	previous.BaseBranch = ""
	previous.CodebaseProvider = ""
	previous.CodebaseRemote = ""
	if err := pipeline.SaveRun(f.cfg, previous); err != nil {
		t.Fatal(err)
	}

	result, err := f.executeAction(t, ActionRerun, previous.ID, nil)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	newRunID, _ := result["run_id"].(string)
	if newRunID == "" || newRunID == previous.ID {
		t.Fatalf("rerun não criou run nova: %+v", result)
	}
	backfilled, err := pipeline.LoadRun(f.cfg, previous.ID)
	if err != nil {
		t.Fatal(err)
	}
	if backfilled.DeliveryMode != pipeline.DeliveryModeLocal {
		t.Fatalf("run antiga DeliveryMode = %q", backfilled.DeliveryMode)
	}
	if backfilled.CodebaseProvider != "github" || backfilled.CodebaseRemote != "origin" || backfilled.BaseBranch != "main" {
		t.Fatalf("run antiga sem backfill: %+v", backfilled)
	}
	loaded, err := pipeline.LoadRun(f.cfg, newRunID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != pipeline.DeliveryModeLocal || loaded.CodebaseProvider != "github" {
		t.Fatalf("run nova mode=%q provider=%q", loaded.DeliveryMode, loaded.CodebaseProvider)
	}
	if loaded.Delivery == nil || loaded.Delivery.Kind != "local" || loaded.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	if loaded.PRURL != "" {
		t.Fatalf("PRURL = %q", loaded.PRURL)
	}
	localHead := strings.TrimSpace(controlGit(t, f.repo, "rev-parse", "main"))
	out := strings.TrimSpace(controlGit(t, f.repo, "ls-remote", "origin", "refs/heads/main"))
	fields := strings.Fields(out)
	if len(fields) == 0 || fields[0] != localHead {
		t.Fatalf("main remoto = %q, esperado %q (bare %s)", out, localHead, bare)
	}
}

func installControlFakeGHCreate(t *testing.T, prURL string) {
	t.Helper()
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1 $2\" in\n  \"pr create\") echo %q ;;\n  *) echo '{}' ;;\nesac\n", prURL)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}
