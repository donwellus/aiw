package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/cleanup"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

func setupCleanupRunProject(t *testing.T, merge string, gates string, cleanupBlock string) (string, *config.Config) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "demo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repo)

	if err := os.MkdirAll(filepath.Join(root, "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	task := `---
id: 001
title: Tarefa demo
repo: ./demo
---
Implemente algo simples para validar o cleanup.
`
	if err := os.WriteFile(filepath.Join(root, "tasks", "001.md"), []byte(task), 0o644); err != nil {
		t.Fatal(err)
	}

	yaml := fmt.Sprintf(`engines:
  fake: {driver: fake}
defaults:
  engine: fake
  timeout: 1m
  budget_usd: 5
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
  gates:
%s
delivery:
  mode: local
  merge: %s
  require_ci: false
cleanup:
%s
`, gates, merge, cleanupBlock)
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	return root, cfg
}

func latestRun(t *testing.T, cfg *config.Config) *pipeline.RunState {
	t.Helper()
	entries, err := os.ReadDir(cfg.RunsDir())
	if err != nil {
		t.Fatal(err)
	}
	var latest *pipeline.RunState
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		run, err := pipeline.LoadRun(cfg, entry.Name())
		if err != nil {
			continue
		}
		if latest == nil || run.CreatedAt.After(latest.CreatedAt) {
			latest = run
		}
	}
	if latest == nil {
		t.Fatal("nenhuma run encontrada")
	}
	return latest
}

func assertRunCleaned(t *testing.T, cfg *config.Config, run *pipeline.RunState) {
	t.Helper()
	if _, err := os.Stat(run.Worktree); !os.IsNotExist(err) {
		t.Fatalf("worktree %s deveria ter sido removido: %v", run.Worktree, err)
	}
	if ok, err := worktree.BranchExists(context.Background(), run.Repo, run.Branch); err != nil || ok {
		t.Fatalf("branch %s deveria ter sido removida: %v %v", run.Branch, ok, err)
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok {
		t.Fatal("cleanup.json não criado")
	}
	if record.Trigger != "on_success" || record.RunID != run.ID {
		t.Fatalf("record inesperado: %+v", record)
	}
	if record.Summary.WorktreesRemoved != 1 {
		t.Fatalf("worktree não contabilizado: %+v", record.Summary)
	}
}

func TestRunCommandCleanupOnSuccess(t *testing.T) {
	root, cfg := setupCleanupRunProject(t, "auto", "    spec: auto\n    plan: auto\n", "  enabled: true\n  interval: 0\n")
	out, err := executeRoot(t, "--root", root, "run", "--task", "tasks/001.md", "--auto")
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if !strings.Contains(out, "concluída") {
		t.Fatalf("run não concluiu:\n%s", out)
	}
	run := latestRun(t, cfg)
	if run.Status != "succeeded" || run.Delivery == nil || run.Delivery.Status != "merged" {
		t.Fatalf("run inesperada: status=%s delivery=%+v", run.Status, run.Delivery)
	}
	assertRunCleaned(t, cfg, run)
}

func TestRunCommandCleanupFailureNonFatal(t *testing.T) {
	root, cfg := setupCleanupRunProject(t, "auto", "    spec: auto\n    plan: auto\n", "  enabled: true\n  interval: 0\n")
	original := cleanupOnSuccess
	cleanupOnSuccess = func(context.Context, *config.Config, *state.Store, string, cleanup.State) (*clean.Result, error) {
		return nil, errors.New("cleanup simulado falhou")
	}
	defer func() { cleanupOnSuccess = original }()

	out, err := executeRoot(t, "--root", root, "run", "--task", "tasks/001.md", "--auto")
	if err != nil {
		t.Fatalf("falha de cleanup não pode mudar o exit code: %v\n%s", err, out)
	}
	run := latestRun(t, cfg)
	if run.Status != "succeeded" {
		t.Fatalf("status alterado por falha de cleanup: %s", run.Status)
	}
	// O seam substitui OnSuccess inteiro; o contrato testado aqui é apenas
	// que o erro não muda o exit code nem o status da run.
}

func TestMergeCommandCleanupOnSuccess(t *testing.T) {
	root, cfg := setupCleanupRunProject(t, "manual", "    spec: auto\n    plan: auto\n", "  enabled: true\n  interval: 0\n")
	out, err := executeRoot(t, "--root", root, "run", "--task", "tasks/001.md", "--auto")
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	run := latestRun(t, cfg)
	if run.Delivery == nil || run.Delivery.Status != "manual_review" {
		t.Fatalf("delivery deveria estar em manual_review: %+v", run.Delivery)
	}
	out, err = executeRoot(t, "--root", root, "merge", run.ID)
	if err != nil {
		t.Fatalf("merge: %v\n%s", err, out)
	}
	merged := latestRun(t, cfg)
	if merged.Status != "succeeded" || merged.Delivery == nil || merged.Delivery.Status != "merged" {
		t.Fatalf("run após merge: %s %+v", merged.Status, merged.Delivery)
	}
	assertRunCleaned(t, cfg, merged)
}

func TestResumeCommandCleanupOnSuccess(t *testing.T) {
	t.Setenv("AIW_NONINTERACTIVE", "1")
	root, cfg := setupCleanupRunProject(t, "auto", "    spec: true\n    plan: false\n", "  enabled: true\n  interval: 0\n")
	out, err := executeRoot(t, "--root", root, "run", "--task", "tasks/001.md")
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	run := latestRun(t, cfg)
	if run.Status != "paused" {
		t.Fatalf("run deveria estar pausada: %s", run.Status)
	}
	run.Gates["spec"] = "approved"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	out, err = executeRoot(t, "--root", root, "resume", run.ID, "--auto")
	if err != nil {
		t.Fatalf("resume: %v\n%s", err, out)
	}
	resumed := latestRun(t, cfg)
	if resumed.Status != "succeeded" {
		t.Fatalf("run após resume: %s", resumed.Status)
	}
	assertRunCleaned(t, cfg, resumed)
}

func TestResumeAllCommandCleanupOnSuccess(t *testing.T) {
	t.Setenv("AIW_NONINTERACTIVE", "1")
	root, cfg := setupCleanupRunProject(t, "auto", "    spec: true\n    plan: false\n", "  enabled: true\n  interval: 0\n")
	out, err := executeRoot(t, "--root", root, "run", "--task", "tasks/001.md")
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	run := latestRun(t, cfg)
	if run.Status != "paused" {
		t.Fatalf("run deveria estar pausada: %s", run.Status)
	}
	run.Gates["spec"] = "approved"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	out, err = executeRoot(t, "--root", root, "resume", "--all", "--auto")
	if err != nil {
		t.Fatalf("resume --all: %v\n%s", err, out)
	}
	resumed := latestRun(t, cfg)
	if resumed.Status != "succeeded" {
		t.Fatalf("run após resume --all: %s", resumed.Status)
	}
	assertRunCleaned(t, cfg, resumed)
}

func TestWorkCommandCleanupOnSuccess(t *testing.T) {
	root, cfg := setupCleanupRunProject(t, "auto", "    spec: auto\n    plan: auto\n", "  enabled: true\n  interval: 0\n")
	out, err := executeRoot(t, "--root", root, "work", "--auto")
	if err != nil {
		t.Fatalf("work: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ok run=") {
		t.Fatalf("work não concluiu:\n%s", out)
	}
	run := latestRun(t, cfg)
	if run.Status != "succeeded" || run.Delivery == nil || run.Delivery.Status != "merged" {
		t.Fatalf("run inesperada: status=%s delivery=%+v", run.Status, run.Delivery)
	}
	assertRunCleaned(t, cfg, run)
}

func TestCleanupHooksRespectDisabledAndDrain(t *testing.T) {
	var called []string
	original := cleanupOnSuccess
	cleanupOnSuccess = func(_ context.Context, _ *config.Config, _ *state.Store, runID string, _ cleanup.State) (*clean.Result, error) {
		called = append(called, runID)
		return &clean.Result{}, nil
	}
	defer func() { cleanupOnSuccess = original }()

	root := t.TempDir()
	cfg := &config.Config{Root: root}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	cleanupAfterSuccess(context.Background(), cfg, store, "run-disabled")
	if len(called) != 0 {
		t.Fatalf("enabled=false deveria ser no-op: %v", called)
	}

	cfg.Cleanup.Enabled = true
	onSuccess := true
	cfg.Cleanup.OnSuccess = &onSuccess
	cleanupSucceededOutcomes(context.Background(), cfg, store, []runner.Outcome{
		{Status: "succeeded", RunID: "run-1"},
		{Status: "failed", RunID: "run-2"},
		{Status: "paused", RunID: "run-3"},
	})
	if len(called) != 1 || called[0] != "run-1" {
		t.Fatalf("outcomes inesperados: %v", called)
	}

	if err := pause.Set(cfg.DataDir(), "teste"); err != nil {
		t.Fatal(err)
	}
	called = nil
	cleanupSucceededOutcomes(context.Background(), cfg, store, []runner.Outcome{{Status: "succeeded", RunID: "run-4"}})
	if len(called) != 0 {
		t.Fatalf("pausa deveria impedir cleanup: %v", called)
	}
}
