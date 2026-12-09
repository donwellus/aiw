package pipeline

import (
	"context"
	"errors"
	"strings"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/worktree"
)

// remoteEfetivo devolve o nome do remote do codebase da run, normalizando
// vazio/`none` para "" (local).
func remoteEfetivo(run *RunState) string {
	if run == nil {
		return ""
	}
	return worktree.NormalizeRemote(run.CodebaseRemote)
}

// baseBranch devolve a branch base da run, usando run.BaseBranch quando
// persistida e o default do remote efetivo como fallback.
func baseBranch(ctx context.Context, run *RunState) string {
	if run == nil {
		return ""
	}
	if strings.TrimSpace(run.BaseBranch) != "" {
		return run.BaseBranch
	}
	return worktree.DefaultBranch(ctx, run.Repo, remoteEfetivo(run))
}

// remoteRef devolve <remote>/<branch> quando há remote efetivo; senão a branch
// local.
func remoteRef(run *RunState, branch string) string {
	if remote := remoteEfetivo(run); remote != "" {
		return remote + "/" + branch
	}
	return branch
}

// newCodebaseWarnings calcula os warnings ainda não persistidos, preservando a
// ordem de Resolved.Warnings.
func newCodebaseWarnings(persisted, resolved []string) []string {
	if len(resolved) == 0 {
		return nil
	}
	known := make(map[string]bool, len(persisted))
	for _, warning := range persisted {
		known[warning] = true
	}
	var fresh []string
	for _, warning := range resolved {
		if known[warning] {
			continue
		}
		known[warning] = true
		fresh = append(fresh, warning)
	}
	return fresh
}

// emitCodebaseWarnings registra os warnings de codebase no log e no
// events.jsonl da run. Deve ser chamado somente depois de persistir
// CodebaseWarnings, para que o resume não duplique os eventos.
func (p *Pipeline) emitCodebaseWarnings(dir string, warnings []string) {
	for _, message := range warnings {
		p.Log.Warn("codebase", "warning", message)
		appendEvent(dir, "codebase.warning", map[string]any{"message": message})
	}
}

// emitBaseFetch registra no log e no events.jsonl o resultado da tentativa
// best-effort de atualizar a base no remoto durante a criação de run nova.
func (p *Pipeline) emitBaseFetch(dir string, fetch codebase.BaseFetch) {
	if !fetch.Attempted {
		return
	}
	if fetch.Err != nil {
		p.Log.Warn("fetch da base falhou; usando base local",
			"remote", fetch.Remote, "branch", fetch.Branch, "error", fetch.Err)
		appendEvent(dir, "base.fetch.failed", map[string]any{
			"remote":   fetch.Remote,
			"branch":   fetch.Branch,
			"base_ref": fetch.BaseRef,
			"error":    fetch.Err.Error(),
			"commit":   fetch.After,
		})
		return
	}
	appendEvent(dir, "base.fetched", map[string]any{
		"base_ref": fetch.BaseRef,
		"from":     fetch.Before,
		"to":       fetch.After,
	})
}

// ensureCodebaseState faz o backfill best-effort dos campos de codebase em runs
// antigas. Runs com provider e base já persistidos não são re-resolvidas.
//
// Erros genéricos de resolução continuam best-effort; o erro tipado de
// delivery.external_review incompatível com o provider não é rebaixado a
// warning e é devolvido ao chamador.
func (p *Pipeline) ensureCodebaseState(ctx context.Context, run *RunState, dir string) error {
	if run == nil {
		return nil
	}
	if strings.TrimSpace(run.CodebaseProvider) != "" && strings.TrimSpace(run.BaseBranch) != "" {
		return codebase.ValidateExternalReviewMode(p.Cfg, run.CodebaseProvider)
	}
	resolved, err := codebase.Resolve(ctx, p.Cfg, &run.Task, run.Repo)
	if err != nil {
		var externalReview *codebase.ExternalReviewError
		if errors.As(err, &externalReview) {
			return err
		}
		p.Log.Warn("codebase: falha ao resolver no resume", "repo", run.Repo, "error", err)
		appendEvent(dir, "codebase.resolve_failed", map[string]any{"repo": run.Repo, "error": err.Error()})
		return codebase.ValidateExternalReviewMode(p.Cfg, run.CodebaseProvider)
	}
	if strings.TrimSpace(run.Repo) == "" {
		run.Repo = resolved.Path
	}
	if strings.TrimSpace(run.BaseBranch) == "" {
		run.BaseBranch = resolved.Branch
	}
	if strings.TrimSpace(run.CodebaseRemote) == "" {
		run.CodebaseRemote = resolved.Remote
	}
	if strings.TrimSpace(run.CodebaseProvider) == "" {
		run.CodebaseProvider = resolved.Provider
	}
	fresh := newCodebaseWarnings(run.CodebaseWarnings, resolved.Warnings)
	if len(fresh) > 0 {
		run.CodebaseWarnings = append(run.CodebaseWarnings, fresh...)
	}
	if err := saveRun(run, dir); err != nil {
		p.Log.Warn("falha ao salvar run.json após resolver codebase", "error", err)
		return codebase.ValidateExternalReviewMode(p.Cfg, run.CodebaseProvider)
	}
	p.emitCodebaseWarnings(dir, fresh)
	return codebase.ValidateExternalReviewMode(p.Cfg, run.CodebaseProvider)
}
