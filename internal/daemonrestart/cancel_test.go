package daemonrestart

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/process"
)

func startSleepProcess(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	return cmd
}

func writeRunningRestart(t *testing.T, cfg *config.Config, id string, oldPID int) {
	t.Helper()
	if err := writeState(cfg, State{
		ID:        id,
		Status:    StatusRunning,
		OldPID:    oldPID,
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func writeRestartDrain(t *testing.T, cfg *config.Config, id string, pid int, committed bool) {
	t.Helper()
	now := time.Now().UTC()
	state := draining.State{
		RequestID:     id,
		PID:           pid,
		RequesterPID:  os.Getpid(),
		RequestedAt:   now,
		DeadlineAt:    now.Add(15 * time.Minute),
		Reason:        "restart",
		Timeout:       "15m0s",
		TimeoutOrigin: draining.OriginDefault,
	}
	if committed {
		state.CommittedAt = now
	}
	if err := draining.Write(cfg.DataDir(), state); err != nil {
		t.Fatal(err)
	}
}

func TestCancelDuringDrainKeepsDaemonAndResumesMatchingRuns(t *testing.T) {
	cfg := restartTestConfig(t)
	proc := startSleepProcess(t)
	id := "cancel-ok"
	writeRunningRestart(t, cfg, id, proc.Process.Pid)
	writeRestartDrain(t, cfg, id, proc.Process.Pid, false)
	run := &pipeline.RunState{
		ID:                  "run-drain-cancel",
		Source:              "folder",
		Status:              "paused",
		Stage:               "implement",
		DrainPauseRequestID: id,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	result, err := Cancel(context.Background(), cfg, CancelOptions{})
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if result.RequestID != id || result.OldPID != proc.Process.Pid || result.Status != StatusCanceled {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Message, "cancelado") || !strings.Contains(result.Message, "mantido vivo") {
		t.Fatalf("mensagem = %q", result.Message)
	}
	if !process.Alive(proc.Process.Pid) {
		t.Fatal("daemon antigo deveria continuar vivo")
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining.json deveria ter sido removido")
	}
	for _, state := range func() []State {
		byID, ok := LoadState(cfg, id)
		if !ok {
			t.Fatal("estado por id deveria existir")
		}
		latest, ok := Latest(cfg)
		if !ok {
			t.Fatal("latest.json deveria existir")
		}
		return []State{byID, latest}
	}() {
		if state.Status != StatusCanceled || state.FinishedAt.IsZero() {
			t.Fatalf("state = %+v", state)
		}
		if !strings.Contains(state.Message, "cancelado") || !strings.Contains(state.Message, "mantido vivo") {
			t.Fatalf("state.Message = %q", state.Message)
		}
	}
	data, err := os.ReadFile(daemonevents.Path(cfg))
	if err != nil {
		t.Fatalf("lendo eventos: %v", err)
	}
	events := string(data)
	if !strings.Contains(events, `"name":"`+daemonevents.EventDrainCanceled+`"`) || !strings.Contains(events, `"request_id":"`+id+`"`) {
		t.Fatalf("evento daemon.drain_canceled ausente: %s", events)
	}
	if len(result.ResumedRuns) != 1 || result.ResumedRuns[0].RunID != run.ID || result.ResumedRuns[0].Status != control.DrainResumeEnqueued {
		t.Fatalf("resumed_runs = %+v", result.ResumedRuns)
	}
}

func TestRestartProcessExitsPromptlyOnCancel(t *testing.T) {
	cfg := restartTestConfig(t)
	proc := startSleepProcess(t)
	info := control.DaemonInfo{
		PID:       proc.Process.Pid,
		StartedAt: time.Now().UTC(),
		Workers:   1,
		Binary:    "/usr/local/bin/aiw",
		Args:      []string{"daemon", "--workers", "1"},
		WorkDir:   cfg.Root,
	}
	if err := control.WriteDaemonInfo(cfg, info); err != nil {
		t.Fatal(err)
	}
	id := "cancel-fast"
	done := make(chan error, 1)
	go func() {
		done <- RunWithOptions(cfg, RunOptions{RequestID: id, Timeout: 15 * time.Minute})
	}()
	waitUntilDrainRequest(t, cfg, id)
	result, err := Cancel(context.Background(), cfg, CancelOptions{})
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if result.OldPID != proc.Process.Pid {
		t.Fatalf("old_pid = %d", result.OldPID)
	}
	select {
	case runErr := <-done:
		if !errors.Is(runErr, ErrCanceled) {
			t.Fatalf("erro = %v; esperado ErrCanceled", runErr)
		}
		if strings.Contains(runErr.Error(), "use --force") || strings.Contains(runErr.Error(), "não encerrou após") {
			t.Fatalf("mensagem de cancelamento não deveria parecer timeout: %v", runErr)
		}
		if !strings.Contains(runErr.Error(), "cancelado") || !strings.Contains(runErr.Error(), "mantido vivo") {
			t.Fatalf("mensagem própria ausente: %v", runErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("processo do restart não terminou logo após o cancelamento")
	}
	if state, ok := LoadState(cfg, id); !ok || state.Status != StatusCanceled {
		t.Fatalf("estado final = %+v ok=%v", state, ok)
	}
	if _, err := os.Stat(draining.LockPath(cfg.DataDir())); !os.IsNotExist(err) {
		t.Fatalf("drain.lock deveria ter sido liberado: %v", err)
	}
	if !process.Alive(proc.Process.Pid) {
		t.Fatal("daemon antigo deveria continuar vivo")
	}
}

func TestCancelRefusalsHaveNoEffect(t *testing.T) {
	t.Run("sem restart", func(t *testing.T) {
		cfg := restartTestConfig(t)
		if _, err := Cancel(context.Background(), cfg, CancelOptions{}); err == nil || !strings.Contains(err.Error(), "nenhum restart em andamento") {
			t.Fatalf("err = %v", err)
		}
		if _, err := os.Stat(filepath.Join(cfg.DataDir(), "control")); !os.IsNotExist(err) {
			t.Fatalf("recusa não deveria criar control/: %v", err)
		}
	})

	t.Run("drain de stop", func(t *testing.T) {
		cfg := restartTestConfig(t)
		if err := draining.Write(cfg.DataDir(), draining.State{RequestID: "stop-1", PID: 1, Reason: "stop", RequestedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		before := readOrAbsent(t, draining.Path(cfg.DataDir()))
		_, err := Cancel(context.Background(), cfg, CancelOptions{})
		if err == nil || !strings.Contains(err.Error(), "stop") || !strings.Contains(err.Error(), "restart") {
			t.Fatalf("err = %v", err)
		}
		if got := readOrAbsent(t, draining.Path(cfg.DataDir())); got != before || !draining.Active(cfg.DataDir()) {
			t.Fatal("draining de stop deveria permanecer intacto")
		}
		if _, statErr := os.Stat(daemonevents.Path(cfg)); !os.IsNotExist(statErr) {
			t.Fatalf("evento não deveria ser gravado: %v", statErr)
		}
	})

	t.Run("daemon antigo encerrado", func(t *testing.T) {
		cfg := restartTestConfig(t)
		proc := exec.Command("sleep", "1")
		if err := proc.Start(); err != nil {
			t.Fatal(err)
		}
		pid := proc.Process.Pid
		_ = proc.Process.Kill()
		_, _ = proc.Process.Wait()
		id := "dead-old"
		writeRunningRestart(t, cfg, id, pid)
		writeRestartDrain(t, cfg, id, pid, false)
		beforeState := readOrAbsent(t, StatePath(cfg, id))
		beforeDrain := readOrAbsent(t, draining.Path(cfg.DataDir()))
		_, err := Cancel(context.Background(), cfg, CancelOptions{})
		if err == nil || !strings.Contains(err.Error(), "já encerrou") || !strings.Contains(err.Error(), "sem daemon") {
			t.Fatalf("err = %v", err)
		}
		if got := readOrAbsent(t, StatePath(cfg, id)); got != beforeState {
			t.Fatal("estado não deveria mudar")
		}
		if got := readOrAbsent(t, draining.Path(cfg.DataDir())); got != beforeDrain {
			t.Fatal("draining não deveria mudar")
		}
		if _, statErr := os.Stat(daemonevents.Path(cfg)); !os.IsNotExist(statErr) {
			t.Fatalf("evento não deveria ser gravado: %v", statErr)
		}
	})

	t.Run("drain commitado", func(t *testing.T) {
		cfg := restartTestConfig(t)
		proc := startSleepProcess(t)
		id := "committed"
		writeRunningRestart(t, cfg, id, proc.Process.Pid)
		writeRestartDrain(t, cfg, id, proc.Process.Pid, true)
		beforeState := readOrAbsent(t, StatePath(cfg, id))
		beforeDrain := readOrAbsent(t, draining.Path(cfg.DataDir()))
		_, err := Cancel(context.Background(), cfg, CancelOptions{})
		if err == nil || !strings.Contains(err.Error(), "concluiu a drenagem") || !strings.Contains(err.Error(), "sem daemon") {
			t.Fatalf("err = %v", err)
		}
		if got := readOrAbsent(t, StatePath(cfg, id)); got != beforeState {
			t.Fatal("estado não deveria mudar")
		}
		if got := readOrAbsent(t, draining.Path(cfg.DataDir())); got != beforeDrain {
			t.Fatal("draining não deveria mudar")
		}
	})

	t.Run("request divergente", func(t *testing.T) {
		cfg := restartTestConfig(t)
		proc := startSleepProcess(t)
		id := "req-real"
		writeRunningRestart(t, cfg, id, proc.Process.Pid)
		writeRestartDrain(t, cfg, id, proc.Process.Pid, false)
		beforeState := readOrAbsent(t, StatePath(cfg, id))
		beforeDrain := readOrAbsent(t, draining.Path(cfg.DataDir()))
		_, err := Cancel(context.Background(), cfg, CancelOptions{RequestID: "req-outro"})
		if err == nil || !strings.Contains(err.Error(), "não corresponde") {
			t.Fatalf("err = %v", err)
		}
		if got := readOrAbsent(t, StatePath(cfg, id)); got != beforeState {
			t.Fatal("estado não deveria mudar")
		}
		if got := readOrAbsent(t, draining.Path(cfg.DataDir())); got != beforeDrain {
			t.Fatal("draining não deveria mudar")
		}
	})
}

func readOrAbsent(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "<absent>"
		}
		t.Fatal(err)
	}
	return string(data)
}

func waitUntilDrainRequest(t *testing.T, cfg *config.Config, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if state, ok := draining.Read(cfg.DataDir()); ok && state.RequestID == id {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("draining.request_id %q não apareceu", id)
}

func TestCancelConcurrentWithCommitNeverBothSucceed(t *testing.T) {
	for i := 0; i < 20; i++ {
		cfg := restartTestConfig(t)
		proc := startSleepProcess(t)
		id := fmt.Sprintf("race-commit-%d", i)
		writeRunningRestart(t, cfg, id, proc.Process.Pid)
		writeRestartDrain(t, cfg, id, proc.Process.Pid, false)

		cancelErr := make(chan error, 1)
		commitErr := make(chan error, 1)
		go func() {
			_, err := Cancel(context.Background(), cfg, CancelOptions{})
			cancelErr <- err
		}()
		go func() {
			commitErr <- draining.CommitActive(cfg.DataDir())
		}()
		cErr := <-cancelErr
		comErr := <-commitErr
		state, _ := LoadState(cfg, id)
		drain, drainOK := draining.Read(cfg.DataDir())
		cancelWon := cErr == nil
		commitWon := comErr == nil && drainOK && !drain.CommittedAt.IsZero()
		if cancelWon && commitWon {
			t.Fatalf("cancelamento e commit venceram juntos: state=%+v drain=%+v", state, drain)
		}
		if !cancelWon && !commitWon {
			t.Fatalf("nem cancelamento nem commit venceram: cancel=%v commit=%v state=%+v drainOK=%v", cErr, comErr, state, drainOK)
		}
		if cancelWon {
			if state.Status != StatusCanceled || draining.Active(cfg.DataDir()) {
				t.Fatalf("cancel vencedor inconsistente: state=%+v drain=%+v", state, drain)
			}
			if !process.Alive(proc.Process.Pid) {
				t.Fatal("daemon antigo deveria permanecer vivo no cancelamento vencedor")
			}
		} else {
			if state.Status != StatusRunning || !commitWon {
				t.Fatalf("commit vencedor inconsistente: state=%+v drain=%+v comErr=%v", state, drain, comErr)
			}
		}
	}
}

func TestNewRestartAfterCancelWorks(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(fakeDaemonConfigYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIW_FAKE_IGNORE_DRAIN", "1")
	startFakeDaemon(t, cfg)
	oldInfo, ok := control.ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon antigo sem info")
	}

	firstDone := make(chan error, 1)
	go func() {
		firstDone <- RunWithOptions(cfg, RunOptions{RequestID: "cancel-then", Timeout: 15 * time.Minute})
	}()
	waitUntilDrainRequest(t, cfg, "cancel-then")
	if _, err := Cancel(context.Background(), cfg, CancelOptions{}); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case err := <-firstDone:
		if !errors.Is(err, ErrCanceled) {
			t.Fatalf("primeiro restart: %v; esperado ErrCanceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("primeiro restart não terminou após cancelamento")
	}
	if !process.Alive(oldInfo.PID) {
		t.Fatal("daemon antigo deveria continuar vivo após cancelamento")
	}
	if _, err := os.Stat(draining.LockPath(cfg.DataDir())); !os.IsNotExist(err) {
		t.Fatalf("drain.lock residual: %v", err)
	}

	secondDone := make(chan error, 1)
	go func() {
		secondDone <- RunWithOptions(cfg, RunOptions{RequestID: "after-cancel", Timeout: 15 * time.Minute})
	}()
	waitUntilDrainRequest(t, cfg, "after-cancel")
	if err := syscall.Kill(oldInfo.PID, syscall.SIGTERM); err != nil {
		t.Fatalf("encerrando daemon antigo: %v", err)
	}
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("restart após cancelamento falhou: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("restart após cancelamento não concluiu")
	}
	newInfo, active := control.DaemonActive(cfg, 5*time.Second)
	if !active || newInfo.PID == oldInfo.PID {
		t.Fatalf("novo daemon inesperado: %+v ativo=%v", newInfo, active)
	}
	t.Cleanup(func() { _ = syscall.Kill(newInfo.PID, syscall.SIGTERM) })
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining.json residual após novo restart")
	}
	if _, err := os.Stat(draining.LockPath(cfg.DataDir())); !os.IsNotExist(err) {
		t.Fatalf("drain.lock residual após novo restart: %v", err)
	}
}
