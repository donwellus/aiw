package pipeline

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/source"
)

// Resultados e evento estáveis da varredura de reconciliação de PR mergeado.
// São independentes dos resultados da passagem periódica de review/CI.
const (
	DeliveryReconcileOpen   = "open"
	DeliveryReconcileClosed = "closed"
	DeliveryReconcileOther  = "other"
	DeliveryReconcileEvent  = "delivery.reconcile"
)

// NormalizeDeliveryReconcileMode normaliza delivery.merge para a varredura
// leve de reconciliação de PR mergeado. Vazio usa o default manual; auto é
// aceito; valores desconhecidos não são elegíveis.
func NormalizeDeliveryReconcileMode(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", MergeModeManual:
		return MergeModeManual
	case MergeModeDelegated:
		return MergeModeDelegated
	case MergeModeAuto:
		return MergeModeAuto
	default:
		return ""
	}
}

// DeliveryReconcileEligible valida se uma run pausada com PR conhecido deve ser
// reconciliada pela varredura de PR mergeado. Recebe o modo já normalizado
// (manual, delegated ou auto). Ficam fora da varredura runs não pausadas
// (incluindo needs_input), entrega que não seja PR e, em manual/delegated, os
// estados já cobertos pela passagem periódica existente. Em auto não há
// passagem periódica, então toda run pausada com PR conhecido é elegível,
// independentemente de delivery.status. Os gates (pausa global, drain, PAUSE e
// hold) ficam a cargo do chamador.
func DeliveryReconcileEligible(run *RunState, mergeMode string) (bool, string) {
	if run == nil {
		return false, "run ausente"
	}
	if run.Status != "paused" {
		return false, "run não está pausada (status " + run.Status + ")"
	}
	if mergeMode != MergeModeManual && mergeMode != MergeModeDelegated && mergeMode != MergeModeAuto {
		return false, "delivery.merge " + mergeMode + " não permite reconciliação"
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
	if mergeMode != MergeModeAuto {
		if eligible, _ := DeliveryPollEligible(run, mergeMode); eligible {
			return false, "estado já coberto pela passagem periódica"
		}
	}
	return true, ""
}

// ReconcileMergedPR consulta somente o estado do PR pelo provider e, quando o
// host já o mergeou, executa o caminho terminal existente
// (recordPRMerged -> finishDeliverySuccess). Não chama engine, prReviewPass,
// delegatedPRPass, remediação de CI, merge/push nem altera o worktree, e não
// grava delivery.next_poll_at antes ou durante a consulta.
func (p *Pipeline) ReconcileMergedPR(ctx context.Context, runID string) (*DeliveryPollResult, error) {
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
	mode := NormalizeDeliveryReconcileMode(p.Cfg.Delivery.Merge)
	if eligible, reason := DeliveryReconcileEligible(run, mode); !eligible {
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

	status, err := p.checkProvider().Checks(ctx, run)
	if err != nil {
		p.fillDeliveryPollResult(result, run)
		result.Result = DeliveryPollError
		result.Reason = err.Error()
		p.emitDeliveryReconcileEvent(run, result, "")
		return result, err
	}
	state := strings.ToUpper(strings.TrimSpace(status.State))
	switch state {
	case "MERGED":
		if _, err := p.recordPRMerged(ctx, run, status); err != nil {
			p.fillDeliveryPollResult(result, run)
			result.Result = DeliveryPollError
			result.Reason = err.Error()
			p.emitDeliveryReconcileEvent(run, result, state)
			return result, err
		}
		if err := p.finishDeliverySuccess(ctx, run, Options{}, "delivery_reconcile"); err != nil {
			p.fillDeliveryPollResult(result, run)
			result.Result = DeliveryPollError
			result.Reason = err.Error()
			p.emitDeliveryReconcileEvent(run, result, state)
			return result, err
		}
		p.fillDeliveryPollResult(result, run)
		result.Result = DeliveryPollMerged
		result.Merged = true
		result.Reason = "PR mergeado pelo host"
		p.emitDeliveryReconcileEvent(run, result, state)
		return result, nil
	case "OPEN":
		p.fillDeliveryPollResult(result, run)
		result.Result = DeliveryReconcileOpen
		result.Reason = "PR aberto (OPEN)"
		result.Skipped = false
		result.Merged = false
		p.emitDeliveryReconcileEvent(run, result, state)
		return result, nil
	case "CLOSED":
		p.fillDeliveryPollResult(result, run)
		result.Result = DeliveryReconcileClosed
		result.Reason = "PR fechado sem merge (CLOSED)"
		result.Skipped = false
		result.Merged = false
		p.emitDeliveryReconcileEvent(run, result, state)
		return result, nil
	default:
		p.fillDeliveryPollResult(result, run)
		result.Result = DeliveryReconcileOther
		result.Reason = "PR em estado " + state
		result.Skipped = false
		result.Merged = false
		p.emitDeliveryReconcileEvent(run, result, state)
		return result, nil
	}
}

// emitDeliveryReconcileEvent registra o resultado da consulta de reconciliação
// em delivery.reconcile. Skips de gate/elegibilidade não emitem evento.
func (p *Pipeline) emitDeliveryReconcileEvent(run *RunState, result *DeliveryPollResult, providerState string) {
	if run == nil || result == nil || result.Skipped {
		return
	}
	appendEvent(p.runDir(run), DeliveryReconcileEvent, map[string]any{
		"run_id":          run.ID,
		"pr_url":          result.PRURL,
		"state":           providerState,
		"result":          result.Result,
		"reason":          result.Reason,
		"delivery_status": result.DeliveryStatus,
	})
}
