package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonrestart"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/process"
	"github.com/donwellus/aiw/internal/source"
)

const daemonCancelHelperEnv = "AIW_DAEMON_CANCEL_CLI_HELPER"

// TestDaemonCancelIntegrationCLIHelper executa o comando daemon real em um
// subprocesso do binário de teste. Sem a variável de ambiente ele é um teste
// vazio no processo principal.
func TestDaemonCancelIntegrationCLIHelper(t *testing.T) {
	if os.Getenv(daemonCancelHelperEnv) != "1" {
		return
	}
	root := os.Getenv("AIW_DAEMON_CANCEL_CLI_ROOT")
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv("AIW_DAEMON_CANCEL_CLI_ARGS")), &args); err != nil {
		fmt.Fprintf(os.Stderr, "args inválidos: %v\n", err)
		os.Exit(2)
	}
	cmd := newDaemonCommand(&rootOptions{root: root})
	cmd.SetArgs(args)
	cmd.SetOut(os.Stdout)
	cmd.SetErr(os.Stderr)
	if err := cmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "[daemon helper] %v\n", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func writeCancelTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func cancelTestTask(id string) string {
	return fmt.Sprintf(`---
id: %s
title: Tarefa %s
repo: ./demo
labels: [aiw]
acceptance:
  - Concluir o pipeline.
---
Implemente algo simples para validar o pipeline.
`, id, id)
}

// setupDaemonCancelProject monta um projeto com daemon real (comando aiw daemon)
// cujo estágio de review usa um engine exec que bloqueia a primeira chamada de
// cada worktree até o arquivo release-<runID> aparecer.
func setupDaemonCancelProject(t *testing.T, taskIDs ...string) (root string, cfg *config.Config, signalsDir string) {
	t.Helper()
	root = t.TempDir()
	signalsDir = t.TempDir()
	script := filepath.Join(signalsDir, "review-block.sh")
	writeCancelTestFile(t, script, `#!/bin/sh
stage="$1"
cat >/dev/null
sig="$AIW_CANCEL_TEST_SIGNALS"
if [ -z "$sig" ]; then sig="."; fi
id=$(basename "$PWD")
if [ ! -f "$sig/started-$id" ]; then
  : > "$sig/started-$id"
  while [ ! -f "$sig/release-$id" ]; do sleep 0.01; done
fi
printf 'APROVADO\n'
`, 0o755)

	configYAML := fmt.Sprintf(`engines:
  fake:
    driver: fake
  review-block:
    driver: exec
    prompt_via: stdin
    command: ['%s', '{{stage}}']
defaults:
  engine: fake
  timeout: 1m
  budget_usd: 5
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
stages:
  review:
    engine: review-block
delivery:
  mode: local
  merge: auto
  require_ci: false
cleanup:
  enabled: false
  on_success: false
`, script)
	writeCancelTestFile(t, filepath.Join(root, ".aiw", "config.yaml"), configYAML, 0o644)
	repo := filepath.Join(root, "demo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repo)
	for _, id := range taskIDs {
		writeCancelTestFile(t, filepath.Join(root, "tasks", id+".md"), cancelTestTask(id), 0o644)
	}
	loaded, err := config.Load(root, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return root, loaded, signalsDir
}

type daemonCancelHarness struct {
	root       string
	cfg        *config.Config
	signalsDir string
	logPath    string
	cmd        *exec.Cmd
	pid        int
}

func startDaemonCancelHarness(t *testing.T, root string, cfg *config.Config, signalsDir string, workers int) *daemonCancelHarness {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "daemon-cli.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{
		"--workers", strconv.Itoa(workers),
		"--interval", "100ms",
		"--drain-poll", "10ms",
		"--pause-poll", "10ms",
		"--drain-timeout", "5s",
	}
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDaemonCancelIntegrationCLIHelper$")
	cmd.Env = append(os.Environ(),
		daemonCancelHelperEnv+"=1",
		"AIW_DAEMON_CANCEL_CLI_ROOT="+root,
		"AIW_DAEMON_CANCEL_CLI_ARGS="+string(rawArgs),
		"AIW_CANCEL_TEST_SIGNALS="+signalsDir,
		"AIW_FAKE_UNIQUE=1",
	)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Dir = root
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		t.Fatal(err)
	}
	h := &daemonCancelHarness{
		root:       root,
		cfg:        cfg,
		signalsDir: signalsDir,
		logPath:    logPath,
		cmd:        cmd,
		pid:        cmd.Process.Pid,
	}
	t.Cleanup(func() {
		releaseAllCancelScripts(signalsDir)
		if t.Failed() {
			if data, err := os.ReadFile(logPath); err == nil {
				t.Logf("log do daemon:\n%s", string(data))
			}
			if entries, err := os.ReadDir(filepath.Join(root, "tasks")); err == nil {
				for _, entry := range entries {
					t.Logf("tasks entry: %s", entry.Name())
				}
			}
		}
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			done := make(chan struct{}, 1)
			go func() {
				_ = cmd.Wait()
				done <- struct{}{}
			}()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
		_ = logFile.Close()
	})
	waitCancelCond(t, "daemon real publicar daemon.json com PID próprio", 30*time.Second, func() bool {
		info, ok := control.ReadDaemonInfo(cfg)
		return ok && info.PID == cmd.Process.Pid
	})
	return h
}

func (h *daemonCancelHarness) logText() string {
	data, _ := os.ReadFile(h.logPath)
	return string(data)
}

func (h *daemonCancelHarness) waitLog(t *testing.T, substr string) {
	t.Helper()
	waitCancelCond(t, fmt.Sprintf("log do daemon conter %q", substr), 15*time.Second, func() bool {
		return strings.Contains(h.logText(), substr)
	})
}

func releaseAllCancelScripts(signalsDir string) {
	entries, err := os.ReadDir(signalsDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "started-") {
			continue
		}
		id := strings.TrimPrefix(entry.Name(), "started-")
		_ = os.WriteFile(filepath.Join(signalsDir, "release-"+id), nil, 0o644)
	}
}

func releaseCancelScript(t *testing.T, signalsDir, runID string) {
	t.Helper()
	writeCancelTestFile(t, filepath.Join(signalsDir, "release-"+runID), "", 0o644)
}

func waitCancelCond(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("prazo esgotado: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func runsByTaskID(cfg *config.Config) map[string]*pipeline.RunState {
	entries, err := os.ReadDir(cfg.RunsDir())
	if err != nil {
		return nil
	}
	out := map[string]*pipeline.RunState{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		run, err := pipeline.LoadRun(cfg, entry.Name())
		if err != nil {
			continue
		}
		out[run.Task.ExternalID] = run
	}
	return out
}

func waitRunsStarted(t *testing.T, cfg *config.Config, signalsDir string, taskIDs ...string) map[string]string {
	t.Helper()
	runIDs := map[string]string{}
	waitCancelCond(t, "runs em chamada de engine lenta", 30*time.Second, func() bool {
		runs := runsByTaskID(cfg)
		for _, taskID := range taskIDs {
			run := runs[taskID]
			if run == nil || run.Status != "running" {
				return false
			}
			if _, err := os.Stat(filepath.Join(signalsDir, "started-"+run.ID)); err != nil {
				return false
			}
			runIDs[taskID] = run.ID
		}
		return true
	})
	return runIDs
}

func startCancelRestart(t *testing.T, cfg *config.Config, requestID string) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- daemonrestart.RunWithOptions(cfg, daemonrestart.RunOptions{
			RequestID: requestID,
			Timeout:   15 * time.Minute,
		})
	}()
	waitCancelCond(t, "draining.json do restart em andamento", 10*time.Second, func() bool {
		state, ok := draining.Read(cfg.DataDir())
		return ok && draining.Active(cfg.DataDir()) && state.RequestID == requestID && state.Reason == "restart"
	})
	return done
}

func waitRestartCanceled(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if !errors.Is(err, daemonrestart.ErrCanceled) {
			t.Fatalf("restart termina com %v; esperado ErrCanceled", err)
		}
		if strings.Contains(err.Error(), "use --force") || strings.Contains(err.Error(), "não encerrou após") {
			t.Fatalf("mensagem de cancelamento parecida com timeout: %v", err)
		}
		if !strings.Contains(err.Error(), "cancelado") || !strings.Contains(err.Error(), "mantido vivo") {
			t.Fatalf("mensagem de cancelamento própria ausente: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("processo do restart não terminou logo após cancelamento")
	}
}

func runDaemonRestartCancelCommand(t *testing.T, root, requestID string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd := newDaemonRestartCommand(&rootOptions{root: root})
	args := []string{"--cancel"}
	if requestID != "" {
		args = append(args, "--request", requestID)
	}
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

func seedPausedCancelRun(t *testing.T, cfg *config.Config, id, requestID string, withMarker bool) {
	t.Helper()
	run := &pipeline.RunState{
		ID:                  id,
		Source:              "folder",
		Status:              "paused",
		Stage:               "implement",
		DrainPauseRequestID: requestID,
		Task: source.Task{
			Source:     "folder",
			ExternalID: "seed-" + id,
			Title:      "Run semeada " + id,
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if withMarker {
		writeCancelTestFile(t, filepath.Join(cfg.RunsDir(), id, pipeline.PauseMarker), "", 0o644)
	}
}

func assertRestartStateCanceled(t *testing.T, cfg *config.Config, requestID string, oldPID int) {
	t.Helper()
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining.json deveria ter sido removido")
	}
	for _, state := range func() []daemonrestart.State {
		byID, ok := daemonrestart.LoadState(cfg, requestID)
		if !ok {
			t.Fatal("estado do restart por id deveria existir")
		}
		latest, ok := daemonrestart.Latest(cfg)
		if !ok {
			t.Fatal("latest.json deveria existir")
		}
		return []daemonrestart.State{byID, latest}
	}() {
		if state.Status != daemonrestart.StatusCanceled || state.FinishedAt.IsZero() {
			t.Fatalf("estado do restart = %+v", state)
		}
		if state.OldPID != oldPID {
			t.Fatalf("old_pid = %d; esperado %d", state.OldPID, oldPID)
		}
		if !strings.Contains(state.Message, "cancelado") || !strings.Contains(state.Message, "mantido vivo") {
			t.Fatalf("mensagem do estado = %q", state.Message)
		}
	}
}

func assertOnlyOldDaemonStarted(t *testing.T, cfg *config.Config, oldPID int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.DataDir(), "control", "daemon-events.jsonl"))
	if err != nil {
		t.Fatalf("lendo eventos do daemon: %v", err)
	}
	started := 0
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var event struct {
			Name string `json:"name"`
			PID  int    `json:"pid"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		if event.Name != "daemon.started" {
			continue
		}
		started++
		if event.PID != oldPID {
			t.Fatalf("segundo daemon iniciado com pid=%d (antigo=%d)", event.PID, oldPID)
		}
	}
	if started != 1 {
		t.Fatalf("eventos daemon.started = %d; esperado 1 (antigo pid=%d)", started, oldPID)
	}
}

func TestDaemonRestartCancelKeepsRealDaemonCollecting(t *testing.T) {
	root, cfg, signalsDir := setupDaemonCancelProject(t, "001")
	daemon := startDaemonCancelHarness(t, root, cfg, signalsDir, 1)
	oldPID := daemon.pid
	runIDs := waitRunsStarted(t, cfg, signalsDir, "001")
	runID := runIDs["001"]

	requestID := "cancel-int-main"
	restartDone := startCancelRestart(t, cfg, requestID)
	daemon.waitLog(t, "[daemon] draining iniciado reason=restart")
	if drain, ok := draining.Read(cfg.DataDir()); !ok || !drain.CommittedAt.IsZero() {
		t.Fatalf("drain antes do cancelamento = %+v ok=%v", drain, ok)
	}

	out, errOut, err := runDaemonRestartCancelCommand(t, root, requestID)
	if err != nil {
		t.Fatalf("--cancel: %v\nstderr: %s", err, errOut)
	}
	for _, want := range []string{
		"restart " + requestID + " cancelado",
		"pid=" + strconv.Itoa(oldPID),
		"mantido vivo",
		"drain removido",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout sem %q:\n%s", want, out)
		}
	}
	waitRestartCanceled(t, restartDone)
	assertRestartStateCanceled(t, cfg, requestID, oldPID)
	daemon.waitLog(t, "[daemon] draining cancelado; retomando")

	// O daemon antigo continua vivo; nova tarefa é coletada e concluída pelo
	// mesmo processo depois do cancelamento.
	writeCancelTestFile(t, filepath.Join(root, "tasks", "002.md"), cancelTestTask("002"), 0o644)
	releaseCancelScript(t, signalsDir, runID)
	waitCancelCond(t, "run 002 coletada após cancelamento", 30*time.Second, func() bool {
		run := runsByTaskID(cfg)["002"]
		if run == nil {
			return false
		}
		if run.Status == "failed" {
			t.Fatalf("run 002 falhou: %s", run.Error)
		}
		if run.Status != "running" {
			return false
		}
		_, err := os.Stat(filepath.Join(signalsDir, "started-"+run.ID))
		return err == nil
	})
	run002ID := runsByTaskID(cfg)["002"].ID
	releaseCancelScript(t, signalsDir, run002ID)

	waitCancelCond(t, "run 001 concluída após liberar engine", 30*time.Second, func() bool {
		run, err := pipeline.LoadRun(cfg, runID)
		return err == nil && run.Status == "succeeded"
	})
	waitCancelCond(t, "run 002 coletada e concluída após cancelamento", 30*time.Second, func() bool {
		runs := runsByTaskID(cfg)
		run := runs["002"]
		if run == nil {
			return false
		}
		if run.Status == "failed" {
			t.Fatalf("run 002 falhou: %s", run.Error)
		}
		return run.Status == "succeeded"
	})
	if !process.Alive(oldPID) {
		t.Fatal("daemon antigo deveria continuar vivo")
	}
	info, ok := control.ReadDaemonInfo(cfg)
	if !ok || info.PID != oldPID {
		t.Fatalf("daemon.json = %+v ok=%v; esperado pid antigo %d", info, ok, oldPID)
	}
	assertOnlyOldDaemonStarted(t, cfg, oldPID)
}

func TestDaemonRestartCancelResumesOnlyDrainPausedRuns(t *testing.T) {
	root, cfg, signalsDir := setupDaemonCancelProject(t, "001", "002")
	daemon := startDaemonCancelHarness(t, root, cfg, signalsDir, 2)
	oldPID := daemon.pid
	runIDs := waitRunsStarted(t, cfg, signalsDir, "001", "002")
	runA := runIDs["001"]

	requestID := "cancel-int-resume"
	seedPausedCancelRun(t, cfg, "run-user-pause", requestID, true)
	seedPausedCancelRun(t, cfg, "run-other-request", "outro-request", false)
	if _, err := os.Stat(pause.Path(cfg.DataDir())); !os.IsNotExist(err) {
		t.Fatalf(".aiw/PAUSE não deveria existir antes: %v", err)
	}

	restartDone := startCancelRestart(t, cfg, requestID)
	daemon.waitLog(t, "[daemon] draining iniciado reason=restart")

	// Libera somente a primeira run: ela pausa na fronteira do próximo estágio
	// por causa do drain, enquanto a segunda mantém o pool ocupado e impede o
	// commit da drenagem.
	releaseCancelScript(t, signalsDir, runA)
	waitCancelCond(t, "run 001 pausada com causa de drain", 15*time.Second, func() bool {
		run, err := pipeline.LoadRun(cfg, runA)
		return err == nil && run.Status == "paused" && run.DrainPauseRequestID == requestID
	})
	if drain, ok := draining.Read(cfg.DataDir()); !ok || !drain.CommittedAt.IsZero() {
		t.Fatalf("drain não deveria ter sido commitado antes do cancelamento: %+v ok=%v", drain, ok)
	}

	out, errOut, err := runDaemonRestartCancelCommand(t, root, requestID)
	if err != nil {
		t.Fatalf("--cancel: %v\nstderr: %s", err, errOut)
	}
	for _, want := range []string{
		"restart " + requestID + " cancelado",
		"run run-user-pause: skipped_user_pause",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout sem %q:\n%s", want, out)
		}
	}
	// A retomada seletiva é chamada tanto pelo cancelamento quanto pelo daemon
	// ao abortar o drain (plan.md, passos 5 e 6.2), de forma idempotente via
	// EnqueueIfIdle. Cada chamada pode enfileirar a run ou encontrá-la "busy"
	// porque a outra já enfileirou; o desfecho observável (run retomada e
	// pausa do usuário preservada) é validado abaixo.
	cliEnqueued := strings.Contains(out, "1 run(s) retomada(s)") &&
		strings.Contains(out, "run "+runA+": retomada")
	cliBusy := strings.Contains(out, "0 run(s) retomada(s)") &&
		strings.Contains(out, "run "+runA+": busy (operação ativa para a run)")
	if !cliEnqueued && !cliBusy {
		t.Fatalf("stdout sem retomada ou busy esperado para a run %s:\n%s", runA, out)
	}
	waitRestartCanceled(t, restartDone)
	assertRestartStateCanceled(t, cfg, requestID, oldPID)
	daemon.waitLog(t, "[daemon] draining cancelado; retomando")

	waitCancelCond(t, "run 001 retomada e concluída pelo executor do daemon", 30*time.Second, func() bool {
		run, err := pipeline.LoadRun(cfg, runA)
		if err != nil {
			return false
		}
		if run.Status == "failed" {
			t.Fatalf("run retomada falhou: %s", run.Error)
		}
		return run.Status == "succeeded" && run.DrainPauseRequestID == ""
	})

	userRun, err := pipeline.LoadRun(cfg, "run-user-pause")
	if err != nil {
		t.Fatal(err)
	}
	if userRun.Status != "paused" || userRun.DrainPauseRequestID != requestID {
		t.Fatalf("run com PAUSE de usuário foi alterada: %+v", userRun)
	}
	if _, err := os.Stat(filepath.Join(cfg.RunsDir(), "run-user-pause", pipeline.PauseMarker)); err != nil {
		t.Fatalf("marcador PAUSE da run deveria permanecer: %v", err)
	}
	otherRun, err := pipeline.LoadRun(cfg, "run-other-request")
	if err != nil {
		t.Fatal(err)
	}
	if otherRun.Status != "paused" || otherRun.DrainPauseRequestID != "outro-request" {
		t.Fatalf("run de outra drenagem foi alterada: %+v", otherRun)
	}
	if _, err := os.Stat(pause.Path(cfg.DataDir())); !os.IsNotExist(err) {
		t.Fatalf("cancelamento não deveria criar .aiw/PAUSE: %v", err)
	}
	if !process.Alive(oldPID) {
		t.Fatal("daemon antigo deveria continuar vivo")
	}
	info, ok := control.ReadDaemonInfo(cfg)
	if !ok || info.PID != oldPID {
		t.Fatalf("daemon.json = %+v ok=%v; esperado pid antigo %d", info, ok, oldPID)
	}
	assertOnlyOldDaemonStarted(t, cfg, oldPID)
}

func TestDaemonRestartCancelPreservesGlobalPause(t *testing.T) {
	root, cfg, signalsDir := setupDaemonCancelProject(t, "001")
	daemon := startDaemonCancelHarness(t, root, cfg, signalsDir, 1)
	oldPID := daemon.pid
	_ = waitRunsStarted(t, cfg, signalsDir, "001")

	if err := pause.Set(cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}
	pauseBefore, err := os.ReadFile(pause.Path(cfg.DataDir()))
	if err != nil {
		t.Fatal(err)
	}
	requestID := "cancel-int-global"
	seedPausedCancelRun(t, cfg, "run-global-pause", requestID, false)

	restartDone := startCancelRestart(t, cfg, requestID)
	daemon.waitLog(t, "[daemon] draining iniciado reason=restart")
	out, errOut, err := runDaemonRestartCancelCommand(t, root, requestID)
	if err != nil {
		t.Fatalf("--cancel: %v\nstderr: %s", err, errOut)
	}
	for _, want := range []string{
		"restart " + requestID + " cancelado",
		"0 run(s) retomada(s)",
		"run run-global-pause: skipped_global_pause",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout sem %q:\n%s", want, out)
		}
	}
	waitRestartCanceled(t, restartDone)
	assertRestartStateCanceled(t, cfg, requestID, oldPID)
	daemon.waitLog(t, "[daemon] draining cancelado; retomando")

	pauseAfter, err := os.ReadFile(pause.Path(cfg.DataDir()))
	if err != nil {
		t.Fatalf(".aiw/PAUSE deveria permanecer: %v", err)
	}
	if !bytes.Equal(pauseBefore, pauseAfter) || !pause.Active(cfg.DataDir()) {
		t.Fatalf(".aiw/PAUSE foi alterado ou removido")
	}
	globalRun, err := pipeline.LoadRun(cfg, "run-global-pause")
	if err != nil {
		t.Fatal(err)
	}
	if globalRun.Status != "paused" || globalRun.DrainPauseRequestID != requestID {
		t.Fatalf("run com pausa global foi alterada: %+v", globalRun)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := ops.List(0)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range operations {
		if operation.Action == control.ActionResume && operation.RunID == "run-global-pause" {
			t.Fatalf("pausa global não deveria enfileirar resume: %+v", operation)
		}
	}
	if !process.Alive(oldPID) {
		t.Fatal("daemon antigo deveria continuar vivo")
	}
	info, ok := control.ReadDaemonInfo(cfg)
	if !ok || info.PID != oldPID {
		t.Fatalf("daemon.json = %+v ok=%v; esperado pid antigo %d", info, ok, oldPID)
	}
	assertOnlyOldDaemonStarted(t, cfg, oldPID)
}
