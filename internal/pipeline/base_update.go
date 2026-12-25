package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

const (
	BaseUpdateKindDefaultBranch = config.BaseUpdateKindDefaultBranch
	BaseUpdateKindStacked       = config.BaseUpdateKindStacked

	BaseUpdatePolicyWait         = config.BaseUpdatePolicyWait
	BaseUpdatePolicyOnAdvance    = config.BaseUpdatePolicyOnAdvance
	BaseUpdatePolicyWhenApproved = config.BaseUpdatePolicyWhenApproved

	BaseUpdateStatusDeferred = "deferred"
	BaseUpdateStatusApplied  = "applied"
	BaseUpdateStatusRejected = "rejected"

	BaseUpdateReasonWaitPolicy         = "wait_policy"
	BaseUpdateReasonApprovalRequired   = "approval_required"
	BaseUpdateReasonPendingFeedback    = "pending_feedback"
	BaseUpdateReasonApprovalDismissed  = "approval_dismissed"
	BaseUpdateReasonOperationActive    = "operation_active"
	BaseUpdateReasonWorktreeBehindPR   = "worktree_behind_pr"
	BaseUpdateReasonDirtyWorktree      = "dirty_worktree"
	BaseUpdateReasonWorktreeNotAligned = "worktree_not_aligned"
	BaseUpdateReasonBaseUnverifiable   = "base_unverifiable"
	BaseUpdateReasonLockBusy           = "lock_busy"
	BaseUpdateReasonCombinationAttempt = "combination_attempted"
	BaseUpdateReasonTestsFailed        = "tests_failed"
	BaseUpdateReasonConflictUnresolved = "conflict_unresolved"
	BaseUpdateReasonMergeFailed        = "merge_failed"
	BaseUpdateReasonPushFailed         = "push_failed"
	BaseUpdateReasonPinsFailed         = "pins_failed"
)

const (
	BaseUpdateNextPolicyChange    = "policy_change"
	BaseUpdateNextApproval        = "approval"
	BaseUpdateNextPendingFeedback = "pending_feedback_cleared"
	BaseUpdateNextNewApproval     = "new_approval"
	BaseUpdateNextOperationIdle   = "operation_idle"
	BaseUpdateNextWorktreeAligned = "worktree_aligned"
	BaseUpdateNextBaseVerifiable  = "base_verifiable"
	BaseUpdateNextLockFree        = "lock_free"
	BaseUpdateNextNewHeadOrBase   = "new_head_or_base"
)

// baseUpdateLockWait limita a espera pelo lock do worktree ao aplicar a atualizacao da branch.
var baseUpdateLockWait = 2 * time.Second

// BaseUpdateResult resume a avaliação/aplicação de delivery.base_update.
type BaseUpdateResult struct {
	RunID             string `json:"run_id,omitempty"`
	BaseKind          string `json:"base_kind,omitempty"`
	Policy            string `json:"policy,omitempty"`
	Status            string `json:"status,omitempty"`
	Reason            string `json:"reason,omitempty"`
	NextCondition     string `json:"next_condition,omitempty"`
	Head              string `json:"head,omitempty"`
	Base              string `json:"base,omitempty"`
	Behind            bool   `json:"behind"`
	ApprovalDismissed bool   `json:"approval_dismissed,omitempty"`
	Changed           bool   `json:"changed,omitempty"`
	Pushed            bool   `json:"pushed,omitempty"`
	OldHead           string `json:"old_head,omitempty"`
	NewHead           string `json:"new_head,omitempty"`
}

func baseKindFor(run *RunState) string {
	if run != nil && run.StackParent != nil {
		return config.BaseUpdateKindStacked
	}
	return config.BaseUpdateKindDefaultBranch
}

func (p *Pipeline) baseUpdatePolicyFor(run *RunState) (string, string, bool) {
	if p == nil || p.Cfg == nil || run == nil {
		return "", "", false
	}
	kind := baseKindFor(run)
	policy, defined := p.Cfg.Delivery.BaseUpdatePolicy(kind)
	return kind, policy, defined
}

func (p *Pipeline) baseUpdateGoverns(run *RunState) bool {
	_, _, defined := p.baseUpdatePolicyFor(run)
	return defined
}

// baseUpdateBlocksLegacyBaseSync informa se os caminhos legados de atualização
// de base pós-implementação devem ser suprimidos em favor de base_update,
// preservando retarget/sync obrigatório de pilha e sync pré-implementação.
func (p *Pipeline) baseUpdateBlocksLegacyBaseSync(run *RunState) bool {
	if run == nil || IsPreImplementationStage(run.Stage) {
		return false
	}
	// base_update governa somente a branch do PR pós-implementação; modos
	// local/none seguem o sync legado do ADR 040.
	if p.deliveryModeOf(run) != DeliveryModePR {
		return false
	}
	if strings.TrimSpace(run.StackRetargetBase) != "" || run.StackSyncPending {
		return false
	}
	return p.baseUpdateGoverns(run)
}

func ensureBaseUpdateState(run *RunState) *BaseUpdateState {
	if run.BaseUpdate == nil {
		run.BaseUpdate = &BaseUpdateState{}
	}
	return run.BaseUpdate
}

func sameBaseUpdateAttempt(a BaseUpdateAttempt, head, base string) bool {
	return strings.EqualFold(strings.TrimSpace(a.Head), strings.TrimSpace(head)) &&
		strings.EqualFold(strings.TrimSpace(a.Base), strings.TrimSpace(base))
}

func baseUpdateCombinationAttempted(run *RunState, head, base string) bool {
	if run == nil || run.BaseUpdate == nil {
		return false
	}
	for _, item := range run.BaseUpdate.Attempted {
		if sameBaseUpdateAttempt(item, head, base) {
			return true
		}
	}
	return false
}

func appendBaseUpdateAttempt(run *RunState, head, base string) {
	st := ensureBaseUpdateState(run)
	if baseUpdateCombinationAttempted(run, head, base) {
		return
	}
	st.Attempted = append(st.Attempted, BaseUpdateAttempt{Head: strings.TrimSpace(head), Base: strings.TrimSpace(base)})
}

func baseUpdateApprovalDismissedPending(st *BaseUpdateState) bool {
	return st != nil && st.ApprovalDismissed
}

func baseStatusApproved(status prStatus) bool {
	return strings.EqualFold(strings.TrimSpace(status.ReviewDecision), "APPROVED")
}

func baseUpdatePendingFeedback(run *RunState) bool {
	return run != nil && run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0
}

// baseRelation classifica a contenção da base real (já resolvida após fetch)
// no head avaliado. Objetos ausentes ou erro de git retornam "unknown".
func baseRelation(ctx context.Context, wt *worktree.Worktree, baseSHA, headSHA string) string {
	baseSHA = strings.TrimSpace(baseSHA)
	headSHA = strings.TrimSpace(headSHA)
	if wt == nil || baseSHA == "" || headSHA == "" {
		return "unknown"
	}
	contained, err := wt.IsAncestor(ctx, baseSHA, headSHA)
	if err != nil {
		return "unknown"
	}
	if contained {
		return "contained"
	}
	return "behind"
}

func (p *Pipeline) mirrorIfArtifacts(run *RunState) {
	if p == nil || run == nil || strings.TrimSpace(run.Worktree) == "" {
		return
	}
	if info, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run")); err == nil && info.IsDir() {
		p.mirror(run)
	}
}

func (p *Pipeline) recordBaseUpdateDeferred(run *RunState, baseKind, policy, reason, next, head, base string, behind bool) {
	if p == nil || run == nil {
		return
	}
	now := time.Now().UTC()
	st := ensureBaseUpdateState(run)
	st.Behind = behind
	st.BaseKind = baseKind
	st.Policy = policy
	st.Status = BaseUpdateStatusDeferred
	st.Reason = reason
	st.NextCondition = next
	if strings.TrimSpace(head) != "" {
		st.Head = strings.TrimSpace(head)
	}
	if strings.TrimSpace(base) != "" {
		st.Base = strings.TrimSpace(base)
	}
	st.UpdatedAt = now
	p.save(run, p.runDir(run))
	p.mirrorIfArtifacts(run)
	appendEvent(p.runDir(run), "base.update.deferred", map[string]any{
		"head":           strings.TrimSpace(head),
		"base":           strings.TrimSpace(base),
		"base_kind":      baseKind,
		"policy":         policy,
		"reason":         reason,
		"next_condition": next,
	})
}

func (p *Pipeline) markBaseUpdateNotBehind(run *RunState, baseKind, policy, head, base string) {
	if p == nil || run == nil {
		return
	}
	now := time.Now().UTC()
	created := false
	st := run.BaseUpdate
	if st == nil {
		st = &BaseUpdateState{}
		run.BaseUpdate = st
		created = true
	}
	changed := created || st.Behind || st.BaseKind == "" || st.Policy == ""
	st.Behind = false
	if st.BaseKind == "" {
		st.BaseKind = baseKind
	}
	if st.Policy == "" {
		st.Policy = policy
	}
	if strings.TrimSpace(head) != "" && st.Head != head {
		st.Head = strings.TrimSpace(head)
		changed = true
	}
	if strings.TrimSpace(base) != "" && st.Base != base {
		st.Base = strings.TrimSpace(base)
		changed = true
	}
	if st.Status == BaseUpdateStatusDeferred {
		st.Status = ""
		st.Reason = ""
		st.NextCondition = ""
		changed = true
	}
	if changed {
		st.UpdatedAt = now
		p.save(run, p.runDir(run))
		p.mirrorIfArtifacts(run)
	}
}

func (p *Pipeline) recordBaseUpdateCombinationRejected(run *RunState, baseKind, policy, head, base string) error {
	if p == nil || run == nil {
		return nil
	}
	now := time.Now().UTC()
	st := ensureBaseUpdateState(run)
	st.Behind = true
	st.BaseKind = baseKind
	st.Policy = policy
	st.Status = BaseUpdateStatusRejected
	st.Reason = BaseUpdateReasonCombinationAttempt
	st.NextCondition = BaseUpdateNextNewHeadOrBase
	st.Head = strings.TrimSpace(head)
	st.Base = strings.TrimSpace(base)
	st.UpdatedAt = now
	if run.Status == "running" {
		run.Status = "paused"
	}
	message := fmt.Sprintf("atualização de base adiada (%s): combinação head=%s base=%s já foi tentada sem sucesso; aguardando novo head ou nova base", BaseUpdateReasonCombinationAttempt, head, base)
	fix := p.ciFixState(run)
	fix.LastError = message
	fix.UpdatedAt = now
	p.writeWork(run, "ci-blockers.md", "# Atualização de base bloqueada\n\n"+message+"\n")
	fix.BlockersPath = p.workArtifact(run, "ci-blockers.md")
	p.save(run, p.runDir(run))
	p.mirror(run)
	appendEvent(p.runDir(run), "base.update.rejected", map[string]any{
		"head":           strings.TrimSpace(head),
		"base":           strings.TrimSpace(base),
		"base_kind":      baseKind,
		"policy":         policy,
		"reason":         BaseUpdateReasonCombinationAttempt,
		"next_condition": BaseUpdateNextNewHeadOrBase,
	})
	return fmt.Errorf("%w: %s", ErrDeliveryPending, message)
}

func (p *Pipeline) recordBaseUpdateFailure(run *RunState, baseKind, policy, reason, head, base, detail string) error {
	if p == nil || run == nil {
		return nil
	}
	now := time.Now().UTC()
	st := ensureBaseUpdateState(run)
	st.Behind = true
	st.BaseKind = baseKind
	st.Policy = policy
	st.Status = BaseUpdateStatusRejected
	st.Reason = reason
	st.NextCondition = BaseUpdateNextNewHeadOrBase
	st.Head = strings.TrimSpace(head)
	st.Base = strings.TrimSpace(base)
	st.UpdatedAt = now
	if strings.TrimSpace(detail) == "" {
		detail = reason
	}
	message := fmt.Sprintf("atualização da branch pela base falhou (%s): %s", reason, detail)
	fix := p.ciFixState(run)
	fix.LastError = message
	fix.UpdatedAt = now
	p.writeWork(run, "ci-blockers.md", "# Atualização de base bloqueada\n\n"+message+"\n")
	fix.BlockersPath = p.workArtifact(run, "ci-blockers.md")
	if run.Status == "running" {
		run.Status = "paused"
	}
	p.save(run, p.runDir(run))
	p.mirror(run)
	appendEvent(p.runDir(run), "base.update.rejected", map[string]any{
		"head":           strings.TrimSpace(head),
		"base":           strings.TrimSpace(base),
		"base_kind":      baseKind,
		"policy":         policy,
		"reason":         reason,
		"next_condition": BaseUpdateNextNewHeadOrBase,
		"message":        detail,
	})
	return fmt.Errorf("%w: %s", ErrDeliveryPending, message)
}

func (p *Pipeline) baseUpdateOperationActive(run *RunState) bool {
	if run == nil {
		return false
	}
	if run.Delivery != nil {
		switch strings.TrimSpace(run.Delivery.Status) {
		case "remediating", "resolving_conflict":
			return true
		}
	}
	if run.ReviewProgress != nil {
		switch run.ReviewProgress.Step {
		case ReviewStepCorrect, ReviewStepTests:
			return true
		}
	}
	if run.Conflict != nil && run.Conflict.ResolvedAt.IsZero() {
		if strings.TrimSpace(run.Conflict.Status) != "resolved" {
			return true
		}
	}
	if p == nil || p.Cfg == nil {
		return false
	}
	// Operações de controle queued/running de outra ação na mesma run.
	// Ignora as ações que executam/abrigam a própria avaliação inline quando
	// há um arquivo de operação running correspondente (o próprio executor).
	dir := filepath.Join(p.Cfg.DataDir(), "control", "operations")
	hasAllowedRunning := false
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			data, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
			if readErr != nil {
				continue
			}
			var op struct {
				Action string `json:"action"`
				RunID  string `json:"run_id"`
				Status string `json:"status"`
			}
			if unmarshalErr := json.Unmarshal(data, &op); unmarshalErr != nil {
				continue
			}
			if op.RunID != run.ID || (op.Status != "queued" && op.Status != "running") {
				continue
			}
			switch op.Action {
			case "delivery_poll", "base_update", "resume", "merge":
				if op.Status == "running" {
					hasAllowedRunning = true
				}
				continue
			default:
				return true
			}
		}
	}
	// Lease de controle ocupado sem operação running conhecida desta própria
	// avaliação (ex.: outra operação/worker serializando a run).
	leasePath := filepath.Join(p.Cfg.DataDir(), "control", "locks", "runs", strings.TrimSpace(run.ID)+".lock")
	if _, statErr := os.Stat(leasePath); statErr == nil && !hasAllowedRunning {
		return true
	}
	return false
}

func (p *Pipeline) validateBaseUpdateWorktree(ctx context.Context, run *RunState, status prStatus) (oldHead string, reason string) {
	if run == nil || strings.TrimSpace(run.Worktree) == "" {
		return "", BaseUpdateReasonWorktreeNotAligned
	}
	info, err := os.Stat(run.Worktree)
	if err != nil || !info.IsDir() {
		return "", BaseUpdateReasonWorktreeNotAligned
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	changed, err := wt.Changed(ctx)
	if err != nil {
		return "", BaseUpdateReasonWorktreeNotAligned
	}
	if changed {
		return "", BaseUpdateReasonDirtyWorktree
	}
	localHead, err := wt.Head(ctx)
	if err != nil {
		return "", BaseUpdateReasonWorktreeNotAligned
	}
	localHead = strings.TrimSpace(localHead)
	if localHead == "" {
		return "", BaseUpdateReasonWorktreeNotAligned
	}
	prHead := strings.TrimSpace(status.HeadRefOid)
	if prHead == "" || strings.EqualFold(localHead, prHead) {
		return localHead, ""
	}
	behind, err := wt.IsAncestor(ctx, localHead, prHead)
	if err != nil {
		// PR head não contido no local (ou objeto ainda não disponível):
		// trate como worktree atrás do PR, sem push destrutivo.
		return localHead, BaseUpdateReasonWorktreeBehindPR
	}
	if behind {
		return localHead, BaseUpdateReasonWorktreeBehindPR
	}
	return localHead, BaseUpdateReasonWorktreeNotAligned
}

func (p *Pipeline) executeBaseUpdateAttempt(ctx context.Context, run *RunState, wt *worktree.Worktree, trace telemetry.Trace, oldHead, baseCommit, baseRef, baseKind string) (newHead string, pushed bool, failReason, detail string, err error) {
	newHead, pushed, flowErr := p.mergeBaseWithTestsAndPush(ctx, run, wt, oldHead, baseCommit, baseRef, 0, trace)
	if flowErr == nil {
		return newHead, pushed, "", "", nil
	}
	if errors.Is(flowErr, ErrPauseRequested) || errors.Is(flowErr, context.Canceled) {
		return "", false, "", "", flowErr
	}
	if ctx.Err() != nil {
		return "", false, "", "", ctx.Err()
	}
	failReason = BaseUpdateReasonMergeFailed
	switch flowErr.Stage {
	case branchSyncStageConflict:
		failReason = BaseUpdateReasonConflictUnresolved
	case branchSyncStageTests:
		failReason = BaseUpdateReasonTestsFailed
	case branchSyncStagePins:
		failReason = BaseUpdateReasonPinsFailed
	case branchSyncStagePush:
		failReason = BaseUpdateReasonPushFailed
	case branchSyncStageMerge, branchSyncStageHead:
		failReason = BaseUpdateReasonMergeFailed
	}
	return "", false, failReason, flowErr.Error(), nil
}

func (p *Pipeline) finalizeBaseUpdateApplied(ctx context.Context, run *RunState, wt *worktree.Worktree, baseKind, policy, oldHead, newHead, baseCommit, baseRef string, pushed bool) {
	if p == nil || run == nil {
		return
	}
	now := time.Now().UTC()
	st := ensureBaseUpdateState(run)
	st.Behind = false
	st.BaseKind = baseKind
	st.Policy = policy
	st.Status = BaseUpdateStatusApplied
	st.Reason = ""
	st.NextCondition = ""
	st.Head = newHead
	st.Base = baseCommit
	st.UpdatedAt = now

	stackSync := stackSyncMode(run, SyncBranchOptions{StackPropagation: baseKind == config.BaseUpdateKindStacked})
	p.applyBranchSyncedState(ctx, run, wt, oldHead, baseCommit, baseRef, newHead, string(SyncBranchMerge), false, stackSync)
	appendEvent(p.runDir(run), "base.update.applied", map[string]any{
		"head":      oldHead,
		"base":      baseCommit,
		"base_kind": baseKind,
		"policy":    policy,
		"old_head":  oldHead,
		"new_head":  newHead,
		"pushed":    pushed,
	})
}

func (p *Pipeline) evaluateBaseUpdate(ctx context.Context, run *RunState, status prStatus, trace telemetry.Trace, baseKind string) (bool, error) {
	if p == nil || p.Cfg == nil || run == nil {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(baseKind) == "" {
		baseKind = baseKindFor(run)
	}
	policy, defined := p.Cfg.Delivery.BaseUpdatePolicy(baseKind)
	if !defined {
		return false, nil
	}
	if trace == nil {
		trace = telemetry.New(config.TelemetryConfig{}).Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "aiw.base_update"})
	}
	approved := baseStatusApproved(status)
	if run.BaseUpdate != nil && run.BaseUpdate.ApprovalDismissed && policy == config.BaseUpdatePolicyWhenApproved && approved {
		run.BaseUpdate.ApprovalDismissed = false
		run.BaseUpdate.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
	}

	statusHead := strings.TrimSpace(status.HeadRefOid)
	statusBase := strings.TrimSpace(status.BaseRefOid)

	if strings.TrimSpace(run.Worktree) == "" {
		p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonWorktreeNotAligned, BaseUpdateNextWorktreeAligned, statusHead, statusBase, true)
		return false, nil
	}
	if info, err := os.Stat(run.Worktree); err != nil || !info.IsDir() {
		p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonWorktreeNotAligned, BaseUpdateNextWorktreeAligned, statusHead, statusBase, true)
		return false, nil
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}

	// A base pode ter avançado apenas no remoto (objeto ainda inexistente no
	// repositório local). Adquirir o lock do repositório e fazer fetch/rev-parse
	// da base real antes de classificar contenção evita adiar base_unverifiable
	// indefinidamente; timeout vira lock_busy e cancelamento do chamador propaga.
	unlock, lockErr := worktree.LockRepoWait(ctx, run.Repo, baseUpdateLockWait)
	if lockErr != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(lockErr, context.Canceled) {
			return false, context.Canceled
		}
		head := statusHead
		if head == "" {
			head, _ = wt.Head(ctx)
			head = strings.TrimSpace(head)
		}
		p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonLockBusy, BaseUpdateNextLockFree, head, statusBase, true)
		return false, nil
	}
	defer unlock()

	baseRef := baseBranch(ctx, run)
	actualBase, _, fetchErr := p.fetchAndResolveBase(ctx, run, wt, baseRef)
	if fetchErr != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(fetchErr, context.Canceled) {
			return false, context.Canceled
		}
		head := statusHead
		if head == "" {
			head, _ = wt.Head(ctx)
			head = strings.TrimSpace(head)
		}
		p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonBaseUnverifiable, BaseUpdateNextBaseVerifiable, head, statusBase, true)
		return false, nil
	}

	headSHA := statusHead
	if headSHA == "" {
		resolvedHead, headErr := wt.Head(ctx)
		resolvedHead = strings.TrimSpace(resolvedHead)
		if headErr != nil || resolvedHead == "" {
			p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonBaseUnverifiable, BaseUpdateNextBaseVerifiable, "", actualBase, true)
			return false, nil
		}
		headSHA = resolvedHead
	}

	switch baseRelation(ctx, wt, actualBase, headSHA) {
	case "contained":
		p.markBaseUpdateNotBehind(run, baseKind, policy, headSHA, actualBase)
		return false, nil
	case "unknown":
		if _, worktreeReason := p.validateBaseUpdateWorktree(ctx, run, status); worktreeReason != "" {
			p.recordBaseUpdateDeferred(run, baseKind, policy, worktreeReason, BaseUpdateNextWorktreeAligned, headSHA, actualBase, true)
			return false, nil
		}
		p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonBaseUnverifiable, BaseUpdateNextBaseVerifiable, headSHA, actualBase, true)
		return false, nil
	}

	switch policy {
	case config.BaseUpdatePolicyWait:
		p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonWaitPolicy, BaseUpdateNextPolicyChange, headSHA, actualBase, true)
		return false, nil
	case config.BaseUpdatePolicyWhenApproved:
		if baseUpdateApprovalDismissedPending(run.BaseUpdate) && !approved {
			p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonApprovalDismissed, BaseUpdateNextNewApproval, headSHA, actualBase, true)
			return false, nil
		}
		if !approved {
			p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonApprovalRequired, BaseUpdateNextApproval, headSHA, actualBase, true)
			return false, nil
		}
		if baseUpdatePendingFeedback(run) {
			p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonPendingFeedback, BaseUpdateNextPendingFeedback, headSHA, actualBase, true)
			return false, nil
		}
	}

	if baseUpdateCombinationAttempted(run, headSHA, actualBase) {
		return false, p.recordBaseUpdateCombinationRejected(run, baseKind, policy, headSHA, actualBase)
	}
	if p.baseUpdateOperationActive(run) {
		p.recordBaseUpdateDeferred(run, baseKind, policy, BaseUpdateReasonOperationActive, BaseUpdateNextOperationIdle, headSHA, actualBase, true)
		return false, nil
	}
	oldHead, worktreeReason := p.validateBaseUpdateWorktree(ctx, run, status)
	if worktreeReason != "" {
		p.recordBaseUpdateDeferred(run, baseKind, policy, worktreeReason, BaseUpdateNextWorktreeAligned, headSHA, actualBase, true)
		return false, nil
	}
	if baseUpdateCombinationAttempted(run, oldHead, actualBase) {
		return false, p.recordBaseUpdateCombinationRejected(run, baseKind, policy, oldHead, actualBase)
	}

	now := time.Now().UTC()
	st := ensureBaseUpdateState(run)
	st.Behind = true
	st.BaseKind = baseKind
	st.Policy = policy
	st.Status = ""
	st.Reason = ""
	st.NextCondition = ""
	st.Head = oldHead
	st.Base = actualBase
	st.UpdatedAt = now
	appendBaseUpdateAttempt(run, oldHead, actualBase)
	p.save(run, p.runDir(run))

	newHead, pushed, failReason, detail, execErr := p.executeBaseUpdateAttempt(ctx, run, wt, trace, oldHead, actualBase, baseRef, baseKind)
	if execErr != nil {
		return false, execErr
	}
	if failReason != "" {
		return false, p.recordBaseUpdateFailure(run, baseKind, policy, failReason, oldHead, actualBase, detail)
	}
	p.finalizeBaseUpdateApplied(ctx, run, wt, baseKind, policy, oldHead, newHead, actualBase, baseRef, pushed)
	if policy == config.BaseUpdatePolicyWhenApproved {
		after, readErr := p.checkProvider().Checks(ctx, run)
		if readErr == nil && !baseStatusApproved(after) {
			st = ensureBaseUpdateState(run)
			st.ApprovalDismissed = true
			st.UpdatedAt = time.Now().UTC()
			p.save(run, p.runDir(run))
			p.mirror(run)
			eventHead := strings.TrimSpace(after.HeadRefOid)
			if eventHead == "" {
				eventHead = newHead
			}
			appendEvent(p.runDir(run), "base.update.approval_dismissed", map[string]any{
				"head":            eventHead,
				"base":            actualBase,
				"base_kind":       baseKind,
				"policy":          policy,
				"review_decision": strings.TrimSpace(after.ReviewDecision),
			})
		}
	}
	return true, nil
}

func baseUpdateResultFromRun(runID string, run *RunState, changed bool, oldHead, newHead string, pushed bool) *BaseUpdateResult {
	result := &BaseUpdateResult{RunID: runID, Changed: changed, Pushed: pushed, OldHead: oldHead, NewHead: newHead}
	if run != nil && run.BaseUpdate != nil {
		result.BaseKind = run.BaseUpdate.BaseKind
		result.Policy = run.BaseUpdate.Policy
		result.Status = run.BaseUpdate.Status
		result.Reason = run.BaseUpdate.Reason
		result.NextCondition = run.BaseUpdate.NextCondition
		result.Head = run.BaseUpdate.Head
		result.Base = run.BaseUpdate.Base
		result.Behind = run.BaseUpdate.Behind
		result.ApprovalDismissed = run.BaseUpdate.ApprovalDismissed
	}
	return result
}

// ApplyBaseUpdate avalia e, quando a política permite, executa a atualização da
// branch da run pelo caminho completo (fetch, merge --no-ff, testes locais e
// push). Não exige run.Status=="paused"; é usado pelo executor de controle e
// por testes/retomadas diretas.
func (p *Pipeline) ApplyBaseUpdate(ctx context.Context, runID, baseKind string) (*BaseUpdateResult, error) {
	if p == nil || p.Cfg == nil {
		return nil, errors.New("pipeline sem config")
	}
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(baseKind) == "" {
		baseKind = baseKindFor(run)
	}
	_, defined := p.Cfg.Delivery.BaseUpdatePolicy(baseKind)
	if !defined {
		return baseUpdateResultFromRun(runID, run, false, "", "", false), nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	status, err := p.checkProvider().Checks(ctx, run)
	if err != nil {
		return nil, err
	}
	oldHead := strings.TrimSpace(status.HeadRefOid)
	changed, evalErr := p.evaluateBaseUpdate(ctx, run, status, nil, baseKind)
	newHead := ""
	if run.BaseUpdate != nil {
		newHead = run.BaseUpdate.Head
	}
	return baseUpdateResultFromRun(runID, run, changed, oldHead, newHead, changed && remoteEfetivo(run) != ""), evalErr
}

// RecordBaseUpdateDeferred registra o adiamento da política wait no sweep de
// pilha, lendo a run sob LockRunMutation para não sobrescrever estado concorrente.
func RecordBaseUpdateDeferred(cfg *config.Config, runID, baseKind, head, base string) error {
	return RecordBaseUpdateDeferredReason(cfg, runID, baseKind, head, base, BaseUpdateReasonWaitPolicy, BaseUpdateNextPolicyChange)
}

// RecordBaseUpdateDeferredReason registra um adiamento específico no sweep de
// pilha (ex.: operation_active) sob LockRunMutation.
func RecordBaseUpdateDeferredReason(cfg *config.Config, runID, baseKind, head, base, reason, nextCondition string) error {
	if cfg == nil {
		return errors.New("config ausente")
	}
	p := NewWithPrompts(cfg, nil)
	snapshot, err := LoadRun(cfg, runID)
	if err != nil {
		return err
	}
	guard, ok, err := acquireRunMutation(cfg, snapshot)
	if err != nil {
		return err
	}
	if !ok {
		return errRunBusyForStackMutation
	}
	defer guard.Release()
	run, err := LoadRun(cfg, runID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(baseKind) == "" {
		baseKind = baseKindFor(run)
	}
	policy, defined := cfg.Delivery.BaseUpdatePolicy(baseKind)
	if !defined {
		return nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = BaseUpdateReasonWaitPolicy
	}
	if strings.TrimSpace(nextCondition) == "" {
		nextCondition = BaseUpdateNextPolicyChange
	}
	p.recordBaseUpdateDeferred(run, baseKind, policy, reason, nextCondition, head, base, true)
	return nil
}
