package control

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

const maxBaseSyncAttempts = 3

func EnqueueBaseRecoveries(ctx context.Context, cfg *config.Config, store *state.Store, ops *OperationStore) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	runIDs := make([]string, 0)
	seen := map[string]bool{}
	for _, record := range state.LatestByID(store.All()) {
		if record.Status != "needs_input" || record.RunID == "" || seen[record.RunID] {
			continue
		}
		seen[record.RunID] = true
		runIDs = append(runIDs, record.RunID)
	}
	// Runs com marcador de pilha em needs_input pré-implementação também são
	// recuperadas mesmo que o TaskRecord ainda não esteja reconciliado.
	for _, run := range loadRunsSorted(cfg) {
		if run == nil || run.Status != "needs_input" || !pipeline.IsPreImplementationStage(run.Stage) {
			continue
		}
		if run.StackParent == nil && strings.TrimSpace(run.StackRetargetBase) == "" && !run.StackSyncPending {
			continue
		}
		if seen[run.ID] {
			continue
		}
		seen[run.ID] = true
		runIDs = append(runIDs, run.ID)
	}
	enqueued := 0
	for _, runID := range runIDs {
		if err := ctx.Err(); err != nil {
			return enqueued, err
		}
		run, err := pipeline.LoadRun(cfg, runID)
		if err != nil {
			continue
		}
		if run.Status != "needs_input" || !pipeline.IsPreImplementationStage(run.Stage) || run.Worktree == "" {
			continue
		}
		wt := &worktree.Worktree{
			Repo:       run.Repo,
			Path:       run.Worktree,
			Branch:     run.Branch,
			BaseCommit: run.BaseCommit,
			Remote:     worktree.NormalizeRemote(run.CodebaseRemote),
		}
		changed, err := wt.Changed(ctx)
		if err != nil || changed {
			continue
		}
		behind, target, err := wt.BaseBehind(ctx, run.BaseBranch)
		if err != nil {
			return enqueued, fmt.Errorf("verificando base da run %s: %w", run.ID, err)
		}
		if !behind {
			continue
		}
		if run.BaseSync != nil {
			if run.BaseSync.Status == "conflict" && run.BaseSync.ToCommit == target {
				continue
			}
			if run.BaseSync.Status == "failed" && run.BaseSync.Attempts >= maxBaseSyncAttempts &&
				(run.BaseSync.ToCommit == "" || run.BaseSync.ToCommit == target) {
				continue
			}
		}
		gate := runner.EvaluateDependencies(ctx, cfg, store, run)
		if gate.Blocked {
			outcome := runner.RecordBlockedResume(cfg, store, run, gate)
			slog.Warn("resume de recuperação bloqueado por dependências",
				"run_id", run.ID, "blocked_by", outcome.BlockedBy, "reason", outcome.Reason)
			continue
		}
		_, ok, err := ops.EnqueueIfIdle(ActionResume, run.ID, map[string]any{
			"sync_base":         true,
			"allow_needs_input": true,
		}, nil)
		if err != nil {
			return enqueued, fmt.Errorf("enfileirando recuperação da run %s: %w", run.ID, err)
		}
		if ok {
			enqueued++
		}
	}
	return enqueued, nil
}

// hasLiveOperationForRun verifica se existe operação viva (queued ou running)
// dona da run. Operações/leases remanescentes de processo encerrado são
// marcados como falha/interrompidos e liberados.
func hasLiveOperationForRun(ops *OperationStore, runID string, now time.Time) (bool, error) {
	if ops == nil || strings.TrimSpace(runID) == "" {
		return false, nil
	}
	operations, err := ops.List(0)
	if err != nil {
		return false, err
	}
	live := false
	for i := range operations {
		operation := operations[i]
		if operation.RunID != runID {
			continue
		}
		if operation.Status != StatusQueued && operation.Status != StatusRunning {
			continue
		}
		leaseExists := false
		leaseLive := false
		if ops.leases != nil {
			leaseExists, leaseLive = ops.leases.inspectLease(runID, now)
		}
		switch operation.Status {
		case StatusRunning:
			if leaseExists && leaseLive {
				live = true
				continue
			}
			reason := "operação interrompida (processo encerrado ou lease expirado)"
			if failErr := ops.FailOrphanOperation(operation.ID, reason); failErr != nil {
				return false, failErr
			}
		case StatusQueued:
			if leaseExists && !leaseLive {
				reason := "operação órfã com lease expirado/processo encerrado"
				if failErr := ops.FailOrphanOperation(operation.ID, reason); failErr != nil {
					return false, failErr
				}
				continue
			}
			live = true
		}
	}
	return live, nil
}

// RecoverOrphanActiveDeliveryStates transita runs paused em estados ativos do
// aiw sem operação/lease vivo para o repouso seguro do ciclo. Não toca no
// worktree nem em PendingDecision/Processed.
func RecoverOrphanActiveDeliveryStates(ctx context.Context, cfg *config.Config, store *state.Store, ops *OperationStore, now time.Time) (int, error) {
	if cfg == nil || ops == nil {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	recovered := 0
	for _, run := range loadRunsSorted(cfg) {
		if err := ctx.Err(); err != nil {
			return recovered, err
		}
		if run == nil || run.Status != "paused" || run.Delivery == nil {
			continue
		}
		status := strings.TrimSpace(run.Delivery.Status)
		if !pipeline.IsActiveDeliveryStatus(status) {
			continue
		}
		if run.Delivery.Kind == "local" || run.DeliveryMode == pipeline.DeliveryModeLocal {
			continue
		}
		if run.DeliveryMode != pipeline.DeliveryModePR && run.Delivery.Kind != "pull_request" && strings.TrimSpace(run.PRURL) == "" {
			continue
		}
		live, err := hasLiveOperationForRun(ops, run.ID, now)
		if err != nil {
			return recovered, err
		}
		if live {
			continue
		}
		// Libera lease remanescente de processo encerrado antes de adquirir o
		// lease exclusivo da recuperação.
		if ops.leases != nil {
			if exists, leaseLive := ops.leases.inspectLease(run.ID, now); exists && !leaseLive {
				ops.ReleaseLease(run.ID)
			}
		}
		acquired, err := ops.AcquireLease(run.ID)
		if err != nil || !acquired {
			continue
		}
		// Rechecagem sob lease: uma operação enfileirada entre a varredura e o
		// lease não pode ser sobrescrita.
		live, err = hasLiveOperationForRun(ops, run.ID, now)
		if err != nil {
			ops.ReleaseLease(run.ID)
			return recovered, err
		}
		if live {
			ops.ReleaseLease(run.ID)
			continue
		}
		changed, recErr := pipeline.RecoverOrphanDeliveryState(cfg, run.ID)
		ops.ReleaseLease(run.ID)
		if recErr != nil {
			return recovered, recErr
		}
		if changed {
			recovered++
		}
	}
	return recovered, nil
}

// EnqueueDecisionResumeRecoveries enfileira um resume único para runs pausadas
// com decision_resume em fase recuperável (pending_correction/validating). Fases
// bloqueadas exigem aiw resume explícito.
func EnqueueDecisionResumeRecoveries(ctx context.Context, cfg *config.Config, store *state.Store, ops *OperationStore) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if pause.Active(cfg.DataDir()) || draining.Active(cfg.DataDir()) {
		return 0, nil
	}
	enqueued := 0
	for _, run := range loadRunsSorted(cfg) {
		if err := ctx.Err(); err != nil {
			return enqueued, err
		}
		if run == nil || run.Status != "paused" || run.ExternalReview == nil || run.ExternalReview.DecisionResume == nil {
			continue
		}
		dr := run.ExternalReview.DecisionResume
		if dr.Phase != pipeline.DecisionResumePhasePendingCorrection && dr.Phase != pipeline.DecisionResumePhaseValidating {
			continue
		}
		_, ok, err := ops.EnqueueIfIdle(ActionResume, run.ID, map[string]any{"decision_resume": true}, nil)
		if err != nil {
			return enqueued, fmt.Errorf("enfileirando recuperação de decision_resume da run %s: %w", run.ID, err)
		}
		if ok {
			enqueued++
		}
	}
	return enqueued, nil
}

// EnqueueNetworkRecoveries enfileira resumes para runs em waiting_network cujo
// NextRetryAt já venceu, emitindo network.restored. Runs adiantadas continuam
// aguardando o próximo tick.
func EnqueueNetworkRecoveries(ctx context.Context, cfg *config.Config, store *state.Store, ops *OperationStore, now time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	enqueued := 0
	for _, record := range state.LatestByID(store.All()) {
		if record.Status != "waiting_network" || record.RunID == "" {
			continue
		}
		run, err := pipeline.LoadRun(cfg, record.RunID)
		if err != nil {
			continue
		}
		if run.Status != "waiting_network" || run.Network == nil {
			continue
		}
		if !run.Network.NextRetryAt.IsZero() && run.Network.NextRetryAt.After(now) {
			continue
		}
		gate := runner.EvaluateDependencies(ctx, cfg, store, run)
		if gate.Blocked {
			outcome := runner.RecordBlockedResume(cfg, store, run, gate)
			slog.Warn("resume de recuperação de rede bloqueado por dependências",
				"run_id", run.ID, "blocked_by", outcome.BlockedBy, "reason", outcome.Reason)
			continue
		}
		_, ok, err := ops.EnqueueIfIdle(ActionResume, run.ID, map[string]any{"network_recovery": true}, nil)
		if err != nil {
			return enqueued, fmt.Errorf("enfileirando recuperação de rede da run %s: %w", run.ID, err)
		}
		if !ok {
			continue
		}
		pipeline.AppendRunEvent(cfg, run.ID, "network.restored", map[string]any{
			"operation":     run.Network.Operation,
			"error":         run.Network.LastError,
			"attempt":       run.Network.Attempts,
			"run_id":        run.ID,
			"next_retry_at": run.Network.NextRetryAt.Format(time.RFC3339Nano),
		})
		enqueued++
	}
	return enqueued, nil
}
