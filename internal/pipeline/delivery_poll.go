package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

// Resultados estáveis da passagem periódica de delivery. São gravados em
// delivery.poll e no result map da operação de controle.
const (
	DeliveryPollWaitingApproval = "waiting_approval"
	DeliveryPollChecksPending   = "checks_pending"
	DeliveryPollChecksFailed    = "checks_failed"
	DeliveryPollChanged         = "changed"
	DeliveryPollAutoMerge       = "auto_merge_enabled"
	DeliveryPollReadyToMerge    = "ready_to_merge"
	DeliveryPollNeedsDecision   = "needs_decision"
	DeliveryPollMerged          = "merged"
	DeliveryPollClosed          = "closed"
	DeliveryPollError           = "error"
	DeliveryPollSkipped         = "skipped"
)

// DeliveryPollResult é o resultado de uma passagem leve de review/CI de uma run
// delivery.merge: manual ou delegated.
type DeliveryPollResult struct {
	TaskID           string             `json:"task_id,omitempty"`
	Result           string             `json:"result"`
	Reason           string             `json:"reason,omitempty"`
	RunStatus        string             `json:"status"`
	DeliveryStatus   string             `json:"delivery_status,omitempty"`
	PRURL            string             `json:"pr_url,omitempty"`
	NextPollAt       time.Time          `json:"next_poll_at,omitempty"`
	Merged           bool               `json:"merged,omitempty"`
	AutoMergeEnabled bool               `json:"auto_merge_enabled,omitempty"`
	Skipped          bool               `json:"skipped,omitempty"`
	DeliveryState    *DeliveryStateView `json:"delivery_state,omitempty"`
}

// NormalizeDeliveryPollMode normaliza delivery.merge para a passagem periódica.
// Vazio usa o default manual; auto e valores desconhecidos não são elegíveis.
func NormalizeDeliveryPollMode(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", MergeModeManual:
		return MergeModeManual
	case MergeModeDelegated:
		return MergeModeDelegated
	default:
		return ""
	}
}

// DeliveryPollEligible valida status/entrega de uma run para a passagem
// periódica em delivery.merge: manual ou delegated. Pausa global, drain, PAUSE e
// hold ficam a cargo do chamador, que tem acesso ao filesystem e à fonte.
func DeliveryPollEligible(run *RunState, mergeMode string) (bool, string) {
	if run == nil {
		return false, "run ausente"
	}
	if run.Status != "paused" {
		return false, fmt.Sprintf("run não está pausada (status %s)", run.Status)
	}
	if mergeMode != MergeModeManual && mergeMode != MergeModeDelegated {
		return false, fmt.Sprintf("delivery.merge %q não permite passagem periódica", mergeMode)
	}
	if !deliveryPollPRMode(run) {
		return false, "modo de entrega não é PR"
	}
	if strings.TrimSpace(run.PRURL) == "" {
		return false, "run sem PR"
	}
	if run.Delivery == nil {
		return false, "run sem estado de delivery"
	}
	switch mergeMode {
	case MergeModeManual:
		if IsActiveDeliveryStatus(run.Delivery.Status) {
			return true, ""
		}
		switch run.Delivery.Status {
		case DeliveryStatusAwaitingReview, DeliveryStatusWaitingCI, DeliveryStatusReadyToMerge,
			DeliveryStatusNeedsDecision, DeliveryStatusManualReview:
			return true, ""
		case DeliveryStatusMerged:
			if run.PRMerged {
				return true, ""
			}
			return false, "delivery.merged sem PRMerged"
		default:
			return false, fmt.Sprintf("delivery.status %q não permite passagem", run.Delivery.Status)
		}
	case MergeModeDelegated:
		if IsActiveDeliveryStatus(run.Delivery.Status) {
			return true, ""
		}
		switch run.Delivery.Status {
		case DeliveryStatusPRReview, DeliveryStatusAutoMergeEnabled,
			DeliveryStatusWaitingCI, DeliveryStatusNeedsDecision:
			return true, ""
		case DeliveryStatusMerged:
			if run.PRMerged {
				return true, ""
			}
			return false, "delivery.merged sem PRMerged"
		default:
			return false, fmt.Sprintf("delivery.status %q não permite passagem", run.Delivery.Status)
		}
	default:
		return false, fmt.Sprintf("delivery.merge %q não permite passagem periódica", mergeMode)
	}
}

// deliveryPollPRMode aceita o modo PR persistido ou o legado sem
// DeliveryMode, desde que kind/PRURL indiquem pull request.
func deliveryPollPRMode(run *RunState) bool {
	if run == nil {
		return false
	}
	if run.DeliveryMode == DeliveryModePR {
		return true
	}
	return run.DeliveryMode == "" && run.Delivery != nil &&
		run.Delivery.Kind == "pull_request" && strings.TrimSpace(run.PRURL) != ""
}

// PollDelivery executa uma passagem leve de review/CI para uma run
// delivery.merge: manual ou delegated. Não faz merge direto nem chama
// runPipeline, syncBaseIfNeeded ou ensureBaseInBranch: o sync preventivo de base
// fica restrito ao resume pesado. No modo manual apenas prReviewPass roda; no
// delegated o caminho atual (auto-merge nativo) permanece inalterado.
func (p *Pipeline) PollDelivery(ctx context.Context, runID string) (*DeliveryPollResult, error) {
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return nil, err
	}
	ctx = WithPauseSources(ctx, PauseSources{RunMarker: true, DrainFile: true})
	result := &DeliveryPollResult{
		TaskID:         run.Task.ExternalID,
		PRURL:          run.PRURL,
		RunStatus:      run.Status,
		DeliveryStatus: deliveryStatusOf(run),
	}
	mode := NormalizeDeliveryPollMode(p.Cfg.Delivery.Merge)
	if eligible, reason := DeliveryPollEligible(run, mode); !eligible {
		return skippedDeliveryPoll(result, reason), nil
	}
	if marker := filepath.Join(p.runDir(run), PauseMarker); fileExists(marker) {
		return skippedDeliveryPoll(result, "run com pausa manual (PAUSE)"), nil
	}
	if pause.Active(p.Cfg.DataDir()) {
		return skippedDeliveryPoll(result, "pausa global ativa"), nil
	}
	if draining.Active(p.Cfg.DataDir()) {
		return skippedDeliveryPoll(result, "daemon em drain"), nil
	}
	if source.HasLabel(run.Task.Labels, source.HoldLabel) {
		return skippedDeliveryPoll(result, "run com "+source.HoldLabel), nil
	}

	// Recuperação de crash entre recordPRMerged e a conclusão: a run já está
	// paused + merged + PRMerged; concluir sem consultar o PR novamente.
	if run.PRMerged && run.Delivery != nil && run.Delivery.Status == DeliveryStatusMerged {
		if err := p.finishDeliverySuccess(ctx, run, Options{}, "delivery_poll_recovery"); err != nil {
			p.fillDeliveryPollResult(result, run)
			result.Result = DeliveryPollError
			result.Reason = err.Error()
			p.emitDeliveryPollEvent(run, result)
			return nil, err
		}
		p.fillDeliveryPollResult(result, run)
		result.Result = DeliveryPollMerged
		result.Merged = true
		if strings.TrimSpace(result.Reason) == "" {
			result.Reason = "PR mergeado pelo host"
		}
		p.emitDeliveryPollEvent(run, result)
		return result, nil
	}

	ctx, envErr := p.prepareExecutionEnv(ctx, run)
	if envErr != nil {
		p.pauseRunForEnvFile(run, envErr)
		p.fillDeliveryPollResult(result, run)
		result.Result = DeliveryPollError
		result.Reason = envErr.Error()
		p.emitDeliveryPollEvent(run, result)
		return result, envErr
	}

	// Absorção de commits externos antes de qualquer correção, push ou merge
	// nesta passagem periódica. Worktree sujo adia sem tocar no worktree.
	if outcome, absorbErr := p.absorbExternalHead(ctx, run, nil, externalSyncPoll, nil); absorbErr != nil || outcome.Deferred {
		p.fillDeliveryPollResult(result, run)
		if mode == MergeModeManual {
			p.restoreManualReview(run)
		}
		result.Result = DeliveryPollChecksPending
		if absorbErr != nil {
			result.Reason = strings.TrimSpace(absorbErr.Error())
			if !errors.Is(absorbErr, ErrDeliveryPending) {
				result.Result = DeliveryPollError
				result.Reason = firstNonEmptyReason(result.Reason, absorbErr.Error())
				p.emitDeliveryPollEvent(run, result)
				return nil, absorbErr
			}
		} else {
			result.Reason = strings.TrimSpace(p.pendingForExternalOutcome(outcome, nil).Error())
		}
		p.fillDeliveryPollResult(result, run)
		if strings.TrimSpace(result.Reason) == "" {
			result.Reason = "absorção de commits externos pendente (dirty_worktree)"
		}
		p.emitDeliveryPollEvent(run, result)
		return result, nil
	}
	if mode == MergeModeManual {
		return p.pollManualDelivery(ctx, run, result)
	}

	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "aiw.delivery.poll"})
	out, passErr := p.delegatedPRPass(ctx, run, trace, 0, true, passPeriodic)
	trace.End(map[string]any{"run_id": run.ID, "result": out.Result}, passErr)

	if errors.Is(passErr, ErrPauseRequested) {
		p.fillDeliveryPollResult(result, run)
		return skippedDeliveryPoll(result, passErr.Error()), nil
	}
	if passErr != nil {
		p.fillDeliveryPollResult(result, run)
		if errors.Is(passErr, ErrDeliveryPending) && out.Result != "" && out.Result != DeliveryPollError {
			result.Result = out.Result
			result.Reason = firstNonEmptyReason(out.Reason, passErr.Error())
			p.emitDeliveryPollEvent(run, result)
			return result, nil
		}
		result.Result = DeliveryPollError
		result.Reason = firstNonEmptyReason(out.Reason, passErr.Error())
		p.emitDeliveryPollEvent(run, result)
		return nil, passErr
	}

	if out.Merged {
		if err := p.finishDeliverySuccess(ctx, run, Options{}, "delivery_poll"); err != nil {
			p.fillDeliveryPollResult(result, run)
			result.Result = DeliveryPollError
			result.Reason = err.Error()
			p.emitDeliveryPollEvent(run, result)
			return nil, err
		}
		p.fillDeliveryPollResult(result, run)
		result.Result = DeliveryPollMerged
		result.Merged = true
		result.Reason = firstNonEmptyReason(out.Reason, "PR mergeado pelo host")
		p.emitDeliveryPollEvent(run, result)
		return result, nil
	}

	p.fillDeliveryPollResult(result, run)
	if out.AutoMergeEnabled {
		result.AutoMergeEnabled = true
		result.Result = firstNonEmptyReason(out.Result, DeliveryPollAutoMerge)
		result.Reason = firstNonEmptyReason(out.Reason, "auto-merge armado")
	} else {
		result.Result = firstNonEmptyReason(out.Result, DeliveryPollChanged)
		result.Reason = firstNonEmptyReason(out.Reason, "passagem aplicada")
	}
	p.emitDeliveryPollEvent(run, result)
	return result, nil
}

// pollManualDelivery executa a passagem leve do modo manual: somente
// prReviewPass, sem auto-merge e sem merge. A classificação final usa o estado
// de repouso do ciclo (awaiting_review/ready_to_merge/waiting_ci/
// needs_decision), nunca manual_review em fluxo PR.
func (p *Pipeline) pollManualDelivery(ctx context.Context, run *RunState, result *DeliveryPollResult) (*DeliveryPollResult, error) {
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "aiw.delivery.poll"})
	out, passErr := p.prReviewPass(ctx, run, trace, 0, true, passPeriodic)
	traceResult := out.Result
	if out.Ready {
		traceResult = DeliveryPollReadyToMerge
	}
	trace.End(map[string]any{"run_id": run.ID, "result": traceResult}, passErr)

	if errors.Is(passErr, ErrPauseRequested) {
		p.fillDeliveryPollResult(result, run)
		return skippedDeliveryPoll(result, passErr.Error()), nil
	}
	if passErr != nil {
		p.applyManualRestingState(run, out, passErr)
		p.fillDeliveryPollResult(result, run)
		if errors.Is(passErr, ErrDeliveryPending) && out.Result != "" && out.Result != DeliveryPollError {
			result.Result = manualPollResult(out)
			result.Reason = firstNonEmptyReason(out.Reason, deliveryReason(run), passErr.Error())
			p.emitDeliveryPollEvent(run, result)
			return result, nil
		}
		result.Result = DeliveryPollError
		result.Reason = firstNonEmptyReason(out.Reason, passErr.Error())
		p.emitDeliveryPollEvent(run, result)
		return nil, passErr
	}

	if out.Merged {
		if _, err := p.recordPRMerged(ctx, run, out.Status); err != nil {
			p.fillDeliveryPollResult(result, run)
			result.Result = DeliveryPollError
			result.Reason = err.Error()
			p.emitDeliveryPollEvent(run, result)
			return nil, err
		}
		if err := p.finishDeliverySuccess(ctx, run, Options{}, "delivery_poll"); err != nil {
			p.fillDeliveryPollResult(result, run)
			result.Result = DeliveryPollError
			result.Reason = err.Error()
			p.emitDeliveryPollEvent(run, result)
			return nil, err
		}
		p.fillDeliveryPollResult(result, run)
		result.Result = DeliveryPollMerged
		result.Merged = true
		result.Reason = firstNonEmptyReason(out.Reason, "PR mergeado pelo host")
		p.emitDeliveryPollEvent(run, result)
		return result, nil
	}

	p.applyManualRestingState(run, out, nil)
	p.fillDeliveryPollResult(result, run)
	if out.Ready {
		result.Result = DeliveryPollReadyToMerge
		result.Reason = firstNonEmptyReason(out.Reason, "PR pronto para merge humano")
	} else if out.Result != "" {
		result.Result = manualPollResult(out)
		result.Reason = firstNonEmptyReason(out.Reason, "passagem aplicada")
	} else {
		result.Result = DeliveryPollChanged
		result.Reason = firstNonEmptyReason(out.Reason, "passagem aplicada")
	}
	p.emitDeliveryPollEvent(run, result)
	return result, nil
}

// applyManualRestingState classifica o resultado da passagem manual no estado
// de repouso correto do ciclo, emitindo transição somente quando necessário.
func (p *Pipeline) applyManualRestingState(run *RunState, out prPassOutcome, passErr error) {
	if run == nil {
		return
	}
	if run.PRMerged || (run.Delivery != nil && run.Delivery.Status == DeliveryStatusMerged) {
		return
	}
	raw := ""
	if run.Delivery != nil {
		raw = run.Delivery.Status
	}
	current := NormalizeDeliveryStatus(run)
	legacyManual := raw == DeliveryStatusManualReview && isPRDeliveryRun(run)
	needsDecisionAlias := legacyManual && current == DeliveryStatusNeedsDecision
	if needsDecisionAlias {
		reason := truncateReason(firstNonEmptyReason(out.Reason, errorReason(passErr), externalDecisionPendingReason, defaultNeedsDecisionReason), 120)
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:          DeliveryStatusNeedsDecision,
			Reason:          reason,
			DecisionBlocker: DecisionBlockerExternal,
		})
		return
	}

	if passErr != nil && !errors.Is(passErr, ErrDeliveryPending) {
		if legacyManual || current == "" || IsActiveDeliveryStatus(current) {
			p.transitionDeliveryState(run, DeliveryTransition{
				Status: DeliveryStatusAwaitingReview,
				Reason: truncateReason(firstNonEmptyReason(out.Reason, "falha na passagem periódica: "+passErr.Error()), 120),
			})
		}
		return
	}

	if current == DeliveryStatusNeedsDecision && out.Result == DeliveryPollNeedsDecision {
		return
	}
	if out.Result == DeliveryPollNeedsDecision {
		blocker := DecisionBlockerCI
		if run.Delivery != nil && run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0 {
			blocker = DecisionBlockerExternal
		}
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:          DeliveryStatusNeedsDecision,
			Reason:          truncateReason(firstNonEmptyReason(out.Reason, errorReason(passErr), defaultNeedsDecisionReason), 120),
			DecisionBlocker: blocker,
		})
		return
	}
	if out.Ready {
		p.transitionDeliveryState(run, DeliveryTransition{
			Status: DeliveryStatusReadyToMerge,
			Reason: firstNonEmptyReason(out.Reason, defaultReadyToMergeReason),
		})
		return
	}
	if legacyManual && out.Result == "" && current == DeliveryStatusAwaitingReview {
		p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusAwaitingReview, Reason: defaultAwaitingReviewReason})
		return
	}
	switch out.Result {
	case DeliveryPollWaitingApproval:
		p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusAwaitingReview, Reason: defaultAwaitingReviewReason})
	case DeliveryPollChecksPending:
		p.transitionDeliveryState(run, DeliveryTransition{
			Status: DeliveryStatusWaitingCI,
			Reason: firstNonEmptyReason(out.Reason, "aguardando checks do PR"),
		})
	case DeliveryPollChecksFailed:
		if current == DeliveryStatusAwaitingReview || current == DeliveryStatusNeedsDecision {
			if legacyManual {
				p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusAwaitingReview, Reason: defaultAwaitingReviewReason})
			}
			return
		}
		reason := truncateReason(firstNonEmptyReason(out.Reason, "check de CI falhou sem correção automática"), 120)
		if run.CIFix == nil {
			run.CIFix = &CIFixState{}
		}
		run.CIFix.LastError = reason
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:          DeliveryStatusNeedsDecision,
			Reason:          reason,
			DecisionBlocker: DecisionBlockerCI,
		})
	case DeliveryPollChanged:
		if current != DeliveryStatusWaitingCI {
			p.transitionDeliveryState(run, DeliveryTransition{
				Status: DeliveryStatusWaitingCI,
				Reason: firstNonEmptyReason(out.Reason, "aguardando CI e nova revisão do PR"),
			})
		}
	case DeliveryPollClosed:
		if legacyManual {
			p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusAwaitingReview, Reason: defaultAwaitingReviewReason})
		}
		return
	case DeliveryPollMerged:
		return
	default:
		if current == DeliveryStatusNeedsDecision {
			p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusAwaitingReview, Reason: defaultAwaitingReviewReason})
			return
		}
		if legacyManual || current == "" ||
			(current != DeliveryStatusAwaitingReview && current != DeliveryStatusWaitingCI &&
				current != DeliveryStatusReadyToMerge && current != DeliveryStatusNeedsDecision) {
			p.transitionDeliveryState(run, DeliveryTransition{
				Status: DeliveryStatusAwaitingReview,
				Reason: firstNonEmptyReason(out.Reason, defaultAwaitingReviewReason),
			})
		}
	}
}

func errorReason(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// manualPollResult traduz o resultado da passagem para o vocabulário do modo
// manual, onde "pronto" significa pronto para merge humano, nunca auto-merge.
func manualPollResult(out prPassOutcome) string {
	if out.Ready {
		return DeliveryPollReadyToMerge
	}
	if out.Result == DeliveryPollAutoMerge {
		return DeliveryPollReadyToMerge
	}
	return out.Result
}

// restoreManualReview mantém compatibilidade para chamadores antigos: em fluxo
// PR classifica para awaiting_review, nunca manual_review.
func (p *Pipeline) restoreManualReview(run *RunState) {
	if run == nil {
		return
	}
	if run.PRMerged || (run.Delivery != nil && run.Delivery.Status == DeliveryStatusMerged) {
		return
	}
	if p.delegatedMerge() {
		if run.Delivery != nil && run.Delivery.Status == DeliveryStatusPRReview {
			if run.Delivery.WorktreeInUse || run.Delivery.WorktreeReason != "" {
				run.Delivery.WorktreeInUse = false
				run.Delivery.WorktreeReason = ""
				p.save(run, p.runDir(run))
			}
			return
		}
		reason := defaultAwaitingReviewReason
		if run.Delivery != nil && strings.TrimSpace(run.Delivery.Reason) != "" {
			reason = run.Delivery.Reason
		}
		p.ensurePRReviewWithReason(run, reason)
		return
	}
	p.applyManualRestingState(run, prPassOutcome{}, nil)
}

func skippedDeliveryPoll(result *DeliveryPollResult, reason string) *DeliveryPollResult {
	result.Result = DeliveryPollSkipped
	result.Reason = reason
	result.Skipped = true
	result.Merged = false
	result.AutoMergeEnabled = false
	result.NextPollAt = time.Time{}
	return result
}

func deliveryStatusOf(run *RunState) string {
	if run == nil || run.Delivery == nil {
		return ""
	}
	if view := DeriveDeliveryStateView(run); view != nil && strings.TrimSpace(view.Status) != "" {
		return view.Status
	}
	return run.Delivery.Status
}

func deliveryReason(run *RunState) string {
	if run == nil || run.Delivery == nil {
		return ""
	}
	return strings.TrimSpace(run.Delivery.Reason)
}

func firstNonEmptyReason(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (p *Pipeline) fillDeliveryPollResult(result *DeliveryPollResult, run *RunState) {
	if result == nil || run == nil {
		return
	}
	result.RunStatus = run.Status
	result.DeliveryStatus = deliveryStatusOf(run)
	result.DeliveryState = DeriveDeliveryStateView(run)
	result.PRURL = run.PRURL
	result.NextPollAt = time.Time{}
	if run.Delivery != nil {
		result.NextPollAt = run.Delivery.NextPollAt
	}
}

func (p *Pipeline) emitDeliveryPollEvent(run *RunState, result *DeliveryPollResult) {
	if run == nil || result == nil || result.Skipped {
		return
	}
	meta := map[string]any{
		"result":          result.Result,
		"reason":          result.Reason,
		"run_id":          run.ID,
		"pr_url":          result.PRURL,
		"delivery_status": result.DeliveryStatus,
	}
	if !result.NextPollAt.IsZero() {
		meta["next_poll_at"] = result.NextPollAt.UTC().Format(time.RFC3339Nano)
	}
	appendEvent(p.runDir(run), "delivery.poll", meta)
}

// finishDeliverySuccess centraliza a conclusão de uma run com PR mergeado:
// validateCompletion, estágio deliver done, write-back/MarkDone, succeeded e
// limpeza de delivery.next_poll_at. Não atualiza o state.Store.
func (p *Pipeline) finishDeliverySuccess(ctx context.Context, run *RunState, opts Options, reason string) error {
	if run == nil {
		return errors.New("finishDeliverySuccess: run ausente")
	}
	if run.StackMismerged {
		return errors.New("conclusão recusada: PR de run empilhada foi mergeado na base errada (needs_input)")
	}
	if run.Status == "succeeded" && run.PRMerged {
		return nil
	}
	if run.PRMerged {
		p.reconcileStackAfterParentMerged(ctx, run, prStatus{})
	}
	if err := p.validateCompletion(run); err != nil {
		return err
	}
	run.Stage = "done"
	if stage := run.stage("deliver"); stage != nil {
		stage.Status = "done"
		stage.Error = ""
	}
	run.Error = ""
	if run.Delivery != nil {
		run.Delivery.NextPollAt = time.Time{}
	}
	if err := saveRun(run, p.runDir(run)); err != nil {
		return err
	}
	if err := p.writeBack(ctx, run, nil, opts); err != nil {
		return err
	}
	run.Status = "succeeded"
	run.Error = ""
	p.resetNetwork(run)
	if err := saveRun(run, p.runDir(run)); err != nil {
		return err
	}
	p.mirror(run)
	appendEvent(p.runDir(run), "run.succeeded", map[string]any{
		"branch": run.Branch,
		"pr_url": run.PRURL,
		"reason": reason,
	})
	return nil
}

func fileExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}
