package pipeline

import (
	"context"
	"errors"
	"fmt"

	"github.com/donwellus/aiw/internal/worktree"
)

// persistRun grava run.json usando o seam de teste saveRunFn quando presente.
func (p *Pipeline) persistRun(run *RunState, dir string) error {
	if p.saveRunFn != nil {
		return p.saveRunFn(run, dir)
	}
	return saveRun(run, dir)
}

// renameWorktreeBranch usa o seam de teste renameBranchFn quando presente.
func (p *Pipeline) renameWorktreeBranch(ctx context.Context, wt *worktree.Worktree, branch string) error {
	if p.renameBranchFn != nil {
		return p.renameBranchFn(ctx, wt, branch)
	}
	return wt.RenameBranch(ctx, branch)
}

// maybeRenameRunBranch renomeia a branch local antes do primeiro push quando o
// título gerado tem um tipo diferente do prefixo atual. Em qualquer condição
// insegura a branch é preservada, um evento é emitido e a entrega continua.
func (p *Pipeline) maybeRenameRunBranch(ctx context.Context, run *RunState, wt *worktree.Worktree, desired string) error {
	if run == nil || wt == nil || desired == "" || desired == run.Branch {
		return nil
	}
	skip := func(reason string, err error) {
		meta := map[string]any{
			"from":   run.Branch,
			"to":     desired,
			"reason": reason,
		}
		if err != nil {
			meta["error"] = err.Error()
		}
		appendEvent(p.runDir(run), "delivery.branch_rename_skipped", meta)
	}

	if p.prExists(run) {
		skip("pr_exists", nil)
		return nil
	}
	if !worktree.IsRunBranchForID(run.Branch, run.ID) {
		skip("not_run_branch", nil)
		return nil
	}
	head, err := wt.HeadBranch(ctx)
	if errors.Is(err, worktree.ErrDetachedHead) {
		skip("detached_head", nil)
		return nil
	}
	if err != nil {
		skip("rename_error", err)
		return nil
	}
	if head != run.Branch {
		skip("not_run_branch", nil)
		return nil
	}
	remote := worktree.NormalizeRemote(wt.Remote)
	if remote == "" {
		skip("remote_error", errors.New("remote não configurado"))
		return nil
	}
	published, err := wt.RemoteHead(ctx, remote, run.Branch)
	if err != nil {
		skip("remote_error", err)
		return nil
	}
	if published != "" {
		skip("branch_published", nil)
		return nil
	}
	existsLocal, err := worktree.BranchExists(ctx, wt.Repo, desired)
	if err != nil {
		skip("rename_error", err)
		return nil
	}
	if existsLocal {
		skip("target_exists", nil)
		return nil
	}
	existsRemote, err := wt.RemoteHead(ctx, remote, desired)
	if err != nil {
		skip("remote_error", err)
		return nil
	}
	if existsRemote != "" {
		skip("target_exists", nil)
		return nil
	}

	oldBranch := run.Branch
	oldDeliveryBranch := ""
	if run.Delivery != nil {
		oldDeliveryBranch = run.Delivery.Branch
	}
	if err := p.renameWorktreeBranch(ctx, wt, desired); err != nil {
		skip("rename_error", err)
		return nil
	}
	wt.Branch = desired
	run.Branch = desired
	if run.Delivery != nil {
		run.Delivery.Branch = desired
	}

	if err := p.persistRun(run, p.runDir(run)); err != nil {
		if rollbackErr := p.renameWorktreeBranch(ctx, wt, oldBranch); rollbackErr == nil {
			wt.Branch = oldBranch
			run.Branch = oldBranch
			if run.Delivery != nil {
				run.Delivery.Branch = oldDeliveryBranch
			}
			_ = p.persistRun(run, p.runDir(run))
			meta := map[string]any{
				"from":   oldBranch,
				"to":     desired,
				"reason": "rename_error",
				"phase":  "persist",
				"error":  err.Error(),
			}
			appendEvent(p.runDir(run), "delivery.branch_rename_skipped", meta)
			return nil
		}
		// Rollback falhou: manter a branch nova e tentar persistir de novo.
		if retryErr := p.persistRun(run, p.runDir(run)); retryErr == nil {
			appendEvent(p.runDir(run), "delivery.branch_renamed", map[string]any{
				"from":          oldBranch,
				"to":            desired,
				"reason":        "pr_meta",
				"persist_retry": true,
			})
			return nil
		}
		return fmt.Errorf(
			"estado inconsistente: branch renomeada para %s, mas run.json não pôde ser persistido (%v); abortando antes de commit/push",
			desired, err,
		)
	}

	appendEvent(p.runDir(run), "delivery.branch_renamed", map[string]any{
		"from":   oldBranch,
		"to":     desired,
		"reason": "pr_meta",
	})
	return nil
}
