package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/netcheck"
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
	Automatic        bool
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
	Stage         string
	FailureKind   string
	Action        string
}

type preservedResolution struct {
	Commit   string
	FromHead string
	ToCommit string
	Strategy string
	BaseRef  string
}

type syncFailure struct {
	Stage           string
	Kind            string
	BaseRef         string
	FromHead        string
	ToCommit        string
	Err             error
	Resolution      *preservedResolution
	PreservationErr error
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

	ctx, envErr := p.prepareExecutionEnv(ctx, run)
	if envErr != nil {
		p.pauseRunForEnvFile(run, envErr)
		result.Result = "failed"
		result.Error = envErr.Error()
		return result, envErr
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
	preBaseTarget := localBaseTarget(ctx, wt, run, baseRef)
	if opts.Automatic && p.automaticSyncSkipped(run, oldHead, preBaseTarget, result) {
		return result, nil
	}
	if manageDelivery {
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:         DeliveryStatusSyncing,
			Reason:         "sincronizando base e testando",
			WorktreeInUse:  true,
			WorktreeReason: "sincronizando base e testando",
		})
	}

	if remote := remoteEfetivo(run); remote != "" {
		if err := wt.Fetch(ctx, remote, baseRef); err != nil {
			p.prepareBranchSyncAttempt(ctx, run, wt.Path, oldHead, preBaseTarget, baseRef, opts.Automatic)
			kind, failureErr := classifySyncFailure("fetch", err)
			result.Result = "failed"
			result.Error = failureErr.Error()
			result.BaseCommit = preBaseTarget
			result.FailureKind = kind
			p.persistBranchSyncFailure(run, result, syncFailure{
				Stage: "fetch", Kind: kind, BaseRef: baseRef, FromHead: oldHead, ToCommit: preBaseTarget, Err: failureErr,
			})
			p.restoreSyncPreviousDelivery(run, previousDelivery, manageDelivery, "falha no fetch da base: "+truncateReason(failureErr.Error(), 80))
			return result, failureErr
		}
	}
	baseCommit, err := wt.RevParse(ctx, remoteRef(run, baseRef))
	if err != nil {
		p.prepareBranchSyncAttempt(ctx, run, wt.Path, oldHead, preBaseTarget, baseRef, opts.Automatic)
		kind, failureErr := classifySyncFailure("rev-parse", err)
		result.Result = "failed"
		result.Error = failureErr.Error()
		result.BaseCommit = preBaseTarget
		result.FailureKind = kind
		p.persistBranchSyncFailure(run, result, syncFailure{
			Stage: "rev-parse", Kind: kind, BaseRef: baseRef, FromHead: oldHead, ToCommit: preBaseTarget, Err: failureErr,
		})
		p.restoreSyncPreviousDelivery(run, previousDelivery, manageDelivery, "falha ao resolver base: "+truncateReason(failureErr.Error(), 80))
		return result, failureErr
	}
	result.BaseCommit = baseCommit
	if opts.Automatic && preBaseTarget != baseCommit && p.automaticSyncSkipped(run, oldHead, baseCommit, result) {
		p.restoreSyncPreviousDelivery(run, previousDelivery, manageDelivery, "")
		return result, nil
	}
	p.prepareBranchSyncAttempt(ctx, run, wt.Path, oldHead, baseCommit, baseRef, opts.Automatic)
	appendEvent(p.runDir(run), "branch.sync.start", map[string]any{
		"old_head":    oldHead,
		"base_ref":    baseRef,
		"strategy":    string(strategy),
		"force":       opts.Force,
		"head_source": headSource,
	})

	current, err := wt.Contains(ctx, baseCommit)
	if err != nil {
		kind, failureErr := classifySyncFailure("contains", err)
		result.Result = "failed"
		result.Error = failureErr.Error()
		result.FailureKind = kind
		p.persistBranchSyncFailure(run, result, syncFailure{
			Stage: "contains", Kind: kind, BaseRef: baseRef, FromHead: oldHead, ToCommit: baseCommit, Err: failureErr,
		})
		p.restoreSyncPreviousDelivery(run, previousDelivery, manageDelivery, "falha ao verificar base: "+truncateReason(failureErr.Error(), 80))
		return result, failureErr
	}
	if current {
		if stackSyncMode(run, opts) {
			p.completeStackAlreadyCurrentWithDelivery(ctx, run, oldHead, baseCommit, baseRef, string(strategy), previousDelivery, manageDelivery)
			result.Result = "already_current"
			result.NewHead = oldHead
			return result, nil
		}
		p.clearResolutionRef(ctx, run, wt.Path)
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
		run.Error = ""
		p.restoreSyncPreviousDelivery(run, previousDelivery, manageDelivery, "")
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

// restoreSyncPreviousDelivery restaura o estado de delivery anterior ao sync
// quando o delivery é gerenciado pelo ciclo de review de PR.
func (p *Pipeline) restoreSyncPreviousDelivery(run *RunState, previous *DeliveryState, manageDelivery bool, reason string) {
	if !manageDelivery || run == nil {
		return
	}
	if previous != nil && strings.TrimSpace(previous.Status) != "" {
		p.restoreDeliverySnapshot(run, previous, reason)
	}
}

// syncNeedsDecision transita o delivery para needs_decision por bloqueio de sync.
func (p *Pipeline) syncNeedsDecision(run *RunState, manageDelivery bool, reason string) {
	if !manageDelivery || run == nil {
		return
	}
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:          DeliveryStatusNeedsDecision,
		Reason:          truncateReason(reason, 120),
		DecisionBlocker: DecisionBlockerSync,
	})
}

// syncValidationNeedsDecision classifica falhas de validação local (testes ou
// lint) após sincronizar a branch como bloqueio que exige decisão humana.
func syncValidationNeedsDecision(stage branchSyncStage, err error) (string, bool) {
	if stage != branchSyncStageTests || err == nil {
		return "", false
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "testes falharam após sincronizar a branch"):
		return "testes falharam após sincronizar a base", true
	case strings.Contains(msg, "lint local falhou após sincronizar a branch"):
		return "lint local falhou após sincronizar a base", true
	default:
		return "", false
	}
}

func syncConflictNeedsDecisionReason(err error) string {
	message := ""
	if err != nil {
		message = err.Error()
	}
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "protegido") || strings.Contains(lower, "requisitos/spec/plano"):
		return "conflito em arquivo protegido"
	case strings.Contains(lower, "rebase"):
		return "conflito de rebase sem solução automática"
	default:
		return "conflito com a base sem solução automática"
	}
}

func syncFailureRestoreReason(stage branchSyncStage, err error) string {
	detail := ""
	if err != nil {
		detail = truncateReason(err.Error(), 80)
	}
	switch stage {
	case branchSyncStageMerge:
		return "falha no merge da base: " + detail
	case branchSyncStageHead:
		return "falha ao obter head após sync: " + detail
	case branchSyncStagePins:
		return "falha nas regras de push do sync: " + detail
	case branchSyncStagePush:
		return "falha no push do sync: " + detail
	case branchSyncStageResolution:
		return "falha ao reutilizar resolução preservada: " + detail
	case branchSyncStageTests:
		return "falha ao rodar testes após sync: " + detail
	default:
		return "falha no sync de branch: " + detail
	}
}

func localBaseTarget(ctx context.Context, wt *worktree.Worktree, run *RunState, baseRef string) string {
	for _, ref := range []string{remoteRef(run, baseRef), baseRef} {
		if strings.TrimSpace(ref) == "" {
			continue
		}
		if sha, err := wt.RevParse(ctx, ref); err == nil {
			if sha = strings.TrimSpace(sha); sha != "" {
				return sha
			}
		}
	}
	return ""
}

func (p *Pipeline) automaticSyncSkipped(run *RunState, fromHead, toCommit string, result *SyncBranchResult) bool {
	if run == nil || run.BranchSync == nil || run.BranchSync.Status != "failed" {
		return false
	}
	if run.BranchSync.FromHead != fromHead || run.BranchSync.ToCommit != toCommit {
		return false
	}
	maxRetries := 0
	if p != nil && p.Cfg != nil {
		maxRetries = p.Cfg.Network.MaxRetries
	}
	allow, reason, _ := EvaluateBranchSyncGate(run, fromHead, toCommit, time.Now().UTC(), maxRetries)
	if allow {
		return false
	}
	result.Result = "skipped"
	result.Error = ""
	result.NewHead = fromHead
	result.BaseCommit = toCommit
	result.Stage = run.BranchSync.Stage
	result.FailureKind = run.BranchSync.FailureKind
	result.Action = BranchSyncAction(run.BranchSync)
	_ = reason
	return true
}

func (p *Pipeline) prepareBranchSyncAttempt(ctx context.Context, run *RunState, dir, oldHead, toCommit, baseRef string, automatic bool) {
	if run == nil || run.BranchSync == nil {
		return
	}
	prev := run.BranchSync
	if !sameBranchSyncPair(prev, oldHead, toCommit, baseRef) {
		p.discardPreservedResolution(ctx, dir, run.ID, prev)
		run.BranchSync = nil
		return
	}
	if prev.ManualRetryRequested {
		prev.ManualRetryRequested = false
	}
	if !automatic {
		prev.NextRetryAt = time.Time{}
		prev.Attempts = 0
	}
}

func (p *Pipeline) discardPreservedResolution(ctx context.Context, dir, runID string, st *BranchSyncState) {
	if st == nil {
		return
	}
	if strings.TrimSpace(dir) != "" && strings.TrimSpace(runID) != "" {
		_ = worktree.DeleteRef(ctx, dir, resolutionRefName(runID))
	}
	st.ResolutionCommit = ""
	st.ResolutionFromHead = ""
	st.ResolutionToCommit = ""
	st.ResolutionStrategy = ""
	st.ResolutionBaseRef = ""
}

func (p *Pipeline) clearResolutionRef(ctx context.Context, run *RunState, dir string) {
	if run == nil || strings.TrimSpace(run.ID) == "" {
		return
	}
	if strings.TrimSpace(dir) == "" {
		dir = strings.TrimSpace(run.Worktree)
	}
	if strings.TrimSpace(dir) == "" {
		dir = strings.TrimSpace(run.Repo)
	}
	if strings.TrimSpace(dir) == "" {
		return
	}
	_ = worktree.DeleteRef(ctx, dir, resolutionRefName(run.ID))
}

func (p *Pipeline) syncBranchAlreadyMerged(ctx context.Context, run *RunState, result *SyncBranchResult, strategy SyncBranchStrategy) (*SyncBranchResult, error) {
	now := time.Now().UTC()
	p.clearResolutionRef(ctx, run, run.Worktree)
	run.BranchSync = &BranchSyncState{Status: "already_merged", Strategy: string(strategy), UpdatedAt: now}
	run.Error = ""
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
	p.clearResolutionRef(context.Background(), run, run.Worktree)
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
		Stage:         "conflict",
		FailureKind:   BranchSyncFailureConflict,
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

// fetchAndResolveBase faz fetch da base no remoto (quando houver) e resolve o
// SHA real da ref de rastreamento. Devolve o estágio ("fetch"/"rev-parse") em
// caso de erro para os chamadores registrarem eventos compatíveis.
func (p *Pipeline) fetchAndResolveBase(ctx context.Context, run *RunState, wt *worktree.Worktree, baseRef string) (baseCommit, stage string, err error) {
	if remote := remoteEfetivo(run); remote != "" {
		if err := wt.Fetch(ctx, remote, baseRef); err != nil {
			return "", "fetch", err
		}
	}
	baseCommit, err = wt.RevParse(ctx, remoteRef(run, baseRef))
	if err != nil {
		return "", "rev-parse", err
	}
	return strings.TrimSpace(baseCommit), "", nil
}

// branchSyncStage identifica em que etapa o fluxo comum de merge/testes/push
// falhou, permitindo que SyncBranch e base_update mapeiem o erro cada um para
// seu contrato (BranchSync/failed vs BaseUpdateState/reason).
type branchSyncStage string

const (
	branchSyncStageMerge      branchSyncStage = "merge"
	branchSyncStageConflict   branchSyncStage = "conflict"
	branchSyncStagePause      branchSyncStage = "pause"
	branchSyncStageHead       branchSyncStage = "head"
	branchSyncStageTests      branchSyncStage = "tests"
	branchSyncStagePins       branchSyncStage = "pins"
	branchSyncStagePush       branchSyncStage = "push"
	branchSyncStageResolution branchSyncStage = "resolution"
)

type branchSyncFlowError struct {
	Stage           branchSyncStage
	Err             error
	Conflicts       []string
	NewHead         string
	Resolution      *preservedResolution
	PreservationErr error
}

func (e *branchSyncFlowError) Error() string { return e.Err.Error() }
func (e *branchSyncFlowError) Unwrap() error { return e.Err }

// mergeBaseWithTestsAndPush é o miolo comum reutilizado por SyncBranch e pelo
// caminho novo de delivery.base_update: merge --no-ff da base no worktree,
// resolução de conflito existente, testes locais obrigatórios quando o head
// muda, pins de push e push sem force. Em qualquer falha o worktree volta ao
// head anterior e nada é enviado. O chamador decide persistência/eventos.
func (p *Pipeline) mergeBaseWithTestsAndPush(ctx context.Context, run *RunState, wt *worktree.Worktree, oldHead, baseCommit, baseRef string, budgetUSD float64, trace telemetry.Trace) (newHead string, pushed bool, flowErr *branchSyncFlowError) {
	return p.mergeBaseFlow(ctx, run, wt, oldHead, baseCommit, baseRef, budgetUSD, trace, false, false)
}

// mergeBaseFlow é o fluxo comum acima com a opção de preservar a resolução do
// merge em ref dedicada quando a falha ocorre depois do merge (testes/pins/push),
// como exige o retry/reuso do SyncBranch. O caminho base_update não preserva.
func (p *Pipeline) mergeBaseFlow(ctx context.Context, run *RunState, wt *worktree.Worktree, oldHead, baseCommit, baseRef string, budgetUSD float64, trace telemetry.Trace, preserveResolutionOnFailure bool, manageDelivery bool) (newHead string, pushed bool, flowErr *branchSyncFlowError) {
	reused, reuseErr := p.tryReusePreservedResolution(ctx, run, wt, oldHead, baseCommit, baseRef)
	if reuseErr != nil {
		return "", false, reuseErr
	}
	if !reused {
		mergeRef := remoteRef(run, baseRef)
		conflicts, mergeErr := wt.Merge(ctx, mergeRef)
		if mergeErr != nil && len(conflicts) == 0 {
			_ = wt.ResetHard(ctx, oldHead)
			return "", false, &branchSyncFlowError{Stage: branchSyncStageMerge, Err: mergeErr}
		}
		if len(conflicts) > 0 {
			for _, file := range conflicts {
				if protectedConflictPath(file) {
					_ = wt.AbortMergeAndReset(ctx, oldHead)
					err := fmt.Errorf("conflito em arquivo de requisitos/spec/plano; decisão humana necessária: %s", file)
					return "", false, &branchSyncFlowError{Stage: branchSyncStageConflict, Err: err, Conflicts: append([]string(nil), conflicts...)}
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
				state := &ConflictState{Attempts: 1, RoundSeq: p.conflictRoundSeqForCurrentAttempt(run, 1), BaseRef: baseRef, BaseCommit: baseCommit, Files: append([]string(nil), conflicts...)}
				var failErr error
				onFail := func(fail error) (bool, error) {
					_ = wt.AbortMergeAndReset(ctx, oldHead)
					failErr = fail
					return true, fail
				}
				handled, resolveErr := p.resolveConflictWithEngine(ctx, run, trace, wt, baseRef, oldHead, conflicts, state, budgetUSD, onFail)
				if resolveErr != nil {
					_ = wt.AbortMergeAndReset(ctx, oldHead)
					if failErr != nil {
						resolveErr = failErr
					}
					stage := branchSyncStageConflict
					if errors.Is(resolveErr, ErrPauseRequested) {
						stage = branchSyncStagePause
					}
					return "", false, &branchSyncFlowError{Stage: stage, Err: resolveErr, Conflicts: append([]string(nil), conflicts...)}
				}
				if !handled {
					_ = wt.AbortMergeAndReset(ctx, oldHead)
					err := errors.New("conflito de integração não resolvido")
					return "", false, &branchSyncFlowError{Stage: branchSyncStageConflict, Err: err, Conflicts: append([]string(nil), conflicts...)}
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
				return "", false, &branchSyncFlowError{Stage: branchSyncStageConflict, Err: err, Conflicts: append([]string(nil), conflicts...)}
			}
		}
	}

	newHead, err := wt.Head(ctx)
	if err != nil {
		_ = wt.ResetHard(ctx, oldHead)
		return "", false, &branchSyncFlowError{Stage: branchSyncStageHead, Err: err}
	}
	newHead = strings.TrimSpace(newHead)
	if newHead != oldHead {
		ok, log, failure, testErr := p.runValidation(ctx, run, trace)
		if testErr != nil {
			return p.failMergedFlow(ctx, wt, run, oldHead, newHead, baseCommit, baseRef, preserveResolutionOnFailure, branchSyncStageTests, testErr)
		}
		if !ok {
			message := "testes falharam após sincronizar a branch"
			if failure == "lint" {
				message = "lint local falhou após sincronizar a branch"
			}
			logPath := p.promptLogPathForFailure(run, failure)
			logBlock := p.digestLogBlock(run, "branch_sync.validation", logPath, log, 20000)
			err := fmt.Errorf("%s\n%s", message, logBlock)
			return p.failMergedFlow(ctx, wt, run, oldHead, newHead, baseCommit, baseRef, preserveResolutionOnFailure, branchSyncStageTests, err)
		}
	}

	if remoteEfetivo(run) != "" {
		if err := p.checkPushPins(ctx, run, wt, baseRef); err != nil {
			return p.failMergedFlow(ctx, wt, run, oldHead, newHead, baseCommit, baseRef, preserveResolutionOnFailure, branchSyncStagePins, err)
		}
		if err := wt.Push(ctx); err != nil {
			return p.failMergedFlow(ctx, wt, run, oldHead, newHead, baseCommit, baseRef, preserveResolutionOnFailure, branchSyncStagePush, err)
		}
		pushed = true
	}
	return newHead, pushed, nil
}

func (p *Pipeline) failMergedFlow(ctx context.Context, wt *worktree.Worktree, run *RunState, oldHead, newHead, baseCommit, baseRef string, preserve bool, stage branchSyncStage, err error) (string, bool, *branchSyncFlowError) {
	var resolution *preservedResolution
	var preservationErr error
	if preserve && wt != nil {
		resolution, preservationErr = p.preserveResolution(ctx, wt, run, oldHead, newHead, baseCommit, baseRef)
	}
	if wt != nil {
		_ = wt.ResetHard(ctx, oldHead)
	}
	return "", false, &branchSyncFlowError{
		Stage:           stage,
		Err:             err,
		NewHead:         newHead,
		Resolution:      resolution,
		PreservationErr: preservationErr,
	}
}

func (p *Pipeline) tryReusePreservedResolution(ctx context.Context, run *RunState, wt *worktree.Worktree, oldHead, baseCommit, baseRef string) (bool, *branchSyncFlowError) {
	prev := run.BranchSync
	if prev == nil || strings.TrimSpace(prev.ResolutionCommit) == "" {
		return false, nil
	}
	matches := prev.ResolutionFromHead == oldHead &&
		prev.ResolutionToCommit == baseCommit &&
		(prev.ResolutionStrategy == "" || prev.ResolutionStrategy == string(SyncBranchMerge)) &&
		(prev.ResolutionBaseRef == "" || prev.ResolutionBaseRef == baseRef)
	if !matches {
		p.discardPreservedResolution(ctx, wt.Path, run.ID, prev)
		return false, nil
	}
	commit := strings.TrimSpace(prev.ResolutionCommit)
	failResolution := func(cause error) (bool, *branchSyncFlowError) {
		p.discardPreservedResolution(ctx, wt.Path, run.ID, prev)
		_ = wt.ResetHard(ctx, oldHead)
		failureErr := fmt.Errorf("resolução preservada inválida para (%s, %s): %w", oldHead, baseCommit, cause)
		return false, &branchSyncFlowError{Stage: branchSyncStageResolution, Err: failureErr}
	}
	if err := worktree.ValidateResolutionCommit(ctx, wt.Path, commit, oldHead, baseCommit); err != nil {
		return failResolution(err)
	}
	if err := worktree.ResetHardChecked(ctx, wt.Path, oldHead, commit); err != nil {
		return failResolution(err)
	}
	appendEvent(p.runDir(run), "branch.sync.resolution_reused", map[string]any{
		"run_id":            run.ID,
		"from_head":         oldHead,
		"to_commit":         baseCommit,
		"resolution_commit": commit,
	})
	return true, nil
}

func (p *Pipeline) preserveResolution(ctx context.Context, wt *worktree.Worktree, run *RunState, oldHead, newHead, baseCommit, baseRef string) (*preservedResolution, error) {
	if strings.TrimSpace(newHead) == "" || newHead == oldHead {
		return nil, nil
	}
	if err := worktree.SetRef(ctx, wt.Path, resolutionRefName(run.ID), newHead); err != nil {
		return nil, err
	}
	return &preservedResolution{
		Commit:   newHead,
		FromHead: oldHead,
		ToCommit: baseCommit,
		Strategy: string(SyncBranchMerge),
		BaseRef:  baseRef,
	}, nil
}

func (p *Pipeline) failSyncAfterReset(ctx context.Context, wt *worktree.Worktree, run *RunState, result *SyncBranchResult, oldHead, newHead, baseCommit, baseRef, stage string, err error, preserve bool) (*SyncBranchResult, error) {
	var resolution *preservedResolution
	var preservationErr error
	if preserve {
		resolution, preservationErr = p.preserveResolution(ctx, wt, run, oldHead, newHead, baseCommit, baseRef)
	}
	if wt != nil {
		_ = wt.ResetHard(ctx, oldHead)
	}
	kind, failureErr := classifySyncFailure(stage, err)
	result.Result = "failed"
	result.Error = failureErr.Error()
	result.FailureKind = kind
	p.persistBranchSyncFailure(run, result, syncFailure{
		Stage:           stage,
		Kind:            kind,
		BaseRef:         baseRef,
		FromHead:        oldHead,
		ToCommit:        baseCommit,
		Err:             failureErr,
		Resolution:      resolution,
		PreservationErr: preservationErr,
	})
	return result, failureErr
}

func classifySyncFailure(stage string, err error) (string, error) {
	if err == nil {
		err = errors.New("falha desconhecida no sync")
	}
	if stage == "tests" {
		return BranchSyncFailureTest, err
	}
	if stage == "resolution" {
		return BranchSyncFailurePermanent, err
	}
	if netErr := netcheck.WrapNetwork("stack."+stage, err); netErr != nil {
		return BranchSyncFailureTransient, netErr
	}
	return BranchSyncFailurePermanent, err
}

func (p *Pipeline) syncBranchMerge(ctx context.Context, run *RunState, wt *worktree.Worktree, result *SyncBranchResult, oldHead, baseCommit, baseRef string, opts SyncBranchOptions, trace telemetry.Trace, previous *DeliveryState, manageDelivery bool) (*SyncBranchResult, error) {
	stackSync := stackSyncMode(run, opts)
	_, _, flowErr := p.mergeBaseFlow(ctx, run, wt, oldHead, baseCommit, baseRef, opts.BudgetUSD, trace, true, manageDelivery)
	if flowErr != nil {
		return p.failSyncBranchFlow(run, result, baseRef, baseCommit, oldHead, stackSync, flowErr, previous, manageDelivery)
	}
	return p.finalizeBranchSync(ctx, run, wt, result, oldHead, baseCommit, baseRef, opts)
}

// failSyncBranchFlow preserva o contrato/eventos de SyncBranch para cada
// estágio de falha devolvido pelo miolo compartilhado.
func (p *Pipeline) failSyncBranchFlow(run *RunState, result *SyncBranchResult, baseRef, baseCommit, oldHead string, stackSync bool, flowErr *branchSyncFlowError, previous *DeliveryState, manageDelivery bool) (*SyncBranchResult, error) {
	err := flowErr.Err
	result.Error = err.Error()
	result.ConflictFiles = append([]string(nil), flowErr.Conflicts...)
	switch flowErr.Stage {
	case branchSyncStagePause:
		result.Result = "failed"
		appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{"base_ref": baseRef, "error": result.Error, "stage": "pause"})
		p.restoreSyncPreviousDelivery(run, previous, manageDelivery, "pausa durante resolução de conflito")
		return result, err
	case branchSyncStageConflict:
		result.Result = "conflict"
		p.persistSyncConflict(run, result, baseRef, baseCommit, flowErr.Conflicts, err, stackSync)
		p.syncNeedsDecision(run, manageDelivery, syncConflictNeedsDecisionReason(err))
		return result, err
	}
	stage := string(flowErr.Stage)
	if flowErr.Stage == branchSyncStagePins || flowErr.Stage == branchSyncStagePush {
		stage = "push"
	}
	kind, failureErr := classifySyncFailure(stage, err)
	result.Result = "failed"
	result.Error = failureErr.Error()
	p.persistBranchSyncFailure(run, result, syncFailure{
		Stage:           stage,
		Kind:            kind,
		BaseRef:         baseRef,
		FromHead:        oldHead,
		ToCommit:        baseCommit,
		Err:             failureErr,
		Resolution:      flowErr.Resolution,
		PreservationErr: flowErr.PreservationErr,
	})
	if reason, ok := syncValidationNeedsDecision(flowErr.Stage, err); ok {
		p.syncNeedsDecision(run, manageDelivery, reason)
	} else {
		p.restoreSyncPreviousDelivery(run, previous, manageDelivery, syncFailureRestoreReason(flowErr.Stage, failureErr))
	}
	return result, failureErr
}

func (p *Pipeline) syncBranchRebase(ctx context.Context, run *RunState, wt *worktree.Worktree, result *SyncBranchResult, oldHead, baseCommit, baseRef string, opts SyncBranchOptions, trace telemetry.Trace, previous *DeliveryState, manageDelivery bool) (*SyncBranchResult, error) {
	fail := func(oldHeadArg, newHeadArg, stage string, cause error) (*SyncBranchResult, error) {
		res, failureErr := p.failSyncAfterReset(ctx, wt, run, result, oldHeadArg, newHeadArg, baseCommit, baseRef, stage, cause, false)
		if reason, ok := syncValidationNeedsDecision(branchSyncStage(stage), cause); ok {
			p.syncNeedsDecision(run, manageDelivery, reason)
		} else {
			p.restoreSyncPreviousDelivery(run, previous, manageDelivery, syncFailureRestoreReason(branchSyncStage(stage), failureErr))
		}
		return res, failureErr
	}
	conflicts, err := wt.Rebase(ctx, remoteRef(run, baseRef))
	if err != nil && len(conflicts) == 0 {
		return fail(oldHead, "", "rebase", err)
	}
	if len(conflicts) > 0 {
		_ = wt.AbortRebase(ctx)
		_ = wt.ResetHard(ctx, oldHead)
		err := errors.New("conflito de rebase; rebase não usa resolução automática")
		result.Result = "conflict"
		result.Error = err.Error()
		result.ConflictFiles = append([]string(nil), conflicts...)
		p.persistBranchSyncConflict(run, result, baseRef, conflicts, err)
		p.syncNeedsDecision(run, manageDelivery, "conflito de rebase sem solução automática")
		return result, err
	}

	newHead, err := wt.Head(ctx)
	if err != nil {
		return fail(oldHead, "", "head", err)
	}
	if newHead != oldHead {
		ok, log, failure, testErr := p.runValidation(ctx, run, trace)
		if testErr != nil {
			return fail(oldHead, newHead, "tests", testErr)
		}
		if !ok {
			message := "testes falharam após sincronizar a branch"
			if failure == "lint" {
				message = "lint local falhou após sincronizar a branch"
			}
			logPath := p.promptLogPathForFailure(run, failure)
			logBlock := p.digestLogBlock(run, "branch_sync.validation", logPath, log, 20000)
			err := fmt.Errorf("%s\n%s", message, logBlock)
			return fail(oldHead, newHead, "tests", err)
		}
	}

	if remoteEfetivo(run) != "" {
		if err := p.checkPushPins(ctx, run, wt, baseRef); err != nil {
			return fail(oldHead, newHead, "push", err)
		}
		if err := wt.PushForceWithLease(ctx); err != nil {
			return fail(oldHead, newHead, "push", err)
		}
	}
	return p.finalizeBranchSync(ctx, run, wt, result, oldHead, baseCommit, baseRef, opts)
}

// applyBranchSyncedState aplica o estado final comum de uma sincronização de
// branch/merge (BaseCommit, CIFix, BranchSync, transição de delivery, eventos
// branch.synced/stack.synced) usado por SyncBranch e pelo caminho base_update.
func (p *Pipeline) applyBranchSyncedState(ctx context.Context, run *RunState, wt *worktree.Worktree, oldHead, baseCommit, baseRef, newHead, strategy string, force, stackSync bool) []string {
	parentTask, parentRun := stackParentIDs(run)
	commits, _ := wt.LogOneline(ctx, oldHead, newHead, 50)
	now := time.Now().UTC()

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
	p.clearResolutionRef(ctx, run, wt.Path)

	run.BranchSync = &BranchSyncState{
		Status:     "synced",
		Strategy:   strategy,
		BaseRef:    baseRef,
		FromHead:   oldHead,
		ToHead:     newHead,
		FromCommit: baseCommit,
		ToCommit:   baseCommit,
		UpdatedAt:  now,
	}
	run.Error = ""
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
		"strategy":         strategy,
		"force":            force,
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
	return commits
}

func (p *Pipeline) finalizeBranchSync(ctx context.Context, run *RunState, wt *worktree.Worktree, result *SyncBranchResult, oldHead, baseCommit, baseRef string, opts SyncBranchOptions) (*SyncBranchResult, error) {
	stackSync := stackSyncMode(run, opts)
	newHead, err := wt.Head(ctx)
	if err != nil {
		result.Result = "failed"
		result.Error = err.Error()
		return result, err
	}
	newHead = strings.TrimSpace(newHead)
	commits := p.applyBranchSyncedState(ctx, run, wt, oldHead, baseCommit, baseRef, newHead, string(opts.Strategy), opts.Force, stackSync)
	result.NewHead = newHead
	result.Pushed = remoteEfetivo(run) != ""
	result.Commits = commits
	result.Result = "synced"
	return result, nil
}

func (p *Pipeline) persistBranchSyncConflict(run *RunState, result *SyncBranchResult, baseRef string, conflicts []string, err error) {
	now := time.Now().UTC()
	p.clearResolutionRef(context.Background(), run, run.Worktree)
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
		Stage:         "conflict",
		FailureKind:   BranchSyncFailureConflict,
		UpdatedAt:     now,
	}
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "branch.sync.conflict", map[string]any{"base_ref": baseRef, "conflict_files": conflicts, "strategy": result.Strategy})
}

func (p *Pipeline) persistBranchSyncFailure(run *RunState, result *SyncBranchResult, failure syncFailure) {
	now := time.Now().UTC()
	failureErr := failure.Err
	if failureErr == nil {
		failureErr = errors.New("falha desconhecida no sync")
	}
	stage := strings.TrimSpace(failure.Stage)
	if stage == "" {
		stage = "sync"
	}
	kind := strings.TrimSpace(failure.Kind)
	if kind == "" {
		kind = BranchSyncFailurePermanent
	}
	baseRef := strings.TrimSpace(failure.BaseRef)
	if baseRef == "" {
		baseRef = result.BaseRef
	}
	fromHead := failure.FromHead
	if fromHead == "" {
		fromHead = result.OldHead
	}
	toCommit := failure.ToCommit
	if toCommit == "" {
		toCommit = result.BaseCommit
	}
	prev := run.BranchSync
	samePair := sameBranchSyncPair(prev, fromHead, toCommit, baseRef)
	attempts := 1
	skipNotified := false
	var resolution *preservedResolution
	if samePair {
		attempts = prev.Attempts + 1
		skipNotified = prev.SkipNotified
		if strings.TrimSpace(prev.ResolutionCommit) != "" {
			resolution = &preservedResolution{
				Commit:   prev.ResolutionCommit,
				FromHead: prev.ResolutionFromHead,
				ToCommit: prev.ResolutionToCommit,
				Strategy: prev.ResolutionStrategy,
				BaseRef:  prev.ResolutionBaseRef,
			}
		}
	}
	if failure.Resolution != nil {
		resolution = failure.Resolution
	}
	exhausted := false
	var nextRetryAt time.Time
	if kind == BranchSyncFailureTransient {
		maxRetries := 0
		if p != nil && p.Cfg != nil {
			maxRetries = p.Cfg.Network.MaxRetries
		}
		if netcheck.ShouldRetry(attempts, maxRetries) {
			nextRetryAt = now.Add(p.networkBackoff().Delay(attempts))
		} else {
			exhausted = true
		}
	}
	expectedAction := BranchSyncExpectedAction(stage, kind, exhausted, nextRetryAt)
	lastError := failureErr.Error()
	if failure.PreservationErr != nil {
		lastError += fmt.Sprintf("; falha ao preservar resolução: %v", failure.PreservationErr)
	}
	toHead := result.OldHead
	if strings.TrimSpace(toHead) == "" {
		toHead = fromHead
	}
	state := &BranchSyncState{
		Status:         "failed",
		Strategy:       result.Strategy,
		BaseRef:        baseRef,
		FromHead:       fromHead,
		ToHead:         toHead,
		FromCommit:     run.BaseCommit,
		ToCommit:       toCommit,
		LastError:      lastError,
		Stage:          stage,
		FailureKind:    kind,
		Attempts:       attempts,
		NextRetryAt:    nextRetryAt,
		ExpectedAction: expectedAction,
		SkipNotified:   skipNotified,
		UpdatedAt:      now,
	}
	if resolution != nil {
		state.ResolutionCommit = resolution.Commit
		state.ResolutionFromHead = resolution.FromHead
		state.ResolutionToCommit = resolution.ToCommit
		state.ResolutionStrategy = resolution.Strategy
		state.ResolutionBaseRef = resolution.BaseRef
	}
	run.BranchSync = state
	result.Stage = stage
	result.FailureKind = kind
	result.Action = expectedAction
	run.Status = "paused"
	run.Error = fmt.Sprintf("sync de branch falhou (%s): %s; ação: %s", stage, truncateForPrompt(failureErr.Error(), 400), expectedAction)
	p.save(run, p.runDir(run))
	nextRetry := ""
	if !nextRetryAt.IsZero() {
		nextRetry = nextRetryAt.UTC().Format(time.RFC3339Nano)
	}
	appendEvent(p.runDir(run), "branch.sync.failed", map[string]any{
		"base_ref":             baseRef,
		"error":                lastError,
		"stage":                stage,
		"failure_kind":         kind,
		"attempts":             attempts,
		"next_retry_at":        nextRetry,
		"from_head":            fromHead,
		"to_commit":            toCommit,
		"expected_action":      expectedAction,
		"resolution_preserved": resolution != nil,
	})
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
