package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

type SyncBranchStrategy string

const (
	SyncBranchMerge  SyncBranchStrategy = "merge"
	SyncBranchRebase SyncBranchStrategy = "rebase"
)

type SyncBranchOptions struct {
	Strategy         SyncBranchStrategy
	Force            bool
	BudgetUSD        float64
	StackPropagation bool
}

type SyncBranchResult struct {
	RunID         string
	Result        string
	Strategy      string
	Force         bool
	OldHead       string
	NewHead       string
	BaseRef       string
	BaseCommit    string
	Commits       []string
	ConflictFiles []string
	Pushed        bool
	AlreadyMerged bool
	Error         string
}

func NormalizeSyncBranchStrategy(value string) (SyncBranchStrategy, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", string(SyncBranchMerge):
		return SyncBranchMerge, nil
	case string(SyncBranchRebase):
		return SyncBranchRebase, nil
	default:
		return "", errors.New("strategy inválido (use merge ou rebase)")
	}
}

func ValidateSyncBranchOptions(strategy SyncBranchStrategy, force bool) error {
	switch strategy {
	case SyncBranchRebase:
		if !force {
			return errors.New("rebase exige force=true")
		}
	case SyncBranchMerge, "":
		if force {
			return errors.New("force só é válido com strategy=rebase")
		}
	default:
		return errors.New("strategy inválido (use merge ou rebase)")
	}
	return nil
}

func (p *Pipeline) SyncBranch(ctx context.Context, runID string, opts SyncBranchOptions) (*SyncBranchResult, error) {
	result := &SyncBranchResult{RunID: runID, Force: opts.Force}
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		return result, err
	}
	strategy, err := NormalizeSyncBranchStrategy(string(opts.Strategy))
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		return result, err
	}
	opts.Strategy = strategy
	result.Strategy = string(strategy)
	if err := ValidateSyncBranchOptions(strategy, opts.Force); err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		return result, err
	}
	if opts.StackPropagation {
		if strategy != SyncBranchMerge {
			err := errors.New("sync de pilha exige strategy=merge")
			result.Result = "failed"
			result.Error = err.Error()
			return result, err
		}
		if opts.Force {
			err := errors.New("sync de pilha não aceita force")
			result.Result = "failed"
			result.Error = err.Error()
			return result, err
		}
	}

	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "aiw.sync_branch"})
	defer trace.End(map[string]any{"run_id": run.ID, "result": result.Result}, nil)

	merged, mergedErr := p.branchAlreadyMerged(ctx, run)
	if mergedErr != nil {
		result.Result = "failed"
		result.Error = mergedErr.Error()
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": result.BaseRef, "error": result.Error, "stage": "already_merged"})
		return result, mergedErr
	}
	if merged {
		return p.syncBranchAlreadyMerged(ctx, run, result, strategy)
	}

	if run.Status != "paused" {
		err := fmt.Errorf("run %s está %s; sync_branch exige run pausada", run.ID, run.Status)
		result.Result = "failed"
		result.Error = err.Error()
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": result.BaseRef, "error": result.Error, "stage": "status"})
		return result, err
	}

	if strings.TrimSpace(run.Worktree) == "" {
		err := fmt.Errorf("run %s sem worktree; sync_branch exige worktree válida", run.ID)
		result.Result = "failed"
		result.Error = err.Error()
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": result.BaseRef, "error": result.Error, "stage": "worktree"})
		return result, err
	}
	if info, statErr := os.Stat(run.Worktree); statErr != nil || !info.IsDir() {
		err := fmt.Errorf("worktree %s inexistente; sync_branch exige worktree válida", run.Worktree)
		result.Result = "failed"
		result.Error = err.Error()
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": result.BaseRef, "error": result.Error, "stage": "worktree"})
		return result, err
	}

	unlock, err := worktree.LockRepo(ctx, run.Repo)
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": result.BaseRef, "error": result.Error, "stage": "lock"})
		return result, err
	}
	defer unlock()

	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	changed, err := wt.Changed(ctx)
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": result.BaseRef, "error": result.Error, "stage": "worktree"})
		return result, err
	}
	if changed {
		err := fmt.Errorf("worktree %s com alterações não commitadas; sync_branch exige worktree limpa", run.Worktree)
		result.Result = "failed"
		result.Error = err.Error()
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": result.BaseRef, "error": result.Error, "stage": "worktree"})
		return result, err
	}

	oldHead, err := wt.Head(ctx)
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": result.BaseRef, "error": result.Error, "stage": "head"})
		return result, err
	}
	result.OldHead = oldHead
	baseRef := baseBranch(ctx, run)
	result.BaseRef = baseRef
	headSource := ""
	if run.CIFix != nil {
		headSource = run.CIFix.LastHeadSource
	}
	previousDelivery := snapshotDeliveryState(run)
	manageDelivery := run.Delivery != nil && run.Delivery.Kind != "local" && !IsPreImplementationStage(run.Stage)
	if manageDelivery {
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:         DeliveryStatusSyncing,
			Reason:         "sincronizando base e testando",
			WorktreeInUse:  true,
			WorktreeReason: "sincronizando base e testando",
		})
	}
	restorePrevious := func(reason string) {
		if !manageDelivery {
			return
		}
		if previousDelivery != nil && strings.TrimSpace(previousDelivery.Status) != "" {
			p.restoreDeliverySnapshot(run, previousDelivery, reason)
		}
	}
	appendEvent(p.runDir(run), "branch.sync.start", map[string]any{
		"old_head":    oldHead,
		"base_ref":    baseRef,
		"strategy":    string(strategy),
		"force":       opts.Force,
		"head_source": headSource,
	})

	if remote := remoteEfetivo(run); remote != "" {
		if err := wt.Fetch(ctx, remote, baseRef); err != nil {
			result.Result = "failed"
			result.Error = err.Error()
			restorePrevious("falha no fetch da base: " + truncateReason(err.Error(), 80))
			appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": baseRef, "error": result.Error, "stage": "fetch"})
			return result, err
		}
	}
	baseCommit, err := wt.RevParse(ctx, remoteRef(run, baseRef))
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		restorePrevious("falha ao resolver base: " + truncateReason(err.Error(), 80))
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": baseRef, "error": result.Error, "stage": "rev-parse"})
		return result, err
	}
	result.BaseCommit = baseCommit

	current, err := wt.Contains(ctx, baseCommit)
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		restorePrevious("falha ao verificar base: " + truncateReason(err.Error(), 80))
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": baseRef, "error": result.Error, "stage": "contains"})
		return result, err
	}
	if current {
		if stackSyncMode(run, opts) {
			p.completeStackAlreadyCurrentWithDelivery(run, oldHead, baseCommit, baseRef, string(strategy), previousDelivery, manageDelivery)
			result.Result = "already_current"
			result.NewHead = oldHead
			return result, nil
		}
		now := time.Now().UTC()
		run.BranchSync = &BranchSyncState{
			Status:    "already_current",
			Strategy:  string(strategy),
			BaseRef:   baseRef,
			FromHead:  oldHead,
			ToHead:    oldHead,
			ToCommit:  baseCommit,
			UpdatedAt: now,
		}
		if manageDelivery {
			restorePrevious("")
		}
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "branch.sync.noop", map[string]any{"old_head": oldHead, "base_ref": baseRef, "base_commit": baseCommit})
		result.Result = "already_current"
		result.NewHead = oldHead
		return result, nil
	}

	if strategy == SyncBranchRebase {
		return p.syncBranchRebase(ctx, run, wt, result, oldHead, baseCommit, baseRef, opts, trace, previousDelivery, manageDelivery)
	}
	return p.syncBranchMerge(ctx, run, wt, result, oldHead, baseCommit, baseRef, opts, trace, previousDelivery, manageDelivery)
}

func (p *Pipeline) syncBranchAlreadyMerged(ctx context.Context, run *RunState, result *SyncBranchResult, strategy SyncBranchStrategy) (*SyncBranchResult, error) {
	now := time.Now().UTC()
	run.BranchSync = &BranchSyncState{Status: "already_merged", Strategy: string(strategy), UpdatedAt: now}
	p.save(run, p.runDir(run))
	deliveryStatus := ""
	if run.Delivery != nil {
		deliveryStatus = run.Delivery.Status
	}
	appendEvent(p.runDir(run), "branch.sync.already_merged", map[string]any{
		"run_id":          run.ID,
		"pr_merged":       run.PRMerged,
		"delivery_status": deliveryStatus,
	})
	if strings.TrimSpace(run.Worktree) != "" {
		if info, err := os.Stat(run.Worktree); err == nil && info.IsDir() {
			wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
			if head, err := wt.Head(ctx); err == nil {
				result.OldHead = head
				result.NewHead = head
			}
		}
	}
	result.Result = "already_merged"
	result.AlreadyMerged = true
	return result, nil
}

func stackSyncMode(run *RunState, opts SyncBranchOptions) bool {
	if opts.StackPropagation {
		return true
	}
	if run == nil {
		return false
	}
	return run.StackParent != nil ||
		strings.TrimSpace(run.StackRetargetBase) != "" ||
		run.StackSyncPending
}

func stackParentIDs(run *RunState) (string, string) {
	if run == nil || run.StackParent == nil {
		return "", ""
	}
	return run.StackParent.TaskID, run.StackParent.RunID
}

func (p *Pipeline) persistSyncConflict(run *RunState, result *SyncBranchResult, baseRef, baseCommit string, conflicts []string, err error, stack bool) {
	if stack {
		p.persistStackSyncConflict(run, result, baseRef, baseCommit, conflicts, err)
		return
	}
	p.persistBranchSyncConflict(run, result, baseRef, conflicts, err)
}

func (p *Pipeline) persistStackSyncConflict(run *RunState, result *SyncBranchResult, baseRef, baseCommit string, conflicts []string, err error) {
	now := time.Now().UTC()
	attempts := 1
	if run.BaseSync != nil {
		attempts = run.BaseSync.Attempts + 1
	}
	run.BranchSync = &BranchSyncState{
		Status:        "conflict",
		Strategy:      result.Strategy,
		BaseRef:       baseRef,
		FromHead:      result.OldHead,
		ToHead:        result.OldHead,
		FromCommit:    run.BaseCommit,
		ToCommit:      baseCommit,
		ConflictFiles: append([]string(nil), conflicts...),
		LastError:     err.Error(),
		UpdatedAt:     now,
	}
	run.BaseSync = &BaseSyncState{
		Status:        "conflict",
		BaseRef:       baseRef,
		FromCommit:    run.BaseCommit,
		ToCommit:      baseCommit,
		Attempts:      attempts,
		ConflictFiles: append([]string(nil), conflicts...),
		LastError:     err.Error(),
		UpdatedAt:     now,
	}
	run.Status = "needs_input"
	run.Error = fmt.Sprintf("conflito ao sincronizar base empilhada %s: %v", baseRef, err)
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "branch.sync.conflict", map[string]any{
		"base_ref":       baseRef,
		"conflict_files": conflicts,
		"strategy":       result.Strategy,
		"error":          err.Error(),
	})
	appendEvent(p.runDir(run), "base.conflict", map[string]any{
		"base":  baseRef,
		"error": err.Error(),
		"files": conflicts,
	})
	p.mirror(run)
}

func (p *Pipeline) syncBranchMerge(ctx context.Context, run *RunState, wt *worktree.Worktree, result *SyncBranchResult, oldHead, baseCommit, baseRef string, opts SyncBranchOptions, trace telemetry.Trace, previous *DeliveryState, manageDelivery bool) (*SyncBranchResult, error) {
	stackSync := stackSyncMode(run, opts)
	restorePrevious := func(reason string) {
		if !manageDelivery {
			return
		}
		if previous != nil && strings.TrimSpace(previous.Status) != "" {
			p.restoreDeliverySnapshot(run, previous, reason)
		}
	}
	needsDecision := func(reason string) {
		if !manageDelivery {
			return
		}
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:          DeliveryStatusNeedsDecision,
			Reason:          truncateReason(reason, 120),
			DecisionBlocker: DecisionBlockerSync,
		})
	}
	mergeRef := remoteRef(run, baseRef)
	conflicts, err := wt.Merge(ctx, mergeRef)
	if err != nil && len(conflicts) == 0 {
		result.Result = "failed"
		result.Error = err.Error()
		_ = wt.ResetHard(ctx, oldHead)
		p.persistBranchSyncFailure(run, result, "merge", err)
		restorePrevious("falha no merge da base: " + truncateReason(err.Error(), 80))
		return result, err
	}
	if len(conflicts) > 0 {
		result.ConflictFiles = append([]string(nil), conflicts...)
		for _, file := range conflicts {
			if protectedConflictPath(file) {
				_ = wt.AbortMergeAndReset(ctx, oldHead)
				err := fmt.Errorf("conflito em arquivo de requisitos/spec/plano; decisão humana necessária: %s", file)
				result.Result = "conflict"
				result.Error = err.Error()
				p.persistSyncConflict(run, result, baseRef, baseCommit, conflicts, err, stackSync)
				needsDecision("conflito em arquivo protegido: " + file)
				return result, err
			}
		}
		if p.resolveConflictsEnabled() {
			if manageDelivery {
				p.transitionDeliveryState(run, DeliveryTransition{
					Status:         DeliveryStatusResolvingConflict,
					Reason:         "resolvendo conflito com a base",
					WorktreeInUse:  true,
					WorktreeReason: "resolvendo conflito com a base",
				})
			}
			state := &ConflictState{Attempts: 1, BaseRef: baseRef, BaseCommit: baseCommit, Files: append([]string(nil), conflicts...)}
			onFail := func(failErr error) (bool, error) {
				_ = wt.AbortMergeAndReset(ctx, oldHead)
				result.Result = "conflict"
				result.Error = failErr.Error()
				p.persistSyncConflict(run, result, baseRef, baseCommit, conflicts, failErr, stackSync)
				needsDecision("conflito com a base sem solução automática")
				return true, failErr
			}
			handled, resolveErr := p.resolveConflictWithEngine(ctx, run, trace, wt, baseRef, oldHead, conflicts, state, opts.BudgetUSD, onFail)
			if errors.Is(resolveErr, ErrPauseRequested) {
				result.Result = "failed"
				result.Error = resolveErr.Error()
				restorePrevious("pausa durante resolução de conflito")
				appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": baseRef, "error": result.Error, "stage": "pause"})
			}
			if resolveErr != nil {
				return result, resolveErr
			}
			if !handled {
				_ = wt.AbortMergeAndReset(ctx, oldHead)
				err := errors.New("conflito de integração não resolvido")
				result.Result = "conflict"
				result.Error = err.Error()
				p.persistSyncConflict(run, result, baseRef, baseCommit, conflicts, err, stackSync)
				needsDecision("conflito com a base sem solução automática")
				return result, err
			}
			if manageDelivery {
				p.transitionDeliveryState(run, DeliveryTransition{
					Status:         DeliveryStatusSyncing,
					Reason:         "sincronizando base e testando",
					WorktreeInUse:  true,
					WorktreeReason: "sincronizando base e testando",
				})
			}
		} else {
			_ = wt.AbortMergeAndReset(ctx, oldHead)
			err := errors.New("conflito de merge; resolução automática desabilitada")
			result.Result = "conflict"
			result.Error = err.Error()
			p.persistSyncConflict(run, result, baseRef, baseCommit, conflicts, err, stackSync)
			needsDecision("conflito com a base sem solução automática")
			return result, err
		}
	}

	newHead, err := wt.Head(ctx)
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		p.persistBranchSyncFailure(run, result, "head", err)
		restorePrevious("falha ao obter head após sync: " + truncateReason(err.Error(), 80))
		return result, err
	}
	if newHead != oldHead {
		ok, log, testErr := p.runTests(ctx, run, trace)
		if testErr != nil {
			_ = wt.ResetHard(ctx, oldHead)
			result.Result = "failed"
			result.Error = testErr.Error()
			p.persistBranchSyncFailure(run, result, "tests", testErr)
			restorePrevious("falha ao rodar testes após sync: " + truncateReason(testErr.Error(), 80))
			return result, testErr
		}
		if !ok {
			_ = wt.ResetHard(ctx, oldHead)
			err := fmt.Errorf("testes falharam após sincronizar a branch\n%s", truncateForPrompt(log, 20000))
			result.Result = "failed"
			result.Error = err.Error()
			p.persistBranchSyncFailure(run, result, "tests", err)
			needsDecision("testes falharam após sincronizar a base")
			return result, err
		}
	}

	if remoteEfetivo(run) != "" {
		if err := p.checkPushPins(ctx, run, wt, baseRef); err != nil {
			_ = wt.ResetHard(ctx, oldHead)
			result.Result = "failed"
			result.Error = err.Error()
			p.persistBranchSyncFailure(run, result, "push", err)
			restorePrevious("falha nas regras de push do sync: " + truncateReason(err.Error(), 80))
			return result, err
		}
		if err := wt.Push(ctx); err != nil {
			_ = wt.ResetHard(ctx, oldHead)
			result.Result = "failed"
			result.Error = err.Error()
			p.persistBranchSyncFailure(run, result, "push", err)
			restorePrevious("falha no push do sync: " + truncateReason(err.Error(), 80))
			return result, err
		}
	}
	return p.finalizeBranchSync(ctx, run, wt, result, oldHead, baseCommit, baseRef, opts)
}

func (p *Pipeline) syncBranchRebase(ctx context.Context, run *RunState, wt *worktree.Worktree, result *SyncBranchResult, oldHead, baseCommit, baseRef string, opts SyncBranchOptions, trace telemetry.Trace, previous *DeliveryState, manageDelivery bool) (*SyncBranchResult, error) {
	restorePrevious := func(reason string) {
		if !manageDelivery {
			return
		}
		if previous != nil && strings.TrimSpace(previous.Status) != "" {
			p.restoreDeliverySnapshot(run, previous, reason)
		}
	}
	needsDecision := func(reason string) {
		if !manageDelivery {
			return
		}
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:          DeliveryStatusNeedsDecision,
			Reason:          truncateReason(reason, 120),
			DecisionBlocker: DecisionBlockerSync,
		})
	}
	conflicts, err := wt.Rebase(ctx, remoteRef(run, baseRef))
	if err != nil && len(conflicts) == 0 {
		result.Result = "failed"
		result.Error = err.Error()
		_ = wt.ResetHard(ctx, oldHead)
		p.persistBranchSyncFailure(run, result, "rebase", err)
		restorePrevious("falha no rebase do sync: " + truncateReason(err.Error(), 80))
		return result, err
	}
	if len(conflicts) > 0 {
		_ = wt.AbortRebase(ctx)
		_ = wt.ResetHard(ctx, oldHead)
		err := errors.New("conflito de rebase; rebase não usa resolução automática")
		result.Result = "conflict"
		result.Error = err.Error()
		result.ConflictFiles = append([]string(nil), conflicts...)
		p.persistBranchSyncConflict(run, result, baseRef, conflicts, err)
		needsDecision("conflito de rebase sem solução automática")
		return result, err
	}

	newHead, err := wt.Head(ctx)
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		p.persistBranchSyncFailure(run, result, "head", err)
		restorePrevious("falha ao obter head após rebase: " + truncateReason(err.Error(), 80))
		return result, err
	}
	if newHead != oldHead {
		ok, log, testErr := p.runTests(ctx, run, trace)
		if testErr != nil {
			_ = wt.ResetHard(ctx, oldHead)
			result.Result = "failed"
			result.Error = testErr.Error()
			p.persistBranchSyncFailure(run, result, "tests", testErr)
			restorePrevious("falha ao rodar testes após rebase: " + truncateReason(testErr.Error(), 80))
			return result, testErr
		}
		if !ok {
			_ = wt.ResetHard(ctx, oldHead)
			err := fmt.Errorf("testes falharam após sincronizar a branch\n%s", truncateForPrompt(log, 20000))
			result.Result = "failed"
			result.Error = err.Error()
			p.persistBranchSyncFailure(run, result, "tests", err)
			needsDecision("testes falharam após sincronizar a base")
			return result, err
		}
	}

	if remoteEfetivo(run) != "" {
		if err := p.checkPushPins(ctx, run, wt, baseRef); err != nil {
			_ = wt.ResetHard(ctx, oldHead)
			result.Result = "failed"
			result.Error = err.Error()
			p.persistBranchSyncFailure(run, result, "push", err)
			restorePrevious("falha nas regras de push do rebase: " + truncateReason(err.Error(), 80))
			return result, err
		}
		if err := wt.PushForceWithLease(ctx); err != nil {
			_ = wt.ResetHard(ctx, oldHead)
			result.Result = "failed"
			result.Error = err.Error()
			p.persistBranchSyncFailure(run, result, "push", err)
			restorePrevious("falha no push do rebase: " + truncateReason(err.Error(), 80))
			return result, err
		}
	}
	return p.finalizeBranchSync(ctx, run, wt, result, oldHead, baseCommit, baseRef, opts)
}

func (p *Pipeline) finalizeBranchSync(ctx context.Context, run *RunState, wt *worktree.Worktree, result *SyncBranchResult, oldHead, baseCommit, baseRef string, opts SyncBranchOptions) (*SyncBranchResult, error) {
	stackSync := stackSyncMode(run, opts)
	parentTask, parentRun := stackParentIDs(run)
	newHead, err := wt.Head(ctx)
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		return result, err
	}
	commits, _ := wt.LogOneline(ctx, oldHead, newHead, 50)
	now := time.Now().UTC()

	result.NewHead = newHead
	result.Pushed = remoteEfetivo(run) != ""
	result.Commits = commits

	run.BaseCommit = baseCommit
	wt.BaseCommit = baseCommit

	if run.CIFix == nil {
		run.CIFix = &CIFixState{}
	}
	run.CIFix.LastHead = newHead
	run.CIFix.LastHeadSource = "branch_sync"
	run.CIFix.LastError = ""
	run.CIFix.BlockersPath = ""
	run.CIFix.UpdatedAt = now

	removeFileIfExists(p.workArtifact(run, "ci-blockers.md"))
	removeFileIfExists(filepath.Join(p.runDir(run), "ci-blockers.md"))

	run.BranchSync = &BranchSyncState{
		Status:     "synced",
		Strategy:   string(opts.Strategy),
		BaseRef:    baseRef,
		FromHead:   oldHead,
		ToHead:     newHead,
		FromCommit: baseCommit,
		ToCommit:   baseCommit,
		UpdatedAt:  now,
	}
	if stackSync {
		run.StackSyncPending = false
		p.updateDeliveryAfterStackSync(run)
	} else {
		p.updateDeliveryAfterSync(run)
	}
	p.save(run, p.runDir(run))
	p.mirror(run)

	appendEvent(p.runDir(run), "branch.synced", map[string]any{
		"old_head":         oldHead,
		"new_head":         newHead,
		"base_ref":         baseRef,
		"base_commit":      baseCommit,
		"commits":          commits,
		"strategy":         string(opts.Strategy),
		"force":            opts.Force,
		"ready_for_resume": true,
	})
	if stackSync {
		appendEvent(p.runDir(run), "stack.synced", map[string]any{
			"old_head":        oldHead,
			"new_head":        newHead,
			"base_ref":        baseRef,
			"base_commit":     baseCommit,
			"commits":         commits,
			"parent_task_id":  parentTask,
			"parent_run_id":   parentRun,
			"already_current": false,
			"run_id":          run.ID,
		})
	}
	result.Result = "synced"
	return result, nil
}

func (p *Pipeline) persistBranchSyncConflict(run *RunState, result *SyncBranchResult, baseRef string, conflicts []string, err error) {
	now := time.Now().UTC()
	run.BranchSync = &BranchSyncState{
		Status:        "conflict",
		Strategy:      result.Strategy,
		BaseRef:       baseRef,
		FromHead:      result.OldHead,
		ToHead:        result.OldHead,
		FromCommit:    result.BaseCommit,
		ToCommit:      result.BaseCommit,
		ConflictFiles: append([]string(nil), conflicts...),
		LastError:     err.Error(),
		UpdatedAt:     now,
	}
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "branch.sync.conflict", map[string]any{"base_ref": baseRef, "conflict_files": conflicts, "strategy": result.Strategy})
}

func (p *Pipeline) persistBranchSyncFailure(run *RunState, result *SyncBranchResult, stage string, err error) {
	now := time.Now().UTC()
	run.BranchSync = &BranchSyncState{
		Status:     "failed",
		Strategy:   result.Strategy,
		BaseRef:    result.BaseRef,
		FromHead:   result.OldHead,
		ToHead:     result.OldHead,
		FromCommit: result.BaseCommit,
		ToCommit:   result.BaseCommit,
		LastError:  err.Error(),
		UpdatedAt:  now,
	}
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": result.BaseRef, "error": err.Error(), "stage": stage})
}

func (p *Pipeline) branchAlreadyMerged(ctx context.Context, run *RunState) (bool, error) {
	if run.PRMerged {
		return true, nil
	}
	if run.Delivery != nil && run.Delivery.Status == "merged" {
		return true, nil
	}
	if strings.TrimSpace(run.PRURL) != "" && p.deliveryModeOf(run) == DeliveryModePR {
		status, err := p.readPRStatus(ctx, run.PRURL)
		if err != nil {
			return false, err
		}
		if status.State == "MERGED" {
			return true, nil
		}
	}
	return false, nil
}

func (p *Pipeline) updateDeliveryAfterSync(run *RunState) {
	if IsPreImplementationStage(run.Stage) {
		return
	}
	mode := p.deliveryModeOf(run)
	if mode == DeliveryModeNone {
		return
	}
	if run.Delivery != nil {
		if run.Delivery.Kind == "local" {
			run.Delivery.Status = "manual_review"
			run.Delivery.ReviewMain = ""
			run.Delivery.ReviewDiffHash = ""
			return
		}
		if mode == DeliveryModePR {
			run.Delivery.Provider = "github"
			p.transitionDeliveryState(run, DeliveryTransition{
				Status: DeliveryStatusWaitingCI,
				Reason: "base sincronizada; aguardando CI",
			})
		}
		return
	}
	if strings.TrimSpace(run.PRURL) != "" && mode == DeliveryModePR {
		p.transitionDeliveryState(run, DeliveryTransition{
			Status: DeliveryStatusWaitingCI,
			Reason: "base sincronizada; aguardando CI",
		})
		return
	}
	if mode == DeliveryModeLocal {
		run.Delivery = &DeliveryState{
			Provider: codebaseProvider(run),
			Kind:     "local",
			Branch:   run.Branch,
			Status:   "manual_review",
		}
	}
}

func removeFileIfExists(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		// melhor esforço: a limpeza de bloqueios não deve invalidar o sync.
		_ = err
	}
}
