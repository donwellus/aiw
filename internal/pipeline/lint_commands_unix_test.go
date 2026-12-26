//go:build unix

package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func TestRunLintTimeoutKillsProcessGroupAndLogs(t *testing.T) {
	setTestTimeouts(t, 50*time.Millisecond, 300*time.Millisecond)
	timeout := 300 * time.Millisecond
	command := `sh -c '(sleep 600) & echo $! > child.pid; sleep 600'`
	_, p, run, _ := newLintTestConfig(t, []string{command}, nil)
	p.Cfg.Defaults.Timeout = config.Duration(timeout)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.lint.timeout"})

	start := time.Now()
	ok, log, err := p.runLint(context.Background(), run, trace)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("runLint: %v", err)
	}
	if ok {
		t.Fatalf("runLint deveria falhar no timeout:\n%s", log)
	}
	if limit := timeout + testWaitDelay + time.Second; elapsed > limit {
		t.Fatalf("runLint demorou %s, limite %s", elapsed, limit)
	}
	pid := waitForPIDFile(t, filepath.Join(run.Worktree, "child.pid"))
	killPIDCleanup(t, pid)
	assertPIDGone(t, pid)
	if !strings.Contains(log, "timeout") || !strings.Contains(log, timeout.String()) {
		t.Fatalf("log sem indicação de timeout/prazo:\n%s", log)
	}
	persisted, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "lint.log"))
	if err != nil {
		t.Fatalf("lint.log ausente: %v", err)
	}
	if !strings.Contains(string(persisted), "timeout") || !strings.Contains(string(persisted), timeout.String()) {
		t.Fatalf("lint.log sem indicação de timeout/prazo:\n%s", persisted)
	}
}

func TestRunLintUsesEnvFile(t *testing.T) {
	cfg, p, run, _ := newLintTestConfig(t, nil, nil)
	cfg.EnvFile = ".aiw/env"
	writeEnvFileForTest(t, cfg.Root, "AIW_LINT_VAR=do-arquivo\n")
	t.Setenv("AIW_LINT_VAR", "herdado")
	out := filepath.Join(run.Worktree, "lint-env.txt")
	cfg.Codebase.LintCommands = []string{fmt.Sprintf(`printf '%%s' "$AIW_LINT_VAR" > '%s'`, out)}
	ctx, err := p.prepareExecutionEnv(context.Background(), run)
	if err != nil {
		t.Fatalf("prepareExecutionEnv: %v", err)
	}
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.lint.env"})
	ok, log, err := p.runLint(ctx, run, trace)
	if err != nil || !ok {
		t.Fatalf("runLint = %v %v\n%s", ok, err, log)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("comando de lint não executou: %v", err)
	}
	if string(data) != "do-arquivo" {
		t.Fatalf("lint recebeu %q; esperado %q", data, "do-arquivo")
	}
}

func TestRunLintWithoutEnvFileInheritsEnvironment(t *testing.T) {
	cfg, p, run, _ := newLintTestConfig(t, nil, nil)
	t.Setenv("AIW_LINT_INHERITED", "herdado")
	out := filepath.Join(run.Worktree, "lint-env-inherited.txt")
	cfg.Codebase.LintCommands = []string{fmt.Sprintf(`printf '%%s' "$AIW_LINT_INHERITED" > '%s'`, out)}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.lint.env-inherited"})
	ok, log, err := p.runLint(context.Background(), run, trace)
	if err != nil || !ok {
		t.Fatalf("runLint = %v %v\n%s", ok, err, log)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("comando de lint não executou: %v", err)
	}
	if string(data) != "herdado" {
		t.Fatalf("lint recebeu %q; esperado %q", data, "herdado")
	}
}

func TestRunLintIsolatesArtifactsFromWorktree(t *testing.T) {
	command := `test ! -e .aiw-run || { echo aiw-run-presente; exit 9; }
test ! -e .aiw-run.parked || { echo parked-presente; exit 9; }
test ! -e .aiw-run.parked.json || { echo marker-presente; exit 9; }
exit 0`
	_, p, run, _ := newLintTestConfig(t, []string{command}, nil)
	seedWorkArtifact(t, run.Worktree, "spec.md", "spec lint\n", 0o640)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.lint.isolation"})
	ok, log, err := p.runLint(context.Background(), run, trace)
	if err != nil || !ok {
		t.Fatalf("runLint = %v %v\n%s", ok, err, log)
	}
	assertArtifactsRestored(t, p, run, map[string]string{"spec.md": "spec lint\n"})
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "lint.log")); err != nil {
		t.Fatalf("lint.log ausente: %v", err)
	}
}

func TestRunLintSerializesWithTestsViaLimiter(t *testing.T) {
	busy := `if [ -e lint-busy ]; then
  echo OVERLAP
  exit 7
fi
touch lint-busy
sleep 0.1
rm -f lint-busy
exit 0`
	_, p, run, recorder := newLintTestConfig(t, []string{busy}, []string{busy})
	lintTrace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.lint.limiter"})
	testTrace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.test.limiter"})
	type outcome struct {
		ok  bool
		log string
		err error
	}
	lintDone := make(chan outcome, 1)
	testDone := make(chan outcome, 1)
	go func() {
		ok, log, err := p.runLint(context.Background(), run, lintTrace)
		lintDone <- outcome{ok, log, err}
	}()
	go func() {
		ok, log, err := p.runTests(context.Background(), run, testTrace)
		testDone <- outcome{ok, log, err}
	}()
	for _, ch := range []chan outcome{lintDone, testDone} {
		got := <-ch
		if got.err != nil || !got.ok {
			t.Fatalf("execução concorrente falhou: ok=%v err=%v\n%s", got.ok, got.err, got.log)
		}
	}
	if len(recorder.Traces()) != 2 {
		t.Fatalf("traces = %d", len(recorder.Traces()))
	}
}
