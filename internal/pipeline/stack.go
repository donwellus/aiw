package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/netcheck"
	"github.com/donwellus/aiw/internal/runlease"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

// StackMergeLocked informa se a run tem vínculo de pilha ativo ou sync
// pendente; enquanto verdadeiro o AIW nunca mergeia nem arma auto-merge.
func StackMergeLocked(run *RunState) bool {
	if run == nil {
		return false
	}
	return run.StackParent != nil ||
		strings.TrimSpace(run.StackRetargetBase) != "" ||
		run.StackSyncPending
}

func stackMergeBlockedReason(run *RunState) string {
	if run != nil && run.StackParent != nil {
		parent := strings.TrimSpace(run.StackParent.TaskID)
		if parent == "" {
			parent = strings.TrimSpace(run.StackParent.RunID)
		}
		if parent == "" {
			return "PR empilhado aguardando merge do pai; merge/auto-merge bloqueado"
		}
		return fmt.Sprintf("PR empilhado no pai %s; merge/auto-merge bloqueado até o pai mergear e concluir o retarget/sync", parent)
	}
	if run != nil && strings.TrimSpace(run.StackRetargetBase) != "" {
		return fmt.Sprintf("PR empilhado aguardando retarget para %s; merge/auto-merge bloqueado", strings.TrimSpace(run.StackRetargetBase))
	}
	return "PR empilhado com sync de base pendente; merge/auto-merge bloqueado"
}

func runMutationIdentity(run *RunState) (claimKey, src, id string) {
	if run == nil {
		return "", "", ""
	}
	src = strings.TrimSpace(run.Task.Source)
	if src == "" {
		src = strings.TrimSpace(run.Source)
	}
	id = strings.TrimSpace(run.Task.ExternalID)
	if id == "" {
		id = strings.TrimSpace(run.Ref.ID)
	}
	if src == "" || id == "" {
		return "", "", ""
	}
	claimKey = strings.TrimSpace(source.IdentityKey(run.Ref, &run.Task))
	if claimKey == "" || claimKey == ":" {
		claimKey = src + ":" + id
	}
	return claimKey, src, id
}

func acquireRunMutation(cfg *config.Config, run *RunState) (*runlease.Guard, bool, error) {
	if run == nil {
		return nil, false, errors.New("run ausente")
	}
	key, src, id := runMutationIdentity(run)
	return runlease.Acquire(cfg, run.ID, key, src, id)
}

// LockRunMutation adquire o lease de controle por run e o claim do runner para
// serializar mutações de run.json com o executor de controle e o pool.
func LockRunMutation(cfg *config.Config, run *RunState) (func(), bool, error) {
	guard, ok, err := acquireRunMutation(cfg, run)
	if err != nil || !ok {
		return func() {}, ok, err
	}
	return guard.Release, true, nil
}

// PRStatusInfo é a leitura mínima e exportada do PR para o resolver de
// dependências reutilizar o mesmo `gh pr view` do pipeline.
type PRStatusInfo struct {
	State          string
	HeadRefName    string
	BaseRefName    string
	ReviewDecision string
}

// ReadPRStatusInfo lê o PR pelo mesmo caminho do pipeline (gh pr view).
func ReadPRStatusInfo(ctx context.Context, prURL string) (PRStatusInfo, error) {
	status, err := (&Pipeline{}).readPRStatus(ctx, strings.TrimSpace(prURL))
	if err != nil {
		return PRStatusInfo{}, err
	}
	return PRStatusInfo{
		State:          status.State,
		HeadRefName:    status.HeadRefName,
		BaseRefName:    status.BaseRefName,
		ReviewDecision: status.ReviewDecision,
	}, nil
}

// codebaseBaseBranch devolve a branch base real do codebase da run (configurada
// ou default do remote/repo), nunca run.BaseBranch (que no filho é o pai).
func codebaseBaseBranch(ctx context.Context, cfg *config.Config, run *RunState) string {
	if cfg != nil {
		if configured := strings.TrimSpace(cfg.Codebase.Branch); configured != "" {
			return configured
		}
	}
	repo := ""
	remote := ""
	if run != nil {
		repo = strings.TrimSpace(run.Repo)
		remote = remoteEfetivo(run)
	}
	if repo == "" && cfg != nil {
		repo = codebase.SelectPath(cfg, "")
	}
	if remote == "" && cfg != nil {
		remote = worktree.NormalizeRemote(cfg.Codebase.Remote)
	}
	if repo == "" {
		return ""
	}
	return worktree.DefaultBranch(ctx, repo, remote)
}

func (p *Pipeline) editPRBase(ctx context.Context, run *RunState, prURL, base string) error {
	edit := p.editPRBaseFn
	if edit == nil {
		edit = defaultEditPRBase
	}
	return edit(ctx, mergeWorkdir(run), prURL, base)
}

func defaultEditPRBase(ctx context.Context, dir, prURL, base string) error {
	cmd := exec.CommandContext(ctx, "gh", "pr", "edit", prURL, "--base", base)
	if strings.TrimSpace(dir) != "" {
		cmd.Dir = dir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		baseErr := fmt.Errorf("gh pr edit %s --base %s: %w: %s", prURL, base, err, msg)
		classified := netcheck.ClassifyOutput("pr.edit", msg, exitCode(err), baseErr)
		if classified != nil {
			return classified
		}
		return baseErr
	}
	return nil
}

// applyStackMismerge registra o merge de filho empilhado na base errada
// (fail-closed): não grava PRMerged nem conclui; leva a run a needs_input.
func (p *Pipeline) applyStackMismerge(ctx context.Context, run *RunState, observed string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if run == nil {
		return errors.New("applyStackMismerge: run ausente")
	}
	expected := codebaseBaseBranch(ctx, p.Cfg, run)
	shownObserved := strings.TrimSpace(observed)
	if shownObserved == "" {
		shownObserved = "desconhecida"
	}
	shownExpected := strings.TrimSpace(expected)
	if shownExpected == "" {
		shownExpected = "desconhecida"
	}
	reason := fmt.Sprintf(
		"PR da run empilhada %s foi mergeado na base %q, mas a base esperada do codebase é %q; merge bloqueado para revisão humana",
		run.ID, shownObserved, shownExpected,
	)
	run.StackMismerged = true
	run.Status = "needs_input"
	run.Error = reason
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "run.needs_input", map[string]any{"stage": run.Stage, "error": reason})
	appendEvent(p.runDir(run), "stack.mismerged", map[string]any{
		"run_id":        run.ID,
		"observed_base": shownObserved,
		"expected_base": shownExpected,
		"pr_url":        run.PRURL,
		"stack_parent":  run.StackParent,
	})
	p.mirror(run)
	return fmt.Errorf("%w: %s", ErrNeedsInput, reason)
}

// recordPRClosed centraliza a observação de PR fechado sem merge: não altera a
// run pai, mas notifica de forma idempotente os filhos empilhados.
func (p *Pipeline) recordPRClosed(ctx context.Context, run *RunState, status prStatus) {
	_ = ctx
	if run == nil || p == nil || p.Cfg == nil {
		return
	}
	parentTask := strings.TrimSpace(run.Task.ExternalID)
	reason := fmt.Sprintf("PR do pai #%s (run %s) foi fechado sem merge; filho empilhado aguarda decisão humana", parentTask, run.ID)
	for _, snapshot := range p.loadRunsSorted() {
		if snapshot == nil || snapshot.StackParent == nil || snapshot.StackParent.RunID != run.ID {
			continue
		}
		guard, ok, err := acquireRunMutation(p.Cfg, snapshot)
		if err != nil {
			p.warnStack("falha ao serializar notificação de pai fechado: "+err.Error(), run.ID, snapshot.ID)
			continue
		}
		if !ok {
			p.warnStack("run filha ocupada; notificação de pai fechado será retentada", run.ID, snapshot.ID)
			continue
		}
		child, loadErr := LoadRun(p.Cfg, snapshot.ID)
		if loadErr != nil || child == nil {
			guard.Release()
			continue
		}
		if child.StackParent == nil || child.StackParent.RunID != run.ID {
			guard.Release()
			continue
		}
		if child.Status == "needs_input" && child.Error == reason {
			guard.Release()
			continue
		}
		child.Status = "needs_input"
		child.Error = reason
		p.save(child, p.runDir(child))
		meta := map[string]any{
			"parent_task_id": parentTask,
			"parent_run_id":  run.ID,
			"pr_url":         run.PRURL,
			"state":          strings.TrimSpace(status.State),
			"reason":         reason,
			"run_id":         child.ID,
		}
		appendEvent(p.runDir(child), "stack.parent_closed", meta)
		appendEvent(p.runDir(child), "run.needs_input", map[string]any{"stage": child.Stage, "error": reason})
		p.mirror(child)
		guard.Release()
	}
}

// reconcileStackAfterParentMerged faz o retarget idempotente dos filhos cujo
// StackParent aponta para parentRun. Falhas ficam persistidas para retry.
func (p *Pipeline) reconcileStackAfterParentMerged(ctx context.Context, parentRun *RunState, status prStatus) {
	if p == nil || p.Cfg == nil || parentRun == nil {
		return
	}
	target := strings.TrimSpace(status.BaseRefName)
	if target == "" {
		target = strings.TrimSpace(baseBranch(ctx, parentRun))
	}
	if target == "" {
		p.warnStack("retarget sem base alvo para filhos do pai", parentRun.ID, "")
		return
	}
	// timeout curto já vem do ctx do chamador; mantenha o mesmo.
	for _, child := range p.loadRunsSorted() {
		if child == nil || child.StackParent == nil || child.StackParent.RunID != parentRun.ID {
			continue
		}
		p.retargetChild(ctx, child.ID, target, "merge do pai")
	}
}

func (p *Pipeline) warnStack(message, parentRunID, childRunID string) {
	if p != nil && p.Log != nil {
		p.Log.Warn(message, "parent_run_id", parentRunID, "run_id", childRunID)
	}
}

// RetryPendingStackRetargets reexecuta retargets persistidos em
// StackRetargetBase (idempotente).
func (p *Pipeline) RetryPendingStackRetargets(ctx context.Context) {
	if p == nil || p.Cfg == nil {
		return
	}
	runs := p.loadRunsSorted()
	byID := make(map[string]*RunState, len(runs))
	for _, run := range runs {
		if run != nil {
			byID[run.ID] = run
		}
	}
	for _, run := range runs {
		if run == nil {
			continue
		}
		target := strings.TrimSpace(run.StackRetargetBase)
		if target == "" && run.StackParent != nil {
			parent := byID[run.StackParent.RunID]
			if parent != nil && (parent.PRMerged || (parent.Delivery != nil && parent.Delivery.Status == DeliveryStatusMerged)) {
				target = strings.TrimSpace(baseBranch(ctx, parent))
				if target == "" {
					target = strings.TrimSpace(codebaseBaseBranch(ctx, p.Cfg, parent))
				}
			}
		}
		if target == "" {
			continue
		}
		p.retargetChild(ctx, run.ID, target, "retry de retarget")
	}
}

func (p *Pipeline) retargetChild(ctx context.Context, childID, target, reason string) bool {
	if p == nil || p.Cfg == nil || strings.TrimSpace(childID) == "" {
		return false
	}
	target = strings.TrimSpace(target)
	if target == "" {
		p.warnStack("alvo de retarget vazio; mantendo pendência", "", childID)
		return false
	}
	snapshot, err := LoadRun(p.Cfg, childID)
	if err != nil || snapshot == nil {
		return false
	}
	guard, ok, err := acquireRunMutation(p.Cfg, snapshot)
	if err != nil {
		p.warnStack("falha ao serializar retarget: "+err.Error(), "", childID)
		return false
	}
	if !ok {
		p.warnStack("run filha ocupada; retarget fica para retry", "", childID)
		return false
	}
	defer guard.Release()

	child, err := LoadRun(p.Cfg, childID)
	if err != nil || child == nil {
		return false
	}
	if child.StackParent == nil && strings.TrimSpace(child.StackRetargetBase) == "" {
		return false
	}
	oldBase := strings.TrimSpace(child.BaseBranch)
	if oldBase == "" {
		oldBase = strings.TrimSpace(baseBranch(ctx, child))
	}
	var parentTask, parentRun string
	if child.StackParent != nil {
		parentTask = child.StackParent.TaskID
		parentRun = child.StackParent.RunID
	}
	// Persiste antes de chamar o host para permitir retry durável.
	child.StackRetargetBase = target
	child.Stacked = true
	p.save(child, p.runDir(child))

	skipped := false
	if strings.TrimSpace(child.PRURL) != "" {
		status, err := p.checkProvider().Checks(ctx, child)
		if err != nil {
			p.warnStack("falha ao ler base atual do PR filho; retry fica pendente: "+err.Error(), parentRun, child.ID)
			return false
		}
		currentBase := strings.TrimSpace(status.BaseRefName)
		if currentBase == target {
			skipped = true
		} else {
			if err := p.editPRBase(ctx, child, child.PRURL, target); err != nil {
				p.warnStack("falha ao retargetar PR filho; retry fica pendente: "+err.Error(), parentRun, child.ID)
				return false
			}
		}
	} else {
		skipped = true
	}

	// Recarrega imediatamente antes de salvar para não sobrescrever mudanças
	// feitas enquanto o host era consultado/editado.
	fresh, loadErr := LoadRun(p.Cfg, childID)
	if loadErr != nil || fresh == nil {
		fresh = child
	}
	fresh.BaseBranch = target
	fresh.StackParent = nil
	fresh.StackRetargetBase = ""
	fresh.Stacked = true
	fresh.StackSyncPending = true
	p.save(fresh, p.runDir(fresh))
	eventReason := "retarget aplicado"
	if skipped {
		if strings.TrimSpace(fresh.PRURL) != "" {
			eventReason = "PR filho já estava na base alvo"
		} else {
			eventReason = "filho sem PR; base local atualizada"
		}
	}
	if strings.TrimSpace(reason) != "" {
		eventReason = reason + ": " + eventReason
	}
	appendEvent(p.runDir(fresh), "stack.retargeted", map[string]any{
		"parent_task_id": parentTask,
		"parent_run_id":  parentRun,
		"old_base":       oldBase,
		"new_base":       target,
		"pr_url":         fresh.PRURL,
		"skipped":        skipped,
		"reason":         eventReason,
		"run_id":         fresh.ID,
	})
	p.mirror(fresh)
	return true
}

func (p *Pipeline) loadRunsSorted() []*RunState {
	if p == nil || p.Cfg == nil {
		return nil
	}
	entries, err := os.ReadDir(p.Cfg.RunsDir())
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	runs := make([]*RunState, 0, len(names))
	for _, name := range names {
		run, err := LoadRun(p.Cfg, name)
		if err != nil || run == nil {
			continue
		}
		runs = append(runs, run)
	}
	return runs
}

// updateDeliveryAfterStackSync aplica a transição de delivery após o sync de
// um PR empilhado: manual e delegated voltam a awaiting_review (delegated sem
// auto-merge), auto fica waiting_ci e marca StackResumePending quando já
// desempilhado.
func (p *Pipeline) updateDeliveryAfterStackSync(run *RunState) {
	if run == nil {
		return
	}
	if IsPreImplementationStage(run.Stage) || p.deliveryModeOf(run) != DeliveryModePR {
		p.updateDeliveryAfterSync(run)
		return
	}
	delivery := p.ensurePRDelivery(run)
	delivery.Provider = "github"
	if delivery.Kind == "" {
		delivery.Kind = "pull_request"
	}
	if delivery.URL == "" {
		delivery.URL = run.PRURL
	}
	if delivery.Branch == "" {
		delivery.Branch = run.Branch
	}
	switch p.mergeMode() {
	case MergeModeDelegated:
		delivery.AutoMergeEnabled = false
		delivery.AutoMergeMethod = ""
		delivery.AutoMergeEnabledAt = time.Time{}
		if !p.transitionDeliveryState(run, DeliveryTransition{
			Status: DeliveryStatusAwaitingReview,
			Reason: "aguardando revisão do PR",
		}) {
			p.save(run, p.runDir(run))
		}
	case MergeModeAuto:
		if run.StackParent == nil && strings.TrimSpace(run.StackRetargetBase) == "" && !run.StackSyncPending {
			run.StackResumePending = true
		}
		p.transitionDeliveryState(run, DeliveryTransition{
			Status: DeliveryStatusWaitingCI,
			Reason: "base sincronizada; aguardando CI",
		})
	default:
		p.transitionDeliveryState(run, DeliveryTransition{
			Status: DeliveryStatusAwaitingReview,
			Reason: "aguardando revisão do PR",
		})
	}
}

// CompleteStackPropagation conclui um StackSyncPending cuja base já está
// contida/atual, sem operação git: limpa o marcador, aplica a transição de
// delivery e emite stack.synced com already_current=true.
func (p *Pipeline) CompleteStackPropagation(ctx context.Context, runID string) error {
	if p == nil || p.Cfg == nil {
		return errors.New("pipeline sem config")
	}
	snapshot, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return err
	}
	guard, ok, err := acquireRunMutation(p.Cfg, snapshot)
	if err != nil {
		return err
	}
	if !ok {
		return errRunBusyForStackMutation
	}
	defer guard.Release()
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return err
	}
	if !run.StackSyncPending || strings.TrimSpace(run.StackRetargetBase) != "" {
		return nil
	}
	oldHead := ""
	if strings.TrimSpace(run.Worktree) != "" {
		wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
		if head, headErr := wt.Head(ctx); headErr == nil {
			oldHead = strings.TrimSpace(head)
		}
	}
	parentTask, parentRun := "", ""
	if run.StackParent != nil {
		parentTask = run.StackParent.TaskID
		parentRun = run.StackParent.RunID
	}
	baseRef := baseBranch(ctx, run)
	if run.BranchSync != nil {
		p.clearResolutionRef(ctx, run, run.Worktree)
		if run.BranchSync.Status == "failed" {
			run.BranchSync = nil
			run.Error = ""
		}
	}
	run.StackSyncPending = false
	p.updateDeliveryAfterStackSync(run)
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "stack.synced", map[string]any{
		"old_head":        oldHead,
		"new_head":        oldHead,
		"base_ref":        baseRef,
		"base_commit":     run.BaseCommit,
		"commits":         []string{},
		"parent_task_id":  parentTask,
		"parent_run_id":   parentRun,
		"already_current": true,
		"run_id":          run.ID,
	})
	p.mirror(run)
	return nil
}

// RecordStackSyncSkip persiste a notificação única de pulo do gate de sync
// para o par de commits atual e emite branch.sync.skipped.
func (p *Pipeline) RecordStackSyncSkip(ctx context.Context, runID, fromHead, toCommit, reason string) error {
	if p == nil || p.Cfg == nil {
		return errors.New("pipeline sem config")
	}
	snapshot, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return err
	}
	guard, ok, err := acquireRunMutation(p.Cfg, snapshot)
	if err != nil {
		return err
	}
	if !ok {
		return errRunBusyForStackMutation
	}
	defer guard.Release()
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return err
	}
	st := run.BranchSync
	if st == nil || st.Status != "failed" {
		return nil
	}
	if st.FromHead != fromHead || st.ToCommit != toCommit {
		return nil
	}
	if st.SkipNotified {
		return nil
	}
	st.SkipNotified = true
	p.save(run, p.runDir(run))
	nextRetry := ""
	if !st.NextRetryAt.IsZero() {
		nextRetry = st.NextRetryAt.UTC().Format(time.RFC3339Nano)
	}
	appendEvent(p.runDir(run), "branch.sync.skipped", map[string]any{
		"run_id":          run.ID,
		"base_ref":        st.BaseRef,
		"from_head":       fromHead,
		"to_commit":       toCommit,
		"stage":           st.Stage,
		"failure_kind":    st.FailureKind,
		"attempts":        st.Attempts,
		"reason":          reason,
		"last_error":      st.LastError,
		"expected_action": BranchSyncAction(st),
		"next_retry_at":   nextRetry,
	})
	return nil
}

var errRunBusyForStackMutation = errors.New("run ocupada por operação concorrente")

// IsRunBusyForStackMutation informa se uma tentativa de mutação de pilha foi
// adiada porque a run está sob outra operação/claim.
func IsRunBusyForStackMutation(err error) bool {
	return errors.Is(err, errRunBusyForStackMutation)
}

// completeStackAlreadyCurrentWithDelivery finaliza o caminho already_current
// do SyncBranch para sync de pilha, atualizando BranchSync/BaseCommit/CIFix e
// emitindo stack.synced. Quando o delivery é gerenciado pelo ciclo de review,
// restaura exatamente o estado anterior (sem waiting_ci).
func (p *Pipeline) completeStackAlreadyCurrentWithDelivery(ctx context.Context, run *RunState, oldHead, baseCommit, baseRef, strategy string, previous *DeliveryState, manageDelivery bool) {
	if run == nil {
		return
	}
	now := time.Now().UTC()
	run.BaseCommit = baseCommit
	if run.CIFix == nil {
		run.CIFix = &CIFixState{}
	}
	run.CIFix.LastHead = oldHead
	run.CIFix.LastHeadSource = "branch_sync"
	run.CIFix.UpdatedAt = now
	p.clearResolutionRef(ctx, run, run.Worktree)
	run.BranchSync = &BranchSyncState{
		Status:    "already_current",
		Strategy:  strategy,
		BaseRef:   baseRef,
		FromHead:  oldHead,
		ToHead:    oldHead,
		ToCommit:  baseCommit,
		UpdatedAt: now,
	}
	run.Error = ""
	parentTask, parentRun := "", ""
	if run.StackParent != nil {
		parentTask = run.StackParent.TaskID
		parentRun = run.StackParent.RunID
	}
	run.StackSyncPending = false
	if manageDelivery && previous != nil && strings.TrimSpace(previous.Status) != "" {
		p.restoreDeliverySnapshot(run, previous, "")
	} else {
		p.updateDeliveryAfterStackSync(run)
	}
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "branch.sync.noop", map[string]any{"old_head": oldHead, "base_ref": baseRef, "base_commit": baseCommit})
	appendEvent(p.runDir(run), "stack.synced", map[string]any{
		"old_head":        oldHead,
		"new_head":        oldHead,
		"base_ref":        baseRef,
		"base_commit":     baseCommit,
		"commits":         []string{},
		"parent_task_id":  parentTask,
		"parent_run_id":   parentRun,
		"already_current": true,
		"run_id":          run.ID,
	})
	p.mirror(run)
}

// ReconcileRunTaskRecord mantém o TaskRecord coerente com uma run que entrou em
// needs_input por regra de pilha (pai fechado/mismerge) ou conflito de sync.
func ReconcileRunTaskRecord(store *state.Store, run *RunState) error {
	if store == nil || run == nil || run.Status != "needs_input" {
		return nil
	}
	record, found := store.FindByRunID(run.ID)
	if !found {
		record, found = store.FindByID(run.Task.ExternalID)
	}
	if !found {
		return nil
	}
	if record.Status == "needs_input" && record.BlockedReason == run.Error && record.RunID == run.ID {
		return nil
	}
	record.Status = "needs_input"
	record.RunID = run.ID
	if strings.TrimSpace(run.Error) != "" {
		record.BlockedReason = run.Error
	}
	return store.Put(record)
}

// ReconcileStackTaskRecords reconcilia o TaskRecord da run alvo e dos filhos
// empilhados que apontam para ela, para uso de camadas que detêm o state.Store
// fora do executor de controle (ex.: CLI merge).
func ReconcileStackTaskRecords(cfg *config.Config, store *state.Store, targetRunID string) error {
	if cfg == nil || store == nil || strings.TrimSpace(targetRunID) == "" {
		return nil
	}
	var firstErr error
	reconcile := func(run *RunState) {
		if err := ReconcileRunTaskRecord(store, run); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if run, err := LoadRun(cfg, targetRunID); err == nil && run != nil {
		reconcile(run)
	}
	entries, err := os.ReadDir(cfg.RunsDir())
	if err != nil {
		return firstErr
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		run, err := LoadRun(cfg, name)
		if err != nil || run == nil || run.StackParent == nil || run.StackParent.RunID != targetRunID {
			continue
		}
		reconcile(run)
	}
	return firstErr
}

var _ = filepath.Clean
