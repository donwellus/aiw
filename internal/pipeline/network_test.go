package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/source/folder"
	"github.com/donwellus/aiw/internal/telemetry"
)

func setupNetworkProject(t *testing.T, script string) (string, *config.Config, source.Ref, *source.Task, string) {
	t.Helper()
	root := t.TempDir()
	scriptPath := filepath.Join(root, "net-engine.sh")
	sentinel := filepath.Join(root, "network-ok")
	body := "#!/bin/sh\n" + strings.ReplaceAll(script, "{{SENTINEL}}", sentinel) + "\n"
	if err := os.WriteFile(scriptPath, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `engines:
  fake:
    driver: fake
  netexec:
    driver: exec
    command: ["sh", "` + scriptPath + `"]
defaults:
  engine: fake
  timeout: 1m
  budget_usd: 5
  max_test_retries: 1
  max_review_rounds: 1
stages:
  intake:
    engine: netexec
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
    intake: false
    spec: false
    plan: false
delivery:
  merge: auto
  require_ci: false
`
	writeTestFile(t, filepath.Join(root, ".aiw", "config.yaml"), cfgYAML)
	writeTestFile(t, filepath.Join(root, "tasks", "001.md"), `---
id: 001
title: Tarefa de rede
repo: ./demo
labels: [aiw]
acceptance:
  - O pipeline retoma após a rede voltar.
---
Implemente algo simples para validar a resiliência de rede.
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
	return root, cfg, refs[0], task, sentinel
}

func readNetworkEvents(t *testing.T, cfg *config.Config, runID string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "events.jsonl"))
	if err != nil {
		t.Fatalf("events.jsonl: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestWaitingNetworkPreservesAndResumes(t *testing.T) {
	t.Parallel()
	script := `if [ -f "{{SENTINEL}}" ]; then
  echo "DECISION: READY"
  exit 0
fi
echo "error connecting to api.github.com" >&2
exit 1`
	root, cfg, ref, task, sentinel := setupNetworkProject(t, script)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	repo := filepath.Join(root, "demo")

	res, err := p.Run(context.Background(), task, ref, repo, Options{AutoApprove: true})
	if !errors.Is(err, ErrWaitingNetwork) {
		t.Fatalf("esperava ErrWaitingNetwork, obtive %v (res=%+v)", err, res)
	}
	if res == nil || res.Status != "waiting_network" {
		t.Fatalf("resultado = %+v", res)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "waiting_network" {
		t.Fatalf("run.status = %q", run.Status)
	}
	if run.Network == nil || run.Network.Attempts != 1 || run.Network.NextRetryAt.IsZero() {
		t.Fatalf("network = %+v", run.Network)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("worktree deveria existir: %v", err)
	}
	if run.Stage != "intake" {
		t.Fatalf("run.Stage = %q", run.Stage)
	}
	stage := run.stage("intake")
	if stage == nil || stage.Status == "failed" || stage.Rounds != 0 {
		t.Fatalf("estágio intake = %+v", stage)
	}
	events := strings.Join(readNetworkEvents(t, cfg, run.ID), "\n")
	if !strings.Contains(events, "network.retry") {
		t.Fatalf("events sem network.retry: %s", events)
	}
	if strings.Contains(events, "run.failed") || strings.Contains(events, "stage.failed") {
		t.Fatalf("evento de falha indevido: %s", events)
	}

	if err := os.WriteFile(sentinel, []byte("ok"), 0o644); err != nil {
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
	run, err = LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "succeeded" || run.Network != nil {
		t.Fatalf("run final = status %q network %+v", run.Status, run.Network)
	}
}

func TestWaitingNetworkLimitPauses(t *testing.T) {
	t.Parallel()
	script := `echo "dial tcp 1.2.3.4:443: i/o timeout" >&2
exit 1`
	root, cfg, ref, task, _ := setupNetworkProject(t, script)
	cfg.Network.MaxRetries = 1
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if err == nil || errors.Is(err, ErrWaitingNetwork) {
		t.Fatalf("esperava pausa por limite, obtive %v", err)
	}
	if res == nil || res.Status != "paused" {
		t.Fatalf("resultado = %+v", res)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" {
		t.Fatalf("run.status = %q", run.Status)
	}
	if !strings.Contains(run.Error, "limite de tentativas de rede esgotado") {
		t.Fatalf("run.Error = %q", run.Error)
	}
	if run.Network == nil || !run.Network.NextRetryAt.IsZero() {
		t.Fatalf("network = %+v", run.Network)
	}
}

func TestPermanentNetworkLikeErrorStillFails(t *testing.T) {
	t.Parallel()
	script := `echo "HTTP 401: Bad credentials" >&2
exit 1`
	root, cfg, ref, task, _ := setupNetworkProject(t, script)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if err == nil || errors.Is(err, ErrWaitingNetwork) || errors.Is(err, ErrPaused) {
		t.Fatalf("esperava falha permanente, obtive %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "failed" {
		t.Fatalf("run.status = %q", run.Status)
	}
	events := strings.Join(readNetworkEvents(t, cfg, run.ID), "\n")
	if !strings.Contains(events, "run.failed") {
		t.Fatalf("esperava run.failed: %s", events)
	}
}

type failingWriteBackSource struct {
	netTestSource
	markDoneErr error
}

func (s failingWriteBackSource) MarkRunning(ctx context.Context, ref source.Ref, runID string) error {
	return nil
}

func (s failingWriteBackSource) MarkDone(ctx context.Context, ref source.Ref, result source.RunResult) error {
	return s.markDoneErr
}

func (s failingWriteBackSource) MarkFailed(ctx context.Context, ref source.Ref, runErr error) error {
	return nil
}

func TestWriteBackNetworkFailurePausesAfterMaxRetries(t *testing.T) {
	t.Parallel()
	script := `echo "DECISION: READY"
exit 0`
	root, cfg, ref, task, _ := setupNetworkProject(t, script)
	cfg.Network.MaxRetries = 3
	opener := netTestOpener{src: failingWriteBackSource{
		markDoneErr: errors.New("writeback: dial tcp 1.2.3.4:443: i/o timeout"),
	}}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.Sources = opener

	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if !errors.Is(err, ErrWaitingNetwork) {
		t.Fatalf("esperava ErrWaitingNetwork, obtive %v (res=%+v)", err, res)
	}
	if res == nil || res.Status != "waiting_network" {
		t.Fatalf("resultado = %+v", res)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Network == nil || run.Network.Attempts != 1 {
		t.Fatalf("network após primeira falha = %+v", run.Network)
	}

	var final *Result
	for i := 0; i < cfg.Network.MaxRetries+2; i++ {
		pResume := New(cfg)
		pResume.Telemetry = telemetry.NewRecorder()
		pResume.Sources = opener
		final, err = pResume.Resume(context.Background(), res.RunID, Options{AutoApprove: true})
		if final != nil && final.Status == "paused" {
			break
		}
		if i > cfg.Network.MaxRetries {
			t.Fatalf("loop sem pausa após %d resumes (status=%v, erro=%v)", i+1, final.Status, err)
		}
	}
	if final == nil || final.Status != "paused" {
		t.Fatalf("esperava paused por limite, obtive %+v (erro %v)", final, err)
	}

	run, err = LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" {
		t.Fatalf("run.status = %q", run.Status)
	}
	if !strings.Contains(run.Error, "limite de tentativas de rede esgotado") {
		t.Fatalf("run.Error = %q", run.Error)
	}
	if run.Network == nil || run.Network.Attempts != cfg.Network.MaxRetries || !run.Network.NextRetryAt.IsZero() {
		t.Fatalf("network final = %+v", run.Network)
	}
	events := strings.Join(readNetworkEvents(t, cfg, run.ID), "\n")
	if strings.Contains(events, "run.succeeded") {
		t.Fatalf("run não deveria ter sucesso: %s", events)
	}
	if !strings.Contains(events, "network.paused") {
		t.Fatalf("esperava network.paused: %s", events)
	}
}
