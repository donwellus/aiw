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
	DeliveryPollMerged          = "merged"
	DeliveryPollClosed          = "closed"
	DeliveryPollError           = "error"
	DeliveryPollSkipped         = "skipped"
)

// DeliveryPollResult é o resultado de uma passagem leve de review/CI de uma run
// delivery.merge: manual ou delegated.
type DeliveryPollResult struct {
	TaskID           string    `json:"task_id,omitempty"`
	Result           string    `json:"result"`
	Reason           string    `json:"reason,omitempty"`
	RunStatus        string    `json:"status"`
	DeliveryStatus   string    `json:"delivery_status,omitempty"`
	PRURL            string    `json:"pr_url,omitempty"`
	NextPollAt       time.Time `json:"next_poll_at,omitempty"`
	Merged           bool      `json:"merged,omitempty"`
	AutoMergeEnabled bool      `json:"auto_merge_enabled,omitempty"`
	Skipped          bool      `json:"skipped,omitempty"`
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
		switch run.Delivery.Status {
		case DeliveryStatusManualReview:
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
		switch run.Delivery.Status {
		case DeliveryStatusPRReview, DeliveryStatusAutoMergeEnabled:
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
// prReviewPass, sem auto-merge e sem merge. Toda saída que não conclui restaura
// delivery.status=manual_review para manter a run elegível ao próximo tick.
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
		p.restoreManualReview(run)
		p.fillDeliveryPollResult(result, run)
		if errors.Is(passErr, ErrDeliveryPending) && out.Result != "" && out.Result != DeliveryPollError {
			result.Result = manualPollResult(out)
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

	p.restoreManualReview(run)
	p.fillDeliveryPollResult(result, run)
	if out.Ready {
		result.Result = DeliveryPollReadyToMerge
		result.Reason = firstNonEmptyReason(out.Reason, "PR pronto para merge humano")
	} else if out.Result != "" {
		result.Result = out.Result
		result.Reason = firstNonEmptyReason(out.Reason, "passagem aplicada")
	} else {
		result.Result = DeliveryPollChanged
		result.Reason = firstNonEmptyReason(out.Reason, "passagem aplicada")
	}
	p.emitDeliveryPollEvent(run, result)
	return result, nil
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

// restoreManualReview devolve a run de estados transitórios da passagem
// (resolving_conflict/remediating) para manual_review. Não toca em runs já
// mergeadas ou concluídas.
func (p *Pipeline) restoreManualReview(run *RunState) {
	if run == nil {
		return
	}
	if run.PRMerged || (run.Delivery != nil && run.Delivery.Status == DeliveryStatusMerged) {
		return
	}
	if run.Delivery != nil && run.Delivery.Status == DeliveryStatusManualReview {
		return
	}
	p.markPRReview(run)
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
	return run.Delivery.Status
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
