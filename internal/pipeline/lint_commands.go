package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/donwellus/aiw/internal/process"
	"github.com/donwellus/aiw/internal/telemetry"
)

var (
	testKillGrace = process.DefaultKillGrace
	testWaitDelay = process.DefaultWaitDelay
)

type commandRunSpec struct {
	commands        []string
	logName         string
	spanName        string
	eventName       string
	emptyLogMessage string
}

// runLocalCommands executa comandos locais no worktree com o mesmo tratamento
// de ambiente, timeout, concorrência, isolamento de artefatos e log usado por
// testes e lint. Quando commands é vazio e emptyLogMessage também é vazio, não
// há efeitos colaterais: retorna ok=true sem gravar log, evento ou span.
func (p *Pipeline) runLocalCommands(ctx context.Context, run *RunState, trace telemetry.Trace, spec commandRunSpec) (bool, string, error) {
	if len(spec.commands) == 0 && spec.emptyLogMessage == "" {
		return true, "", nil
	}
	env, envEnabled, envErr := p.effectiveEnv(ctx)
	if envErr != nil {
		return false, "", envErr
	}
	span := trace.Span(spec.spanName, map[string]any{"commands": spec.commands})
	var buf bytes.Buffer
	ok := true
	if len(spec.commands) == 0 {
		buf.WriteString(spec.emptyLogMessage)
	} else {
		release, err := p.Limiter.Acquire(ctx, "test:"+filepath.Clean(run.Repo), p.Cfg.Workspace.MaxTestConcurrency)
		if err != nil {
			span.End(nil, err)
			return false, "", err
		}
		defer release()
		parkErr := p.withWorkArtifactsParked(run, func() error {
			for _, command := range spec.commands {
				fmt.Fprintf(&buf, "$ %s\n", command)
				timeout := p.Cfg.Defaults.Timeout.Std()
				cctx := ctx
				var cancel context.CancelFunc
				if timeout > 0 {
					cctx, cancel = context.WithTimeout(ctx, timeout)
				}
				cmd := exec.CommandContext(cctx, "/bin/sh", "-c", command)
				cmd.Dir = run.Worktree
				if envEnabled {
					cmd.Env = env
				}
				cleanup := process.ConfigureCommand(cmd, testKillGrace, testWaitDelay)
				out, err := cmd.CombinedOutput()
				cleanup()
				timedOut := err != nil && timeout > 0 && errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
				if cancel != nil {
					cancel()
				}
				buf.Write(out)
				if err != nil {
					ok = false
					if timedOut {
						fmt.Fprintf(&buf, "\n[falhou: timeout: prazo de %s excedido: %v]\n", timeout, err)
					} else {
						fmt.Fprintf(&buf, "\n[falhou: %v]\n", err)
					}
				} else {
					buf.WriteString("\n[ok]\n")
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
			}
			return nil
		})
		if parkErr != nil {
			span.End(nil, parkErr)
			return false, buf.String(), parkErr
		}
	}
	log := buf.String()
	p.writeWork(run, spec.logName, log)
	p.mirror(run)
	span.End(map[string]any{"ok": ok}, nil)
	appendEvent(p.runDir(run), spec.eventName, map[string]any{"ok": ok})
	return ok, log, nil
}

func (p *Pipeline) runTests(ctx context.Context, run *RunState, trace telemetry.Trace) (bool, string, error) {
	return p.runLocalCommands(ctx, run, trace, commandRunSpec{
		commands:        p.Cfg.TestCommands(),
		logName:         "test.log",
		spanName:        "stage.test",
		eventName:       "tests.result",
		emptyLogMessage: "nenhum comando de teste configurado em codebase.test_commands\n",
	})
}

func (p *Pipeline) runLint(ctx context.Context, run *RunState, trace telemetry.Trace) (bool, string, error) {
	return p.runLocalCommands(ctx, run, trace, commandRunSpec{
		commands:  p.Cfg.LintCommands(),
		logName:   "lint.log",
		spanName:  "stage.lint",
		eventName: "lint.result",
	})
}

// runValidation executa lint (quando configurado) antes dos testes. Se o lint
// falhar, os testes não rodam nesta rodada. failure identifica a validação que
// falhou ("lint" ou "test"); sucesso retorna o log dos testes.
func (p *Pipeline) runValidation(ctx context.Context, run *RunState, trace telemetry.Trace) (ok bool, log string, failure string, err error) {
	if len(p.Cfg.LintCommands()) > 0 {
		ok, log, err = p.runLint(ctx, run, trace)
		if err != nil {
			return ok, log, "lint", err
		}
		if !ok {
			return false, log, "lint", nil
		}
	}
	ok, log, err = p.runTests(ctx, run, trace)
	if err != nil {
		return false, log, "test", err
	}
	if !ok {
		return false, log, "test", nil
	}
	return true, log, "", nil
}

func (p *Pipeline) runValidationWithRetry(
	ctx context.Context,
	run *RunState,
	trace telemetry.Trace,
	stage string,
	round int,
	retry func(kind, failedLog string) error,
) (bool, string, string, error) {
	return p.runValidationWithRetryRounds(ctx, run, trace, stage,
		func(int) int { return round },
		func(kind, failedLog string, _ int) error { return retry(kind, failedLog) })
}

func (p *Pipeline) runValidationWithRetryRounds(
	ctx context.Context,
	run *RunState,
	trace telemetry.Trace,
	stage string,
	roundFor func(attempt int) int,
	retry func(kind, failedLog string, round int) error,
) (bool, string, string, error) {
	attempts := 0
	for {
		ok, log, failure, err := p.runValidation(ctx, run, trace)
		if err != nil {
			return false, "", failure, err
		}
		if ok || attempts >= p.Cfg.Defaults.MaxTestRetries {
			return ok, log, failure, nil
		}
		if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
			return false, log, failure, err
		}
		attempts++
		round := roundFor(attempts)
		eventName := "tests.retry"
		if failure == "lint" {
			eventName = "lint.retry"
		}
		appendEvent(p.runDir(run), eventName, map[string]any{
			"attempt": attempts,
			"stage":   stage,
			"round":   round,
		})
		if err := retry(failure, log, round); err != nil {
			return false, log, failure, err
		}
	}
}

// validationFailureFeedback monta o feedback de correção para a validação que
// falhou usando o extrato determinístico do log correspondente.
func (p *Pipeline) validationFailureFeedback(run *RunState, kind, failedLog string) string {
	if kind == "lint" {
		return "O lint local falhou após a correção. Corrija os problemas:\n\n" +
			p.digestLogBlock(run, "validation.lint", p.workArtifact(run, "lint.log"), failedLog, 30000) +
			"\n\nLog completo: .aiw-run/lint.log\n"
	}
	return p.testFailureFeedback(run, failedLog)
}

// validateBeforeDelivery valida lint/testes antes de commit/push/PR e, em
// falha, aciona a correção local existente respeitando max_test_retries. Falha
// persistente grava delivery-blocked.md e bloqueia a entrega.
func (p *Pipeline) validateBeforeDelivery(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64) error {
	initialRound := p.nextCorrectionRound(run)
	ok, log, failure, err := p.runValidationWithRetryRounds(ctx, run, trace, "deliver",
		func(attempt int) int { return initialRound + attempt - 1 },
		func(kind, failedLog string, round int) error {
			feedback := "A validação local falhou antes da entrega. Corrija os problemas:\n\n" +
				p.validationFailureFeedback(run, kind, failedLog)
			if err := p.correctWithFeedback(ctx, run, trace, feedback, 0, round, budget); err != nil {
				return err
			}
			return p.stopRequested(ctx, p.runDir(run))
		})
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	message := "testes falharam antes da entrega"
	if failure == "lint" {
		message = "lint local falhou antes da entrega"
	}
	path := p.workArtifact(run, "delivery-blocked.md")
	logPath := p.promptLogPathForFailure(run, failure)
	logBlock := p.digestLogBlock(run, "delivery.blocked_log", logPath, log, 20000)
	p.writeWork(run, "delivery-blocked.md", "# Entrega bloqueada\n\n"+message+".\n\n```\n"+logBlock+"\n```\n")
	p.mirror(run)
	p.save(run, p.runDir(run))
	return fmt.Errorf("%w: validação local (%s) falhou antes da entrega; veja %s", ErrDeliveryPending, failure, path)
}

// nextCorrectionRound escolhe o próximo correction-round-N.md livre,
// considerando artefatos existentes no worktree/run e o round da revisão.
func (p *Pipeline) nextCorrectionRound(run *RunState) int {
	max := 0
	if run != nil && run.ReviewProgress != nil && run.ReviewProgress.Round > max {
		max = run.ReviewProgress.Round
	}
	consider := func(name string) {
		if !strings.HasPrefix(name, "correction-round-") || !strings.HasSuffix(name, ".md") {
			return
		}
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "correction-round-"), ".md"))
		if err == nil && n > max {
			max = n
		}
	}
	if run != nil {
		for _, dir := range []string{filepath.Join(run.Worktree, ".aiw-run"), p.runDir(run)} {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				consider(entry.Name())
			}
		}
		for key := range run.Artifacts {
			consider(filepath.Base(key))
		}
	}
	return max + 1
}
