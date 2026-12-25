package pipeline

import (
	"context"
	"errors"
	"os"

	"github.com/donwellus/aiw/internal/envfile"
)

type envContextKey struct{}

type executionEnv struct {
	snapshot *envfile.Snapshot
	env      []string // ambiente efetivo completo (herdado + arquivo)
}

// envFileExecutionError classifica a falha de env_file como pausa e como
// envfile.ErrEnvFile, permitindo que runner/controle distingam a causa.
type envFileExecutionError struct {
	cause error
}

func (e *envFileExecutionError) Error() string {
	if e == nil || e.cause == nil {
		return "env_file inválido"
	}
	return e.cause.Error()
}

func (e *envFileExecutionError) Unwrap() []error {
	if e == nil {
		return []error{ErrPaused, envfile.ErrEnvFile}
	}
	return []error{ErrPaused, e.cause}
}

// IsEnvFileError informa se o erro decorre de falha de env_file.
func IsEnvFileError(err error) bool {
	return errors.Is(err, envfile.ErrEnvFile)
}

// prepareExecutionEnv lê o env_file no início de cada execução e guarda o
// snapshot imutável e o ambiente efetivo no contexto. Sem env_file é no-op e
// preserva o comportamento atual. Chamadas aninhadas reutilizam o snapshot.
func (p *Pipeline) prepareExecutionEnv(ctx context.Context, run *RunState) (context.Context, error) {
	if p == nil || p.Cfg == nil || !p.Cfg.EnvFileEnabled() {
		return ctx, nil
	}
	if ctx != nil {
		if existing, ok := ctx.Value(envContextKey{}).(*executionEnv); ok && existing != nil {
			return ctx, nil
		}
	}
	snap, err := p.Cfg.LoadEnvFile()
	if err != nil {
		safePath := p.Cfg.EnvFile
		line := 0
		key := ""
		var envErr *envfile.Error
		if errors.As(err, &envErr) {
			if envErr.Path != "" {
				safePath = envErr.Path
			}
			line = envErr.Line
			key = envErr.Key
		}
		if p.Log != nil {
			attrs := []any{"path", safePath, "error", err.Error()}
			if line > 0 {
				attrs = append(attrs, "line", line)
			}
			if key != "" {
				attrs = append(attrs, "key", key)
			}
			p.Log.Error("env_file inválido", attrs...)
		}
		if run != nil {
			meta := map[string]any{"path": safePath, "error": err.Error()}
			if line > 0 {
				meta["line"] = line
			}
			if key != "" {
				meta["key"] = key
			}
			appendEvent(p.runDir(run), "env_file.error", meta)
		}
		return ctx, &envFileExecutionError{cause: err}
	}
	if snap == nil {
		return ctx, nil
	}
	names := snap.Names()
	effective := snap.Env(os.Environ())
	if p.Log != nil {
		p.Log.Info("env_file carregado", "path", snap.RelPath, "variables", names)
	}
	if run != nil {
		appendEvent(p.runDir(run), "env_file.loaded", map[string]any{
			"path":      snap.RelPath,
			"variables": names,
		})
	}
	ctx = context.WithValue(ctx, envContextKey{}, &executionEnv{snapshot: snap, env: effective})
	return ctx, nil
}

// effectiveEnv devolve o ambiente efetivo da execução. Quando env_file está
// configurado, exige o snapshot no contexto (fail-closed).
func (p *Pipeline) effectiveEnv(ctx context.Context) (env []string, enabled bool, err error) {
	if p == nil || p.Cfg == nil || !p.Cfg.EnvFileEnabled() {
		return nil, false, nil
	}
	if ctx == nil {
		return nil, true, errors.New("env_file: snapshot ausente nesta execução")
	}
	execEnv, ok := ctx.Value(envContextKey{}).(*executionEnv)
	if !ok || execEnv == nil {
		return nil, true, errors.New("env_file: snapshot ausente nesta execução")
	}
	return append([]string(nil), execEnv.env...), true, nil
}

// pauseRunForEnvFile marca a run como pausada pelo motivo seguro do env_file,
// sem tocar contadores, rodadas ou orçamento.
func (p *Pipeline) pauseRunForEnvFile(run *RunState, err error) {
	if run == nil || err == nil {
		return
	}
	run.Status = "paused"
	run.Error = err.Error()
	dir := p.runDir(run)
	p.save(run, dir)
	appendEvent(dir, "run.paused", map[string]any{
		"stage":    run.Stage,
		"reason":   run.Error,
		"env_file": true,
	})
}
