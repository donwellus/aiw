//go:build unix

package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func setTestTimeouts(t *testing.T, grace, waitDelay time.Duration) {
	t.Helper()
	oldGrace, oldWait := testKillGrace, testWaitDelay
	testKillGrace, testWaitDelay = grace, waitDelay
	t.Cleanup(func() {
		testKillGrace, testWaitDelay = oldGrace, oldWait
	})
}

func newTestCommandPipeline(t *testing.T, command string, timeout time.Duration) (*Pipeline, *RunState, telemetry.Trace) {
	t.Helper()
	cfg := &config.Config{
		Root: t.TempDir(),
		Codebase: config.CodebaseConfig{
			TestCommands: []string{command},
		},
		Telemetry: config.TelemetryConfig{Provider: "noop"},
		Defaults:  config.Defaults{Timeout: config.Duration(timeout)},
		Workspace: config.WorkspaceConfig{MaxTestConcurrency: 1},
	}
	p := New(cfg)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: "run-tests-timeout"})
	worktree := t.TempDir()
	run := &RunState{ID: "run-tests-timeout", Worktree: worktree, Repo: worktree}
	return p, run, trace
}

func waitForPIDFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
			if parseErr == nil && pid > 0 {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("PID não apareceu em %s: %v", path, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func killPIDCleanup(t *testing.T, pid int) {
	t.Helper()
	t.Cleanup(func() {
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

func assertPIDGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("descendente %d sobreviveu ao timeout: Kill(pid, 0) = %v", pid, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRunTestsTimeoutKillsProcessGroup(t *testing.T) {
	setTestTimeouts(t, 50*time.Millisecond, 300*time.Millisecond)
	timeout := 300 * time.Millisecond
	command := `sh -c '(sleep 600) & echo $! > child.pid; sleep 600'`
	p, run, trace := newTestCommandPipeline(t, command, timeout)

	start := time.Now()
	ok, log, err := p.runTests(context.Background(), run, trace)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("runTests: %v", err)
	}
	if ok {
		t.Fatalf("runTests deveria falhar no timeout:\n%s", log)
	}
	if limit := timeout + testWaitDelay + time.Second; elapsed > limit {
		t.Fatalf("runTests demorou %s, limite %s", elapsed, limit)
	}

	pid := waitForPIDFile(t, filepath.Join(run.Worktree, "child.pid"))
	killPIDCleanup(t, pid)
	assertPIDGone(t, pid)

	if !strings.Contains(log, "timeout") || !strings.Contains(log, timeout.String()) {
		t.Fatalf("log sem indicação de timeout/prazo:\n%s", log)
	}
	if strings.TrimSpace(log) == "[falhou: signal: killed]" {
		t.Fatalf("log não deveria ser apenas killed:\n%s", log)
	}
	persisted, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "test.log"))
	if err != nil {
		t.Fatalf("test.log ausente: %v", err)
	}
	if !strings.Contains(string(persisted), "timeout") || !strings.Contains(string(persisted), timeout.String()) {
		t.Fatalf("test.log sem indicação de timeout/prazo:\n%s", persisted)
	}
}

func TestRunTestsTimeoutKillsProcessGroupIgnoringSIGTERM(t *testing.T) {
	setTestTimeouts(t, 50*time.Millisecond, 300*time.Millisecond)
	timeout := 300 * time.Millisecond
	command := `sh -c "trap '' TERM; (trap '' TERM; sleep 600) & echo \$! > child.pid; sleep 600"`
	p, run, trace := newTestCommandPipeline(t, command, timeout)

	start := time.Now()
	ok, log, err := p.runTests(context.Background(), run, trace)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("runTests: %v", err)
	}
	if ok {
		t.Fatalf("runTests deveria falhar no timeout:\n%s", log)
	}
	if limit := timeout + testWaitDelay + time.Second; elapsed > limit {
		t.Fatalf("runTests demorou %s, limite %s", elapsed, limit)
	}

	pid := waitForPIDFile(t, filepath.Join(run.Worktree, "child.pid"))
	killPIDCleanup(t, pid)
	assertPIDGone(t, pid)

	if !strings.Contains(log, "timeout") || !strings.Contains(log, timeout.String()) {
		t.Fatalf("log sem indicação de timeout/prazo:\n%s", log)
	}
}

func TestRunTestsTimeoutReleasesLimiter(t *testing.T) {
	setTestTimeouts(t, 50*time.Millisecond, 300*time.Millisecond)
	timeout := 200 * time.Millisecond
	command := `sh -c '(sleep 600) & echo $! > child.pid; sleep 600'`
	p, run, trace := newTestCommandPipeline(t, command, timeout)

	ok, log, err := p.runTests(context.Background(), run, trace)
	if err != nil {
		t.Fatalf("runTests: %v", err)
	}
	if ok {
		t.Fatalf("runTests deveria falhar no timeout:\n%s", log)
	}
	pid := waitForPIDFile(t, filepath.Join(run.Worktree, "child.pid"))
	killPIDCleanup(t, pid)
	assertPIDGone(t, pid)

	acqCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	release, err := p.Limiter.Acquire(acqCtx, "test:"+filepath.Clean(run.Repo), 1)
	if err != nil {
		t.Fatalf("limiter não foi liberado após timeout: %v", err)
	}
	release()
}

func TestRunTestsParentContextCancelKillsProcessGroup(t *testing.T) {
	setTestTimeouts(t, 50*time.Millisecond, 300*time.Millisecond)
	command := `sh -c '(sleep 600) & echo $! > child.pid; sleep 600'`
	p, run, trace := newTestCommandPipeline(t, command, time.Minute)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		ok  bool
		log string
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, log, err := p.runTests(ctx, run, trace)
		done <- result{ok, log, err}
	}()

	pid := waitForPIDFile(t, filepath.Join(run.Worktree, "child.pid"))
	killPIDCleanup(t, pid)
	cancelStart := time.Now()
	cancel()

	select {
	case got := <-done:
		elapsed := time.Since(cancelStart)
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("erro = %v, esperado context.Canceled", got.err)
		}
		if got.ok {
			t.Fatalf("runTests deveria falhar no cancelamento:\n%s", got.log)
		}
		if limit := testWaitDelay + time.Second; elapsed > limit {
			t.Fatalf("runTests demorou %s após cancelar, limite %s", elapsed, limit)
		}
		if strings.Contains(got.log, "timeout: prazo de") {
			t.Fatalf("cancelamento do contexto pai não deve ser rotulado como timeout:\n%s", got.log)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runTests não retornou após cancelamento do contexto")
	}

	assertPIDGone(t, pid)
}

func TestRunTestsFailureBeforeTimeoutPreservesBehavior(t *testing.T) {
	setTestTimeouts(t, 50*time.Millisecond, 300*time.Millisecond)
	command := `sh -c 'echo falha; exit 3'`
	p, run, trace := newTestCommandPipeline(t, command, time.Minute)

	ok, log, err := p.runTests(context.Background(), run, trace)
	if err != nil {
		t.Fatalf("runTests: %v", err)
	}
	if ok {
		t.Fatalf("runTests deveria falhar:\n%s", log)
	}
	if !strings.Contains(log, "falha") || !strings.Contains(log, "[falhou:") {
		t.Fatalf("log sem saída/falha esperada:\n%s", log)
	}
	if strings.Contains(log, "timeout") {
		t.Fatalf("falha antes do timeout não deve mencionar timeout:\n%s", log)
	}
}

func seedWorkArtifact(t *testing.T, wt, name, content string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(wt, ".aiw-run", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func assertArtifactsRestored(t *testing.T, p *Pipeline, run *RunState, want map[string]string) {
	t.Helper()
	for name, content := range want {
		path := filepath.Join(run.Worktree, ".aiw-run", name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("artefato %s não restaurado: %v", name, err)
		}
		if string(data) != content {
			t.Fatalf("artefato %s = %q; esperado %q", name, data, content)
		}
	}
	runDir := p.runDir(run)
	for _, path := range []string{
		filepath.Join(runDir, ParkedArtifactsDirName),
		filepath.Join(runDir, ParkedArtifactsMarkerName),
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("resíduo de estacionamento em %s: %v", path, err)
		}
	}
}

func TestRunTestsIsolatesArtifactsFromWorktree(t *testing.T) {
	command := `test ! -e .aiw-run || { echo aiw-run-presente; exit 9; }
test ! -e .aiw-run.parked || { echo parked-presente; exit 9; }
test ! -e .aiw-run.parked.json || { echo marker-presente; exit 9; }
exit 0`
	p, run, trace := newTestCommandPipeline(t, command, time.Minute)
	seedWorkArtifact(t, run.Worktree, "spec.md", "spec\n", 0o640)
	seedWorkArtifact(t, run.Worktree, "review-checkpoints.json",
		`{"version":2,"entries":[{"round":0,"files":["a.txt"],"hash":"h","content":"ok"}]}`+"\n", 0o644)
	store := p.loadReviewCheckpoints(run)
	if len(store.Entries) != 1 {
		t.Fatalf("checkpoint não lido antes dos testes: %+v", store)
	}

	ok, log, err := p.runTests(context.Background(), run, trace)
	if err != nil {
		t.Fatalf("runTests: %v\n%s", err, log)
	}
	if !ok {
		t.Fatalf("runTests deveria passar com .aiw-run isolado:\n%s", log)
	}
	assertArtifactsRestored(t, p, run, map[string]string{
		"spec.md":                 "spec\n",
		"review-checkpoints.json": `{"version":2,"entries":[{"round":0,"files":["a.txt"],"hash":"h","content":"ok"}]}` + "\n",
	})
	restored, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "review-checkpoints.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(restored), "\n") {
		t.Fatalf("checkpoint restaurado sem newline final: %q", restored)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "test.log")); err != nil {
		t.Fatalf("test.log ausente: %v", err)
	}
}

func TestRunTestsRestoresArtifactsOnCommandFailure(t *testing.T) {
	p, run, trace := newTestCommandPipeline(t, `test ! -e .aiw-run && exit 3`, time.Minute)
	seedWorkArtifact(t, run.Worktree, "spec.md", "spec falha\n", 0o644)

	ok, log, err := p.runTests(context.Background(), run, trace)
	if err != nil {
		t.Fatalf("runTests: %v\n%s", err, log)
	}
	if ok {
		t.Fatalf("runTests deveria falhar pelo comando:\n%s", log)
	}
	assertArtifactsRestored(t, p, run, map[string]string{"spec.md": "spec falha\n"})
}

func TestRunTestsRestoresArtifactsOnTimeout(t *testing.T) {
	setTestTimeouts(t, 50*time.Millisecond, 300*time.Millisecond)
	p, run, trace := newTestCommandPipeline(t, `test ! -e .aiw-run && sleep 5`, 150*time.Millisecond)
	seedWorkArtifact(t, run.Worktree, "spec.md", "spec timeout\n", 0o644)

	ok, log, err := p.runTests(context.Background(), run, trace)
	if err != nil {
		t.Fatalf("runTests: %v\n%s", err, log)
	}
	if ok {
		t.Fatalf("runTests deveria estourar timeout:\n%s", log)
	}
	assertArtifactsRestored(t, p, run, map[string]string{"spec.md": "spec timeout\n"})
}

func TestRunTestsRestoresArtifactsOnCanceledContext(t *testing.T) {
	setTestTimeouts(t, 50*time.Millisecond, 300*time.Millisecond)
	p, run, trace := newTestCommandPipeline(t, `test ! -e .aiw-run && sleep 5`, time.Minute)
	seedWorkArtifact(t, run.Worktree, "spec.md", "spec cancelado\n", 0o644)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	ok, log, err := p.runTests(ctx, run, trace)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("erro = %v, esperado context.Canceled (ok=%v):\n%s", err, ok, log)
	}
	if ok {
		t.Fatalf("runTests não deveria passar no cancelamento:\n%s", log)
	}
	assertArtifactsRestored(t, p, run, map[string]string{"spec.md": "spec cancelado\n"})
}

func TestRunTestsWithoutCommandsDoesNotParkArtifacts(t *testing.T) {
	p, run, trace := newTestCommandPipeline(t, "true", time.Minute)
	p.Cfg.Codebase.TestCommands = nil
	runDir := p.runDir(run)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seedWorkArtifact(t, run.Worktree, "spec.md", "spec sem comandos\n", 0o644)

	ok, _, err := p.runTests(context.Background(), run, trace)
	if err != nil || !ok {
		t.Fatalf("runTests sem comandos: ok=%v err=%v", ok, err)
	}
	for _, path := range []string{
		filepath.Join(runDir, ParkedArtifactsDirName),
		filepath.Join(runDir, ParkedArtifactsMarkerName),
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("sem comandos não deveria estacionar %s: %v", path, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md")); err != nil || string(got) != "spec sem comandos\n" {
		t.Fatalf("artefato alterado: %q err=%v", got, err)
	}
}
