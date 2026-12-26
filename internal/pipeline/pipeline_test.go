package pipeline

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/source/folder"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func setupProject(t *testing.T, gates string) (string, *config.Config, source.Ref, *source.Task) {
	t.Helper()
	root := t.TempDir()

	cfgYAML := `engines:
  fake:
    driver: fake
defaults:
  engine: fake
  timeout: 1m
  budget_usd: 5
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
` + gates + `delivery:
  merge: auto
  require_ci: false
`
	writeTestFile(t, filepath.Join(root, ".aiw", "config.yaml"), cfgYAML)
	writeTestFile(t, filepath.Join(root, "tasks", "001.md"), `---
id: 001
title: Tarefa de demonstração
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
	runTestGit(t, repo, "init", "-b", "main")
	runTestGit(t, repo, "config", "user.email", "test@example.com")
	runTestGit(t, repo, "config", "user.name", "Test")
	writeTestFile(t, filepath.Join(repo, "README.md"), "# demo\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "initial")

	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	driver, err := folder.New("folder", root, cfg.Sources["folder"])
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	refs, err := driver.List(ctx, source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 {
		t.Fatalf("refs = %d", len(refs))
	}
	task, err := driver.Fetch(ctx, refs[0])
	if err != nil {
		t.Fatal(err)
	}
	return root, cfg, refs[0], task
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runTestGit(t *testing.T, dir string, args ...string) string {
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

func TestRunEndToEndWithFakeEngine(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	recorder := telemetry.NewRecorder()
	p := New(cfg)
	p.Telemetry = recorder

	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("status = %q", res.Status)
	}

	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatalf("LoadRun: %v", err)
	}
	if run.Status != "succeeded" {
		t.Fatalf("run.status = %q (erro: %s)", run.Status, run.Error)
	}
	for _, name := range []string{"spec.md", "plan.md", "implement.md", "test.log", "diff.patch", "review.md", "deliver.md"} {
		if _, err := os.Stat(filepath.Join(run.Artifacts[name])); err != nil {
			t.Fatalf("artefato %s ausente: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(res.Worktree, "AIW_FAKE_CHANGE.md")); err != nil {
		t.Fatalf("mudança do fake ausente: %v", err)
	}
	log := runTestGit(t, res.Worktree, "log", "--oneline", "-1")
	if !strings.Contains(log, "feat(fake): metadado de PR") {
		t.Fatalf("commit não criado: %q", log)
	}
	if strings.Contains(log, "aiw:") {
		t.Fatalf("commit não pode usar prefixo aiw:: %q", log)
	}

	if _, err := os.Stat(filepath.Join(root, "tasks", "001.md")); !os.IsNotExist(err) {
		t.Fatal("tarefa deveria ter sido movida para done")
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "done", "001.md")); err != nil {
		t.Fatalf("tarefa não está em done: %v", err)
	}

	if _, err := os.Stat(filepath.Join(cfg.RunsDir(), res.RunID, "events.jsonl")); err != nil {
		t.Fatalf("events.jsonl ausente: %v", err)
	}

	traces := recorder.Traces()
	if len(traces) != 1 {
		t.Fatalf("traces = %d", len(traces))
	}
	spans := map[string]bool{}
	for _, span := range traces[0].Spans {
		spans[span.Name] = true
	}
	for _, stage := range []string{"stage.requirements", "stage.architect", "stage.implement", "stage.test", "stage.review", "stage.deliver"} {
		if !spans[stage] {
			t.Fatalf("span %s ausente (spans: %v)", stage, spans)
		}
	}
	if len(traces[0].Scores) == 0 || traces[0].Scores[0].Value != 1 {
		t.Fatalf("score de sucesso ausente: %+v", traces[0].Scores)
	}
}

func TestPausedGateAndResume(t *testing.T) {
	t.Setenv("AIW_NONINTERACTIVE", "1")
	root, cfg, ref, task := setupProject(t, "    spec: true\n    plan: false\n")
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{})
	if err == nil || !strings.Contains(err.Error(), "pausada") {
		t.Fatalf("esperava ErrPaused, obtive %v", err)
	}
	if res == nil {
		t.Fatal("resultado vazio")
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" {
		t.Fatalf("status = %q", run.Status)
	}
	if run.Gates["spec"] != "pending" {
		t.Fatalf("gate spec = %q", run.Gates["spec"])
	}
	run.Gates["spec"] = "approved"
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	p2 := New(cfg)
	p2.Telemetry = telemetry.NewRecorder()
	resumed, err := p2.Resume(context.Background(), res.RunID, Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Status != "succeeded" {
		t.Fatalf("status após resume = %q", resumed.Status)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "done", "001.md")); err != nil {
		t.Fatalf("tarefa não foi movida após resume: %v", err)
	}
}

func TestSyncBaseIfNeededMergesMain(t *testing.T) {
	t.Parallel()
	root, cfg, _, _ := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	ctx := context.Background()
	wt, err := worktree.Create(ctx, repo, cfg.DataDir(), "run-base-sync", "")
	if err != nil {
		t.Fatal(err)
	}
	run := &RunState{
		ID:         "run-base-sync",
		Repo:       repo,
		Worktree:   wt.Path,
		Branch:     wt.Branch,
		BaseCommit: wt.BaseCommit,
		Status:     "needs_input",
		Stage:      "intake",
	}
	if err := os.MkdirAll(filepath.Join(cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(repo, "base.txt"), "main\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "main advance")

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.base-sync"})
	if err := p.syncBaseIfNeeded(ctx, run, trace, Options{SyncBase: true}, 1); err != nil {
		t.Fatal(err)
	}
	if run.BaseSync == nil || run.BaseSync.Status != "synced" || run.BaseSync.FromCommit == run.BaseCommit {
		t.Fatalf("base_sync = %+v", run.BaseSync)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "base.txt")); err != nil {
		t.Fatalf("main não foi trazida para o worktree: %v", err)
	}
	if behind, _, err := wt.BaseBehind(ctx, "main"); err != nil || behind {
		t.Fatalf("worktree continua atrás: %v %v", behind, err)
	}
}

func TestSyncBaseConflictStopsForHuman(t *testing.T) {
	t.Parallel()
	root, cfg, _, _ := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	ctx := context.Background()
	wt, err := worktree.Create(ctx, repo, cfg.DataDir(), "run-base-conflict", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "README.md"), []byte("branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(ctx, "aiw: branch"); err != nil {
		t.Fatal(err)
	}
	run := &RunState{
		ID:         "run-base-conflict",
		Repo:       repo,
		Worktree:   wt.Path,
		Branch:     wt.Branch,
		BaseCommit: wt.BaseCommit,
		Status:     "needs_input",
		Stage:      "intake",
	}
	if err := os.MkdirAll(filepath.Join(cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(repo, "README.md"), "main\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "main change")

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.base-conflict"})
	err = p.syncBaseIfNeeded(ctx, run, trace, Options{SyncBase: true}, 1)
	if !errors.Is(err, ErrNeedsInput) {
		t.Fatalf("esperava ErrNeedsInput, obtive %v", err)
	}
	if run.BaseSync == nil || run.BaseSync.Status != "conflict" || len(run.BaseSync.ConflictFiles) != 1 {
		t.Fatalf("base_sync = %+v", run.BaseSync)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "base-conflict.md")); err != nil {
		t.Fatalf("base-conflict.md ausente: %v", err)
	}
	if files, err := wt.ConflictFiles(ctx); err != nil || len(files) != 0 {
		t.Fatalf("merge deveria ter sido abortado: %+v, %v", files, err)
	}
}

func TestManualLocalDeliveryReviewAndMerge(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Merge = "manual"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	repo := filepath.Join(root, "demo")
	taskPath := filepath.Join(root, "tasks", "001.md")
	res, err := p.Run(context.Background(), task, ref, repo, Options{})
	if !errors.Is(err, ErrDeliveryPending) || res == nil || res.Status != "paused" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Delivery == nil || run.Delivery.Status != "manual_review" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	if _, err := os.Stat(taskPath); err != nil {
		t.Fatalf("task não deveria ter ido para done: %v", err)
	}
	mainBefore := run.BaseCommit
	if _, err := os.Stat(filepath.Join(cfg.RunsDir(), res.RunID, "diff.patch")); err != nil {
		t.Fatalf("diff.patch ausente: %v", err)
	}
	if _, err := p.MergeLocal(context.Background(), res.RunID); err != nil {
		t.Fatal(err)
	}
	run, err = LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "succeeded" || run.Delivery.Status != "merged" {
		t.Fatalf("run = %s delivery=%+v", run.Status, run.Delivery)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "done", "001.md")); err != nil {
		t.Fatalf("task não foi para done após merge: %v", err)
	}
	head := runTestGit(t, repo, "rev-parse", "main")
	if strings.TrimSpace(head) == mainBefore {
		t.Fatal("main não avançou")
	}
	if _, err := os.Stat(filepath.Join(repo, "AIW_FAKE_CHANGE.md")); err != nil {
		t.Fatalf("código não foi integrado na main: %v", err)
	}
	if _, err := p.MergeLocal(context.Background(), res.RunID); err != nil {
		t.Fatalf("merge local repetido: %v", err)
	}
}

func TestLocalPushFailureKeepsTaskPending(t *testing.T) {
	t.Parallel()
	root, cfg, _, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRejectingRemote(t, repo, "origin")
	task.Source = "github"
	ref := source.Ref{Source: "github", ID: task.ExternalID}
	cfg.Sources["github"] = config.SourceConfig{Driver: "github", Repo: "owner/repo", RepoPath: repo}
	cfg.DefaultSource = "github"
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.Merge = "auto"
	cfg.Codebase.Remote = "origin"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, repo, Options{})
	if !errors.Is(err, ErrDeliveryPending) || res == nil || res.Status != "paused" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	for _, want := range []string{"push de main", `remote "origin"`, "task não foi concluída"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModeLocal {
		t.Fatalf("DeliveryMode = %q", run.DeliveryMode)
	}
	if run.Delivery == nil || run.Delivery.Status != "push_failed" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	if run.Delivery.Provider != "github" {
		t.Fatalf("Delivery.Provider = %q", run.Delivery.Provider)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "done", "001.md")); !os.IsNotExist(err) {
		t.Fatalf("task não deveria ir para done sem push: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "001.md")); err != nil {
		t.Fatalf("task deveria continuar no inbox: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "AIW_FAKE_CHANGE.md")); err != nil {
		t.Fatalf("main local deveria permanecer avançada: %v", err)
	}
}

func TestLegacyPRPointerDoesNotForcePRWithAutoMode(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	enabled := true
	cfg.Delivery.PR = &enabled
	cfg.Delivery.Mode = DeliveryModeAuto
	cfg.Delivery.Merge = "auto"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModeLocal {
		t.Fatalf("DeliveryMode = %q", run.DeliveryMode)
	}
	if run.CreatePR || run.PRURL != "" {
		t.Fatalf("ponteiro legado não deveria criar PR: create_pr=%v pr=%q", run.CreatePR, run.PRURL)
	}
	if run.Delivery == nil || run.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	if run.Delivery.Kind != "local" {
		t.Fatalf("Delivery.Kind = %q", run.Delivery.Kind)
	}
}

func TestIntakeNeedsInput(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	task.Description += "\nneeds-input"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{})
	if !errors.Is(err, ErrNeedsInput) {
		t.Fatalf("esperava ErrNeedsInput, obtive %v", err)
	}
	if res == nil || res.Status != "needs_input" {
		t.Fatalf("resultado inesperado: %+v", res)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "needs_input" {
		t.Fatalf("status = %q", run.Status)
	}
	if run.Gates["intake"] == "approved" {
		t.Fatal("intake não deveria estar aprovado")
	}
	questions, err := os.ReadFile(filepath.Join(cfg.RunsDir(), res.RunID, "questions.md"))
	if err != nil {
		t.Fatalf("questions.md ausente: %v", err)
	}
	if !strings.Contains(string(questions), "pergunta") && !strings.Contains(string(questions), "critérios") {
		t.Fatalf("questions.md inesperado: %s", questions)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "001.md")); err != nil {
		t.Fatalf("tarefa não deveria ter sido movida: %v", err)
	}
}

func TestResumeNeedsInputWithBaseSync(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	task.Description += "\nneeds-input"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{})
	if !errors.Is(err, ErrNeedsInput) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if _, err := p.Resume(context.Background(), res.RunID, Options{}); err == nil {
		t.Fatal("resume de needs_input sem allow deveria falhar")
	}
	repo := filepath.Join(root, "demo")
	writeTestFile(t, filepath.Join(repo, "base.txt"), "main\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "main advance")

	p2 := New(cfg)
	p2.Telemetry = telemetry.NewRecorder()
	_, _ = p2.Resume(context.Background(), res.RunID, Options{AllowNeedsInput: true})
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.BaseSync == nil || run.BaseSync.Status != "synced" {
		t.Fatalf("base_sync = %+v", run.BaseSync)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, "base.txt")); err != nil {
		t.Fatalf("base não foi sincronizada: %v", err)
	}
}

func TestIntakeRiskyLabelEscalatesToHuman(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	task.Labels = append(task.Labels, "risk:high")
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{})
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("esperava ErrPaused, obtive %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" || run.Gates["intake"] != "escalated" {
		t.Fatalf("estado inesperado: status=%q gate=%q", run.Status, run.Gates["intake"])
	}

	run.Gates["intake"] = "approved"
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p2 := New(cfg)
	p2.Telemetry = telemetry.NewRecorder()
	resumed, err := p2.Resume(context.Background(), res.RunID, Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Status != "succeeded" {
		t.Fatalf("status após resume = %q", resumed.Status)
	}
}

func TestRunDrainPausesAtStageBoundary(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	drain := make(chan struct{})
	close(drain)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{Drain: drain})
	if !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("esperava ErrPauseRequested, obtive %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" {
		t.Fatalf("status = %q", run.Status)
	}
	for _, stage := range run.Stages {
		if stage.Status != "pending" {
			t.Fatalf("nenhum estágio deveria iniciar: %+v", run.Stages)
		}
	}
}

func TestRunDrainFilePausesAtStageBoundary(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	if err := draining.Write(cfg.DataDir(), draining.State{PID: 1, Reason: "stop"}); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{DrainFile: true})
	if !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("esperava ErrPauseRequested, obtive %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" {
		t.Fatalf("status = %q", run.Status)
	}
	for _, stage := range run.Stages {
		if stage.Status != "pending" {
			t.Fatalf("nenhum estágio deveria iniciar: %+v", run.Stages)
		}
	}
}

func TestDrainFileIgnoredWithoutOption(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	if err := draining.Write(cfg.DataDir(), draining.State{PID: 1, Reason: "stop"}); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{})
	if errors.Is(err, ErrPauseRequested) {
		t.Fatal("drain residual não deveria pausar sem Options.DrainFile")
	}
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("status = %q", res.Status)
	}
}

func TestDrainFileReversibility(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	if err := draining.Write(cfg.DataDir(), draining.State{PID: 1, Reason: "stop"}); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{DrainFile: true})
	if !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("esperava ErrPauseRequested, obtive %v", err)
	}
	if err := draining.Clear(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	p2 := New(cfg)
	p2.Telemetry = telemetry.NewRecorder()
	resumed, err := p2.Resume(context.Background(), res.RunID, Options{AutoApprove: true, DrainFile: true})
	if err != nil {
		t.Fatalf("Resume após limpar drain: %v", err)
	}
	if resumed.Status != "succeeded" {
		t.Fatalf("status após resume = %q", resumed.Status)
	}
}

func TestValidatorEscalatesAfterMaxRounds(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	task.Title += " validator-rejects"
	cfg.Defaults.MaxGateRounds = 2
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{})
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("esperava ErrPaused, obtive %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" || run.Gates["spec"] != "escalated" {
		t.Fatalf("estado inesperado: status=%q gate=%q", run.Status, run.Gates["spec"])
	}
	review, err := os.ReadFile(filepath.Join(cfg.RunsDir(), res.RunID, "spec-review.md"))
	if err != nil {
		t.Fatalf("spec-review.md ausente: %v", err)
	}
	if !strings.Contains(strings.ToUpper(string(review)), "DECISION: REJECTED") {
		t.Fatalf("review inesperado: %s", review)
	}

	run.Gates["spec"] = "approved"
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p2 := New(cfg)
	p2.Telemetry = telemetry.NewRecorder()
	resumed, err := p2.Resume(context.Background(), res.RunID, Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Status != "succeeded" {
		t.Fatalf("status após resume = %q", resumed.Status)
	}
}

func TestIntakeRiskyLabelWithAutoApprove(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	task.Labels = append(task.Labels, "risk:high")
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Run com --auto: %v", err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("status = %q", res.Status)
	}
}

func TestPRBodyLinkLine(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Sources: map[string]config.SourceConfig{
		"github": {Driver: "github"},
		"linear": {Driver: "linear"},
		"folder": {Driver: "folder"},
		"jira":   {Driver: "jira"},
	}}
	p := &Pipeline{Cfg: cfg}

	cases := []struct {
		name       string
		runSource  string
		taskSource string
		externalID string
		wantLine   string
	}{
		{name: "github-numeric", runSource: "github", taskSource: "github", externalID: "123", wantLine: "Closes #123"},
		{name: "github-hash", runSource: "github", taskSource: "github", externalID: "#123", wantLine: "Closes #123"},
		{name: "github-spaces", runSource: "github", taskSource: "github", externalID: "  #123  ", wantLine: "Closes #123"},
		{name: "github-nonnumeric", runSource: "github", taskSource: "github", externalID: "ENG-123", wantLine: ""},
		{name: "github-empty", runSource: "github", taskSource: "github", externalID: "", wantLine: ""},
		{name: "github-negative", runSource: "github", taskSource: "github", externalID: "-1", wantLine: "Closes #-1"},
		{name: "github-zero", runSource: "github", taskSource: "github", externalID: "0", wantLine: "Closes #0"},
		{name: "github-leading-zeros", runSource: "github", taskSource: "github", externalID: "0012", wantLine: "Closes #0012"},
		{name: "linear-canonical", runSource: "linear", taskSource: "linear", externalID: "ENG-123", wantLine: "Fixes ENG-123"},
		{name: "linear-lowercase", runSource: "linear", taskSource: "linear", externalID: "eng-123", wantLine: "Fixes eng-123"},
		{name: "linear-no-separator", runSource: "linear", taskSource: "linear", externalID: "ENG", wantLine: ""},
		{name: "linear-no-number", runSource: "linear", taskSource: "linear", externalID: "ENG-", wantLine: ""},
		{name: "linear-nonnumeric-suffix", runSource: "linear", taskSource: "linear", externalID: "ENG-abc", wantLine: ""},
		{name: "linear-empty-prefix", runSource: "linear", taskSource: "linear", externalID: "-123", wantLine: ""},
		{name: "linear-multi-hyphen", runSource: "linear", taskSource: "linear", externalID: "ENG-12-3", wantLine: ""},
		{name: "linear-empty", runSource: "linear", taskSource: "linear", externalID: "", wantLine: ""},
		{name: "unknown-source", runSource: "mystery", taskSource: "mystery", externalID: "ENG-123", wantLine: ""},
		{name: "folder-source", runSource: "folder", taskSource: "folder", externalID: "6", wantLine: ""},
		{name: "jira-source", runSource: "jira", taskSource: "jira", externalID: "APP-1", wantLine: ""},
		{name: "source-fallback", runSource: "", taskSource: "github", externalID: "123", wantLine: "Closes #123"},
		{name: "empty-source-no-default", runSource: "", taskSource: "", externalID: "123", wantLine: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := &RunState{
				ID:     "run-1",
				Source: tc.runSource,
				Branch: "aiw/run-1",
				Task:   source.Task{Source: tc.taskSource, ExternalID: tc.externalID, Title: "Tarefa"},
			}
			body := p.prBody(run, "# Spec\n")
			if !strings.HasPrefix(body, "## Tarefa\n\nTarefa (") {
				t.Fatalf("template do body mudou:\n%s", body)
			}
			if tc.wantLine == "" {
				if strings.Contains(body, "Closes #") || strings.Contains(body, "Fixes ") {
					t.Fatalf("body não deveria ter referência:\n%s", body)
				}
				return
			}
			if n := strings.Count(body, "Closes #") + strings.Count(body, "Fixes "); n != 1 {
				t.Fatalf("referências = %d, quer exatamente 1:\n%s", n, body)
			}
			if !strings.Contains(body, tc.wantLine) {
				t.Fatalf("body sem %q:\n%s", tc.wantLine, body)
			}
			if !strings.HasSuffix(body, "\n"+tc.wantLine+"\n") {
				t.Fatalf("linha de referência não está no fim do body:\n%q", body)
			}
			if strings.HasPrefix(tc.wantLine, "Closes #") && strings.Contains(body, "Fixes ") {
				t.Fatalf("vazamento de Fixes em PR GitHub:\n%s", body)
			}
			if strings.HasPrefix(tc.wantLine, "Fixes ") && strings.Contains(body, "Closes #") {
				t.Fatalf("vazamento de Closes # em PR Linear:\n%s", body)
			}
		})
	}
}

func TestPRBodyGitHubRegression(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Sources: map[string]config.SourceConfig{
		"github": {Driver: "github"},
	}}
	p := &Pipeline{Cfg: cfg}
	run := &RunState{
		ID:     "run-1",
		Source: "github",
		Branch: "aiw/run-1",
		Task:   source.Task{Source: "github", ExternalID: "123", Title: "Tarefa X"},
	}
	run.Usage.CostUSD = 1.25
	body := p.prBody(run, "# Spec\n")
	want := "## Tarefa\n\nTarefa X (123)\n\n## Run\n\n" +
		"- id: run-1\n- branch: aiw/run-1\n- custo: US$ 1.25\n\n" +
		"## Spec\n\n# Spec\n\n\nCloses #123\n"
	if body != want {
		t.Fatalf("body GitHub regrediu:\n got %q\nwant %q", body, want)
	}
}

func TestParseIntakeJoinsWrappedItemsAndSeparatesAssumptions(t *testing.T) {
	t.Parallel()
	text := `# Intake

## Decisões assumidas

- Timeout fixo de 2000 ms; configuração
  fica para depois.
- Usar SQLite local.

## Perguntas bloqueantes

Nenhuma pergunta bloqueante.

## Critérios de aceite

- O painel mostra o diagnóstico
  mesmo com o worker morto.

DECISION: READY
RISK: LOW
`
	verdict := parseIntake(text)
	if verdict.Decision != "READY" || verdict.Risk != "LOW" {
		t.Fatalf("verdict = %+v", verdict)
	}
	if len(verdict.Assumptions) != 2 || !strings.Contains(verdict.Assumptions[0], "configuração fica") {
		t.Fatalf("assumptions = %#v", verdict.Assumptions)
	}
	if len(verdict.Questions) != 0 {
		t.Fatalf("questions = %#v", verdict.Questions)
	}
	if len(verdict.Acceptance) != 1 || !strings.Contains(verdict.Acceptance[0], "worker morto") {
		t.Fatalf("acceptance = %#v", verdict.Acceptance)
	}
}

func TestIntakeReadyDoesNotBlockOnNonBlockingQuestions(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Intake: config.IntakeConfig{MinDescriptionChars: 10}}
	p := &Pipeline{Cfg: cfg}
	run := &RunState{Task: source.Task{
		Description: "Descrição suficientemente longa para o intake.",
		Acceptance:  []string{"Critério verificável."},
	}}
	verdict := intakeVerdict{
		Decision:  "READY",
		Questions: []string{"Qual timeout usar?", "Como detectar SW antigo?"},
	}
	if reasons := p.intakeBlockingReasons(run, verdict); len(reasons) != 0 {
		t.Fatalf("READY com perguntas não bloqueantes parou: %v", reasons)
	}
	verdict.Decision = "NEEDS_INPUT"
	reasons := p.intakeBlockingReasons(run, verdict)
	if len(reasons) == 0 {
		t.Fatal("NEEDS_INPUT deveria bloquear")
	}
}

func TestEvaluatePRStatus(t *testing.T) {
	t.Parallel()
	yes := true
	cfg := &config.Config{Delivery: config.DeliveryConfig{
		RequireCI:      &yes,
		RequiredChecks: []string{"verify", "security"},
		ExternalReview: "ignore",
	}}
	p := &Pipeline{Cfg: cfg}
	status := prStatus{
		State:     "OPEN",
		Mergeable: "MERGEABLE",
		StatusChecks: []prCheck{
			{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"},
			{Name: "security", Status: "COMPLETED", Conclusion: "SUCCESS"},
		},
	}
	if ready, pending, reason := p.evaluatePRStatus(status); !ready || pending || reason != "" {
		t.Fatalf("status pronto inesperado: ready=%v pending=%v reason=%q", ready, pending, reason)
	}
	status.StatusChecks[0].Conclusion = ""
	status.StatusChecks[0].Status = "IN_PROGRESS"
	if ready, pending, reason := p.evaluatePRStatus(status); ready || !pending || reason != "" {
		t.Fatalf("status pendente inesperado: ready=%v pending=%v reason=%q", ready, pending, reason)
	}
	status.StatusChecks[0].Conclusion = "SUCCESS"
	status.StatusChecks[0].Status = "COMPLETED"
	status.StatusChecks[1].Conclusion = "SUCCESS"
	status.Mergeable = "UNKNOWN"
	if ready, pending, reason := p.evaluatePRStatus(status); ready || !pending || reason != "" {
		t.Fatalf("mergeable transitório deveria ser pending: ready=%v pending=%v reason=%q", ready, pending, reason)
	}
	status.StatusChecks = []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}}
	if _, _, reason := p.evaluatePRStatus(status); !strings.Contains(reason, "falhou") {
		t.Fatalf("falha de check não detectada: %q", reason)
	}
	status.StatusChecks = nil
	status.Mergeable = "CONFLICTING"
	if _, _, reason := p.evaluatePRStatus(status); !strings.Contains(reason, "conflito") {
		t.Fatalf("conflito não detectado: %q", reason)
	}
}

func TestParseExternalVerdict(t *testing.T) {
	t.Parallel()
	verdict := parseExternalVerdict("DECISION: FIXED\nREPLY: corrigido em a.go\nDETAILS:\n- ajuste\n")
	if verdict.Decision != "FIXED" || verdict.Reply != "corrigido em a.go" || !strings.Contains(verdict.Details, "ajuste") {
		t.Fatalf("verdict = %+v", verdict)
	}
	if got := parseExternalVerdict("DECISION: no-action\n").Decision; got != "NO_ACTION" {
		t.Fatalf("normalização = %q", got)
	}
	if got := parseExternalVerdict("sem formato").Decision; got != "NEEDS_CLARIFICATION" {
		t.Fatalf("fallback = %q", got)
	}
}

func TestEvaluateExternalReview(t *testing.T) {
	t.Parallel()
	yes := true
	base := config.DeliveryConfig{
		RequireCI:      &yes,
		RequiredChecks: []string{"verify"},
	}
	status := prStatus{
		State:        "OPEN",
		Mergeable:    "MERGEABLE",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
	}
	for _, tc := range []struct {
		mode        string
		decision    string
		wantReady   bool
		wantPending bool
	}{
		{"consume", "", true, false},
		{"consume", "CHANGES_REQUESTED", false, true},
		{"consume", "REVIEW_REQUIRED", false, true},
		{"consume", "APPROVED", true, false},
		{"require", "", false, true},
		{"require", "APPROVED", true, false},
		{"ignore", "CHANGES_REQUESTED", true, false},
	} {
		cfg := base
		cfg.ExternalReview = tc.mode
		cfg.ExternalReply = "auto_unless_conflict"
		p := &Pipeline{Cfg: &config.Config{Delivery: cfg}}
		gotStatus := status
		gotStatus.ReviewDecision = tc.decision
		ready, pending, reason := p.evaluatePRStatus(gotStatus)
		if ready != tc.wantReady || pending != tc.wantPending || reason != "" {
			t.Fatalf("%s/%s: ready=%v pending=%v reason=%q", tc.mode, tc.decision, ready, pending, reason)
		}
	}
}

func TestPendingExternalFeedbackDeduplicates(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{}}
	run := &RunState{ExternalReview: &ExternalReviewState{Processed: []string{"a"}}}
	feedback := []source.PullRequestFeedback{
		{ID: "a", Body: "já tratado"},
		{ID: "b", Body: "novo"},
		{ID: "c", Body: "  "},
	}
	pending := p.pendingExternalFeedback(run, feedback)
	if len(pending) != 1 || pending[0].ID != "b" {
		t.Fatalf("pending = %+v", pending)
	}
}

type fakeReply struct {
	feedback source.PullRequestFeedback
	body     string
}

type fakeReviewer struct {
	replies []string
	calls   []fakeReply
}

func (f *fakeReviewer) ReadPullRequestReview(ctx context.Context, pr source.PullRequest) (*source.PullRequestReview, error) {
	return &source.PullRequestReview{}, nil
}

func (f *fakeReviewer) ReplyPullRequestFeedback(ctx context.Context, pr source.PullRequest, feedback source.PullRequestFeedback, body string) error {
	f.replies = append(f.replies, body)
	f.calls = append(f.calls, fakeReply{feedback: feedback, body: body})
	return nil
}

func TestExternalReviewNoAction(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	p := New(cfg)
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if err != nil {
		t.Fatal(err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	run.ExternalReview = &ExternalReviewState{}
	reviewer := &fakeReviewer{}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.external"})
	defer trace.End(nil, nil)
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit}
	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{Feedback: []source.PullRequestFeedback{{ID: "thread-comment:1", ThreadID: "thread", Kind: "review_thread", Body: "já atendido"}}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !outcome.Handled || outcome.Fixed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(reviewer.replies) != 1 || len(run.ExternalReview.Processed) != 1 || run.ExternalReview.Processed[0] != "thread-comment:1" {
		t.Fatalf("reviewer=%+v state=%+v", reviewer, run.ExternalReview)
	}
	if len(run.ExternalReview.PendingDecision) != 0 {
		t.Fatalf("NO_ACTION deveria limpar PendingDecision: %+v", run.ExternalReview.PendingDecision)
	}
}

func TestExternalReviewConflictPauses(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	p := New(cfg)
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if err != nil {
		t.Fatal(err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	reviewer := &fakeReviewer{}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.external"})
	defer trace.End(nil, nil)
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit}
	feedback := []source.PullRequestFeedback{{ID: "review:1", Kind: "review", Body: "force-conflict: mude a spec"}}
	_, err = p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{Feedback: feedback}, 0)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("esperava ErrDeliveryPending, obtive %v", err)
	}
	if len(reviewer.replies) != 0 {
		t.Fatalf("não deveria responder conflito: %+v", reviewer.replies)
	}
	if run.ExternalReview.ConflictPath == "" {
		t.Fatalf("ConflictPath vazio: %+v", run.ExternalReview)
	}
	if len(run.ExternalReview.Processed) != 0 {
		t.Fatalf("conflito não pode marcar Processed: %+v", run.ExternalReview)
	}
	if len(run.ExternalReview.PendingDecision) != 1 || run.ExternalReview.PendingDecision[0] != "review:1" {
		t.Fatalf("PendingDecision = %+v", run.ExternalReview.PendingDecision)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ExternalReview.Processed) != 0 || len(loaded.ExternalReview.PendingDecision) != 1 || loaded.ExternalReview.PendingDecision[0] != "review:1" {
		t.Fatalf("estado persistido = %+v", loaded.ExternalReview)
	}
	if _, err := p.handleExternalReview(context.Background(), loaded, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{Feedback: feedback}, 0); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("segunda passagem deveria permanecer pendente, obtive %v", err)
	}
	if loaded.ExternalReview.Rounds != 0 {
		t.Fatalf("Rounds = %d; conflito não consome rodada de correção", loaded.ExternalReview.Rounds)
	}
	if loaded.ExternalReview.AnalysisSeq != 1 {
		t.Fatalf("AnalysisSeq = %d; esperado 1 (pending_decision bloqueia reanálise)", loaded.ExternalReview.AnalysisSeq)
	}
}

func TestConflictDetectionAndVerdict(t *testing.T) {
	t.Parallel()
	if !prHasConflict(prStatus{Mergeable: "CONFLICTING"}) || !prHasConflict(prStatus{MergeStateStatus: "DIRTY"}) {
		t.Fatal("conflito não detectado")
	}
	if prHasConflict(prStatus{Mergeable: "MERGEABLE", MergeStateStatus: "CLEAN"}) {
		t.Fatal("status limpo detectado como conflito")
	}
	verdict := parseConflictVerdict("DECISION: RESOLVED\nDETAILS:\npreservei os dois lados")
	if verdict.Decision != "RESOLVED" || !strings.Contains(verdict.Details, "preservei") {
		t.Fatalf("verdict = %+v", verdict)
	}
	if got := parseConflictVerdict("DECISION: NEEDS_CLARIFICATION\nDETAILS: ambíguo").Decision; got != "NEEDS_CLARIFICATION" {
		t.Fatalf("decisão = %q", got)
	}
	if got := parseConflictVerdict("sem formato").Decision; got != "CONFLICT" {
		t.Fatalf("fallback = %q", got)
	}
}

func TestRequirementsBlocksUnresolvedVisualReference(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	task.Description += "\n![Wireframe](missing-wireframe.png)\n"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if !errors.Is(err, ErrNeedsInput) {
		t.Fatalf("esperava ErrNeedsInput, obtive %v", err)
	}
	if res == nil || res.Status != "needs_input" {
		t.Fatalf("resultado = %+v", res)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "needs_input" || run.Stage != "requirements" {
		t.Fatalf("run = %s/%s", run.Status, run.Stage)
	}
	if _, err := os.Stat(filepath.Join(res.Worktree, ".aiw-run", "spec.md")); !os.IsNotExist(err) {
		t.Fatalf("spec não deveria existir após gate visual: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.Worktree, ".aiw-run", "requirements-blockers.md")); err != nil {
		t.Fatalf("blockers ausente: %v", err)
	}
}

func TestRequirementsFetchesLocalVisualReference(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	if err := os.WriteFile(filepath.Join(root, "tasks", "wireframe.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	task.Description += "\n![Wireframe](wireframe.png)\n"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("status = %s", res.Status)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Task.Attachments) != 1 {
		t.Fatalf("attachments = %+v", run.Task.Attachments)
	}
	if _, err := os.Stat(run.Task.Attachments[0]); err != nil {
		t.Fatal(err)
	}
}

func TestAutoMergeConfig(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"auto":                true,
		" AUTO ":              true,
		"manual":              false,
		"auto_after_approval": false,
		"":                    false,
	}
	for value, want := range cases {
		p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{Merge: value}}}
		if got := p.autoMerge(); got != want {
			t.Fatalf("autoMerge(%q) = %v, esperado %v", value, got, want)
		}
	}
}
