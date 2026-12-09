package daemonstop

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/process"
	"github.com/donwellus/aiw/internal/worktree"
)

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{Root: t.TempDir()}
}

func writeInfo(t *testing.T, cfg *config.Config, pid int) {
	t.Helper()
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{
		PID:       pid,
		StartedAt: time.Now().UTC(),
		Workers:   1,
	}); err != nil {
		t.Fatal(err)
	}
}

func startProcess(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

func shortenGraces(t *testing.T) {
	t.Helper()
	oldForce, oldKill := forceGrace, killWait
	forceGrace = 100 * time.Millisecond
	killWait = 2 * time.Second
	t.Cleanup(func() {
		forceGrace = oldForce
		killWait = oldKill
	})
}

func assertStateRemoved(t *testing.T, cfg *config.Config) {
	t.Helper()
	if _, err := os.Stat(control.DaemonPath(cfg)); !os.IsNotExist(err) {
		t.Fatalf("daemon.json deveria estar ausente: %v", err)
	}
}

func TestStopDrain(t *testing.T) {
	cfg := testConfig(t)
	drainPath := draining.Path(cfg.DataDir())
	proc := startProcess(t, "sh", "-c", `while [ ! -f "$1" ]; do sleep 0.05; done`, "sh", drainPath)
	writeInfo(t, cfg, proc.Process.Pid)

	result, err := Stop(context.Background(), cfg, Options{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !result.Drained || result.Forced {
		t.Fatalf("result = %+v", result)
	}
	if result.PID != proc.Process.Pid {
		t.Fatalf("pid = %d, quer %d", result.PID, proc.Process.Pid)
	}
	if process.Alive(proc.Process.Pid) {
		t.Fatal("processo deveria ter morrido")
	}
	if !result.RemovedState {
		t.Fatalf("RemovedState = false")
	}
	if result.Elapsed >= 5*time.Second {
		t.Fatalf("stop lento: %s", result.Elapsed)
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("estado de draining deveria ter sido removido")
	}
	assertStateRemoved(t, cfg)
}

func TestStopForce(t *testing.T) {
	shortenGraces(t)
	cfg := testConfig(t)
	proc := startProcess(t, "sh", "-c", `trap "" TERM; while :; do sleep 0.1; done`)
	writeInfo(t, cfg, proc.Process.Pid)

	result, err := Stop(context.Background(), cfg, Options{Force: true})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !result.Forced || result.Drained {
		t.Fatalf("result = %+v", result)
	}
	if result.ActiveRuns == nil || result.QueuedTasks == nil || result.Transitions == nil {
		t.Fatalf("arrays de observabilidade não podem ser nil: %+v", result)
	}
	if process.Alive(proc.Process.Pid) {
		t.Fatal("processo deveria ter morrido após SIGKILL")
	}
	assertStateRemoved(t, cfg)
}

func TestStopTimeoutKeepsDaemonAlive(t *testing.T) {
	cfg := testConfig(t)
	proc := startProcess(t, "sleep", "60")
	writeInfo(t, cfg, proc.Process.Pid)

	result, err := Stop(context.Background(), cfg, Options{Timeout: 200 * time.Millisecond})
	if err == nil {
		t.Fatal("Stop deveria retornar erro de timeout")
	}
	if !strings.Contains(err.Error(), "200ms") {
		t.Fatalf("erro sem timeout: %v", err)
	}
	if !strings.Contains(err.Error(), "mantido vivo") {
		t.Fatalf("erro sem 'mantido vivo': %v", err)
	}
	if result.Drained || result.Forced || !result.TimedOut {
		t.Fatalf("result = %+v", result)
	}
	if !process.Alive(proc.Process.Pid) {
		t.Fatal("processo deveria continuar vivo após timeout sem --force")
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("estado de draining deveria ter sido removido no timeout")
	}
	if _, statErr := os.Stat(control.DaemonPath(cfg)); statErr != nil {
		t.Fatalf("daemon.json deveria ser preservado: %v", statErr)
	}
	data, readErr := os.ReadFile(daemonevents.Path(cfg))
	if readErr != nil {
		t.Fatalf("lendo auditoria: %v", readErr)
	}
	if !strings.Contains(string(data), daemonevents.EventDrainTimeout) {
		t.Fatalf("auditoria sem %s: %s", daemonevents.EventDrainTimeout, data)
	}
}

func TestStopDrainedEventAfterRequest(t *testing.T) {
	cfg := testConfig(t)
	proc := startProcess(t, "sleep", "60")
	writeInfo(t, cfg, proc.Process.Pid)

	eventWritten := false
	result, err := Stop(context.Background(), cfg, Options{
		Timeout: 300 * time.Millisecond,
		OnEvent: func(event Event) {
			if event.Kind != EventSnapshot {
				return
			}
			if appendErr := daemonevents.Append(cfg, daemonevents.Event{
				Name: daemonevents.EventStopped,
				PID:  proc.Process.Pid,
				Time: time.Now().UTC(),
			}); appendErr != nil {
				t.Errorf("gravando daemon.stopped: %v", appendErr)
			}
			eventWritten = true
		},
	})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !eventWritten {
		t.Fatal("evento daemon.stopped não foi gravado pelo teste")
	}
	if !result.Drained || result.TimedOut || result.Forced {
		t.Fatalf("result = %+v", result)
	}
	if !result.RemovedState {
		t.Fatalf("RemovedState = false")
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("estado de draining deveria ter sido removido")
	}
	assertStateRemoved(t, cfg)
	data, readErr := os.ReadFile(daemonevents.Path(cfg))
	if readErr != nil {
		t.Fatalf("lendo auditoria: %v", readErr)
	}
	if strings.Contains(string(data), daemonevents.EventDrainTimeout) {
		t.Fatalf("evento não deveria emitir %s: %s", daemonevents.EventDrainTimeout, data)
	}
}

func TestStopIgnoresStaleStoppedEvent(t *testing.T) {
	cfg := testConfig(t)
	proc := startProcess(t, "sleep", "60")
	writeInfo(t, cfg, proc.Process.Pid)
	if err := daemonevents.Append(cfg, daemonevents.Event{
		Name: daemonevents.EventStopped,
		PID:  proc.Process.Pid,
		Time: time.Now().UTC().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	result, err := Stop(context.Background(), cfg, Options{Timeout: 150 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "mantido vivo") {
		t.Fatalf("erro = %v", err)
	}
	if !result.TimedOut || result.Drained {
		t.Fatalf("result = %+v", result)
	}
	if _, statErr := os.Stat(control.DaemonPath(cfg)); statErr != nil {
		t.Fatalf("daemon.json deveria ser preservado: %v", statErr)
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining deveria ser removido no timeout")
	}
}

func TestStopIdempotentWithoutDaemon(t *testing.T) {
	cfg := testConfig(t)

	result, err := Stop(context.Background(), cfg, Options{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if result.PID != 0 || result.RemovedState {
		t.Fatalf("result = %+v", result)
	}
	if result.ActiveRuns == nil || result.QueuedTasks == nil || result.Transitions == nil {
		t.Fatalf("arrays de observabilidade não podem ser nil: %+v", result)
	}
	if len(result.ActiveRuns) != 0 || len(result.QueuedTasks) != 0 || len(result.Transitions) != 0 {
		t.Fatalf("sem daemon vivo não deveria haver snapshot: %+v", result)
	}
}

func TestStopRemovesInvalidState(t *testing.T) {
	cfg := testConfig(t)
	if err := os.MkdirAll(cfg.DataDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(control.DaemonPath(cfg), []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := Stop(context.Background(), cfg, Options{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !result.RemovedState {
		t.Fatalf("result = %+v", result)
	}
	assertStateRemoved(t, cfg)
}

func TestStopRemovesDeadPIDState(t *testing.T) {
	cfg := testConfig(t)
	proc := exec.Command("true")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	deadPID := proc.Process.Pid
	_ = proc.Wait()
	writeInfo(t, cfg, deadPID)

	result, err := Stop(context.Background(), cfg, Options{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !result.RemovedState {
		t.Fatalf("result = %+v", result)
	}
	assertStateRemoved(t, cfg)
}

func TestRemoveStatePreservesLiveDivergentPID(t *testing.T) {
	cfg := testConfig(t)
	proc := startProcess(t, "sleep", "60")
	writeInfo(t, cfg, proc.Process.Pid)

	removed, warning, err := removeState(cfg, proc.Process.Pid+1)
	if err != nil {
		t.Fatalf("removeState: %v", err)
	}
	if removed {
		t.Fatal("estado de PID divergente vivo não deveria ser removido")
	}
	if warning == "" {
		t.Fatal("warning esperado para estado preservado")
	}
	if _, err := os.Stat(control.DaemonPath(cfg)); err != nil {
		t.Fatalf("daemon.json deveria ser preservado: %v", err)
	}
}

func TestStopRejectsAIWWorktree(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "initial")
	wt, err := worktree.Create(context.Background(), repo, filepath.Join(repo, ".aiw"), "run-stop", "")
	if err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{Root: wt.Path}
	_, err = Stop(context.Background(), cfg, Options{Timeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "worktree AIW") {
		t.Fatalf("err = %v", err)
	}
}

func TestStopRejectsNilConfig(t *testing.T) {
	_, err := Stop(context.Background(), nil, Options{})
	if err == nil || !strings.Contains(err.Error(), "configuração vazia") {
		t.Fatalf("err = %v", err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
}

func setDrainTimeout(cfg *config.Config, value time.Duration) {
	duration := config.Duration(value)
	cfg.Defaults.DrainTimeout = &duration
}

func TestResolveTimeoutPrecedence(t *testing.T) {
	cases := []struct {
		name       string
		explicit   time.Duration
		configured time.Duration
		configSet  bool
		want       time.Duration
		wantOrigin string
	}{
		{name: "default", want: DefaultTimeout, wantOrigin: draining.OriginDefault},
		{name: "config", configured: 10 * time.Minute, configSet: true, want: 10 * time.Minute, wantOrigin: draining.OriginConfig},
		{name: "flag vence config", explicit: 2 * time.Minute, configured: 10 * time.Minute, configSet: true, want: 2 * time.Minute, wantOrigin: draining.OriginFlag},
		{name: "zero cai em config", configured: 10 * time.Minute, configSet: true, want: 10 * time.Minute, wantOrigin: draining.OriginConfig},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			if tc.configSet {
				setDrainTimeout(cfg, tc.configured)
			}
			got, origin := resolveTimeout(cfg, Options{Timeout: tc.explicit})
			if got != tc.want || origin != tc.wantOrigin {
				t.Fatalf("(%s, %s), quer (%s, %s)", got, origin, tc.want, tc.wantOrigin)
			}
		})
	}
}

func waitDrainState(t *testing.T, cfg *config.Config) draining.State {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if state, ok := draining.Read(cfg.DataDir()); ok {
			return state
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("draining.json não foi criado")
	return draining.State{}
}

type stopOutcome struct {
	result *Result
	err    error
}

func TestStopUsesConfigTimeout(t *testing.T) {
	cfg := testConfig(t)
	setDrainTimeout(cfg, 300*time.Millisecond)
	proc := startProcess(t, "sleep", "60")
	writeInfo(t, cfg, proc.Process.Pid)

	done := make(chan stopOutcome, 1)
	go func() {
		result, err := Stop(context.Background(), cfg, Options{})
		done <- stopOutcome{result: result, err: err}
	}()

	state := waitDrainState(t, cfg)
	if state.Timeout != "300ms" || state.TimeoutOrigin != draining.OriginConfig {
		t.Fatalf("timeout = %q origin = %q", state.Timeout, state.TimeoutOrigin)
	}

	select {
	case got := <-done:
		if got.err == nil || !strings.Contains(got.err.Error(), "300ms") {
			t.Fatalf("erro = %v", got.err)
		}
		if got.result == nil || !got.result.TimedOut {
			t.Fatalf("result = %+v", got.result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop não retornou")
	}
	if !process.Alive(proc.Process.Pid) {
		t.Fatal("processo deveria continuar vivo após timeout")
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining deveria ser removido no timeout")
	}
}

func TestStopFlagBeatsConfig(t *testing.T) {
	cfg := testConfig(t)
	setDrainTimeout(cfg, 10*time.Minute)
	proc := startProcess(t, "sleep", "60")
	writeInfo(t, cfg, proc.Process.Pid)

	done := make(chan stopOutcome, 1)
	go func() {
		result, err := Stop(context.Background(), cfg, Options{Timeout: 200 * time.Millisecond})
		done <- stopOutcome{result: result, err: err}
	}()

	state := waitDrainState(t, cfg)
	if state.Timeout != "200ms" || state.TimeoutOrigin != draining.OriginFlag {
		t.Fatalf("timeout = %q origin = %q", state.Timeout, state.TimeoutOrigin)
	}

	select {
	case got := <-done:
		if got.err == nil || !strings.Contains(got.err.Error(), "200ms") || strings.Contains(got.err.Error(), "10m0s") {
			t.Fatalf("erro = %v", got.err)
		}
		if got.result == nil || !got.result.TimedOut {
			t.Fatalf("result = %+v", got.result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop não retornou")
	}
	if !process.Alive(proc.Process.Pid) {
		t.Fatal("processo deveria continuar vivo após timeout")
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining deveria ser removido no timeout")
	}
}
