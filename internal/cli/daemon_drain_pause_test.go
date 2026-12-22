package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/source/folder"
	"github.com/donwellus/aiw/internal/state"
)

const drainPauseConfig = `engines:
  fake:
    driver: fake
defaults:
  engine: fake
  timeout: 1m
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
  mode: local
  merge: auto
`

const drainPauseTask = `---
id: 001
title: Tarefa revisada por partes
repo: ./demo
labels: [aiw]
acceptance:
  - A revisão roda em cinco partes.
---
Crie cinco diretórios.
`

// drainPauseProject monta um projeto cuja revisão tem cinco partes. As chamadas
// 2 e 4 do revisor criam started-<n> e só respondem depois de release-<n>.
func drainPauseProject(t *testing.T) (cfg *config.Config, task *source.Task, ref source.Ref, signals string) {
	t.Helper()
	root, signals := t.TempDir(), t.TempDir()
	write := func(path, content string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, ".aiw", "config.yaml"), drainPauseConfig, 0o644)
	write(filepath.Join(root, "tasks", "001.md"), drainPauseTask, 0o644)
	repo := filepath.Join(root, "demo")
	write(filepath.Join(repo, "README.md"), "# demo\n", 0o644)
	for _, args := range [][]string{
		{"init", "-b", "main"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "Test"},
		{"add", "-A"}, {"commit", "-m", "initial"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	implementer := filepath.Join(signals, "implement.sh")
	write(implementer, "#!/bin/sh\nfor d in a b c d e; do mkdir -p $d; printf '%0200d\\n' 0 > $d/file.txt; done\nprintf 'ok\\n'\n", 0o755)
	reviewer := filepath.Join(signals, "review.sh")
	write(reviewer, "#!/bin/sh\ncd '"+signals+"'\necho call >> calls\n"+
		"n=$(grep -c call calls)\ncase $n in 2|4)\n  touch \"started-$n\"\n  while [ ! -f \"release-$n\" ]; do sleep 0.01; done\nesac\nprintf 'APROVADO\\n'\n", 0o755)

	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	limit := 260
	cfg.Defaults.ReviewMaxDiffBytes = &limit
	cfg.Engines["implementer"] = config.EngineConfig{Driver: "exec", Command: []string{implementer}}
	cfg.Engines["reviewer"] = config.EngineConfig{Driver: "exec", Command: []string{reviewer}}
	cfg.Stages = map[string]config.StageConfig{"implement": {Engine: "implementer"}, "review": {Engine: "reviewer"}}

	driver, err := folder.New("folder", cfg.Root, cfg.Sources["folder"])
	if err != nil {
		t.Fatal(err)
	}
	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil || len(refs) != 1 {
		t.Fatalf("refs = %+v, %v", refs, err)
	}
	if task, err = driver.Fetch(context.Background(), refs[0]); err != nil {
		t.Fatal(err)
	}
	return cfg, task, refs[0], signals
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("prazo esgotado: %s", what)
		}
	}
}

func TestWaitDrainStopsBetweenReviewParts(t *testing.T) {
	cfg, task, ref, signals := drainPauseProject(t)
	reviewCalls := func() int {
		data, _ := os.ReadFile(filepath.Join(signals, "calls"))
		return strings.Count(string(data), "call\n")
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	fixture := newDrainFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	var executors sync.WaitGroup
	defer executors.Wait()
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	run := runner.New(cfg, store, pipeline.New(cfg))
	pool := run.StartPool(ctx, 1, 0, nil, nil)
	newExecutor := func() *control.Executor {
		return control.NewExecutor(cfg, store, ops, run, logger, nil, nil)
	}
	start := func(executor *control.Executor) {
		executors.Add(1)
		go func() {
			defer executors.Done()
			executor.Run(ctx)
		}()
	}
	waitCall := func(call int) {
		t.Helper()
		waitUntil(t, fmt.Sprintf("chamada %d da revisão", call), func() bool {
			_, err := os.Stat(filepath.Join(signals, fmt.Sprintf("started-%d", call)))
			return err == nil
		})
	}
	// drainDuring pede a drenagem com a chamada em andamento, libera a chamada e
	// exige que waitDrain conclua sem que outra parte seja revisada.
	drainDuring := func(call int, executor *control.Executor, reason string) {
		t.Helper()
		if err := draining.Write(cfg.DataDir(), draining.State{PID: os.Getpid(), Reason: reason}); err != nil {
			t.Fatal(err)
		}
		drained := make(chan drainOutcome, 1)
		go func() {
			drained <- waitDrain(ctx, cfg.DataDir(), pool, fixture.worker, executor, 5*time.Millisecond)
		}()
		if err := os.WriteFile(filepath.Join(signals, fmt.Sprintf("release-%d", call)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		select {
		case outcome := <-drained:
			if outcome != drainCompleted {
				t.Fatalf("waitDrain = %v; esperado drainCompleted", outcome)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("a drenagem não terminou")
		}
		if got := reviewCalls(); got != call {
			t.Fatalf("partes revisadas = %d; esperado %d", got, call)
		}
	}
	assertRun := func(runID, status, stage string) {
		t.Helper()
		loaded, err := pipeline.LoadRun(cfg, runID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Status != status || (stage != "" && loaded.Stage != stage) {
			t.Fatalf("run = %s/%s: %s; esperado %s/%s", loaded.Status, loaded.Stage, loaded.Error, status, stage)
		}
	}
	enqueueResume := func(runID string) string {
		t.Helper()
		if err := draining.Clear(cfg.DataDir()); err != nil {
			t.Fatal(err)
		}
		operation, err := ops.Enqueue(control.ActionResume, runID, map[string]any{"auto": true})
		if err != nil {
			t.Fatal(err)
		}
		return operation.ID
	}

	// Run do pool: o executor de controle está ocioso.
	if !pool.Submit(runner.Job{Task: task, Ref: ref, Options: pipeline.Options{DrainFile: true}}, nil) {
		t.Fatal("job recusado")
	}
	waitCall(2)
	drainDuring(2, newExecutor(), "stop")
	pool.Stop()
	outcomes := pool.Wait()
	if len(outcomes) != 1 || outcomes[0].Status != "paused" || outcomes[0].Stage != "review" {
		t.Fatalf("outcomes = %+v; esperado paused em review", outcomes)
	}
	runID := outcomes[0].RunID

	// Run da fila de controle: o resume está em voo no executor drenado.
	operationID := enqueueResume(runID)
	executor := newExecutor()
	start(executor)
	waitCall(4)
	if pool.Active() != 0 || executor.Active() != 1 {
		t.Fatalf("ativos = pool %d, controle %d; esperado só o resume em voo", pool.Active(), executor.Active())
	}
	drainDuring(4, executor, "restart")
	stored, err := ops.Get(operationID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != control.StatusSucceeded || stored.Result["status"] != "paused" || stored.Result["stage"] != "review" {
		t.Fatalf("operação = %s, %+v; esperado run paused em review", stored.Status, stored.Result)
	}
	assertRun(runID, "paused", "review")

	// Sem drenagem, o resume seguinte revisa só a parte que falta.
	operationID = enqueueResume(runID)
	start(newExecutor())
	waitUntil(t, "resume pela fila", func() bool {
		stored, err := ops.Get(operationID)
		if err != nil || stored.Status == control.StatusFailed || stored.Status == control.StatusCanceled {
			t.Fatalf("operação = %+v, %v", stored, err)
		}
		return stored.Status == control.StatusSucceeded
	})
	assertRun(runID, "succeeded", "")
	if got := reviewCalls(); got != 5 {
		t.Fatalf("chamadas de revisão = %d; esperado 5, uma por parte", got)
	}
}
