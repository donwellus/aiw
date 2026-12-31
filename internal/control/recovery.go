package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/process"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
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
			leaseExists, leaseLive = ops.leases.inspectLease(leaseKey(&operation), now)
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
			ops.ReleaseLeaseIfDead(leaseKey(&operation), now)
		case StatusQueued:
			if leaseExists && !leaseLive {
				reason := "operação órfã com lease expirado/processo encerrado"
				if failErr := ops.FailOrphanOperation(operation.ID, reason); failErr != nil {
					return false, failErr
				}
				ops.ReleaseLeaseIfDead(leaseKey(&operation), now)
				continue
			}
			live = true
		}
	}
	return live, nil
}

// RecoveryResult resume as transições efetivas de uma recuperação de órfãos.
type RecoveryResult struct {
	OperationsFailed   int
	LeasesReleased     int
	ClaimsReleased     int
	RunsRecovered      int
	OperationsEnqueued int
}

var errRecoveryNotEligible = errors.New("run inelegível para retomada automática de recuperação")

func runExists(cfg *config.Config, runID string) bool {
	if cfg == nil || strings.TrimSpace(runID) == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(cfg.RunsDir(), runID, "run.json"))
	return err == nil
}

func orphanOperationReason(ops *OperationStore, key string, leaseExists bool) (string, int) {
	pid := 0
	if leaseExists && ops != nil && ops.leases != nil {
		path, err := ops.leases.path(key)
		if err == nil {
			if meta, ok := ops.leases.metadataAt(path); ok {
				pid = meta.PID
				if meta.PID > 0 && !process.Alive(meta.PID) {
					return fmt.Sprintf("operação interrompida: processo encerrado (pid %d)", meta.PID), pid
				}
			}
		}
		return "operação interrompida: lease expirado (TTL)", pid
	}
	return "operação interrompida (processo encerrado ou lease expirado)", pid
}

func recoverOrphanOperations(ctx context.Context, cfg *config.Config, ops *OperationStore, now time.Time) (int, map[string]bool, error) {
	interrupted := map[string]bool{}
	if ops == nil {
		return 0, interrupted, nil
	}
	operations, err := ops.List(0)
	if err != nil {
		return 0, interrupted, err
	}
	failed := 0
	for i := range operations {
		if err := ctx.Err(); err != nil {
			return failed, interrupted, err
		}
		operation := operations[i]
		if operation.Status != StatusQueued && operation.Status != StatusRunning {
			continue
		}
		key := leaseKey(&operation)
		exists, live := false, false
		if ops.leases != nil {
			exists, live = ops.leases.inspectLease(key, now)
		}
		orphan := false
		switch operation.Status {
		case StatusRunning:
			orphan = !exists || !live
		case StatusQueued:
			orphan = exists && !live
		}
		if !orphan {
			continue
		}
		reason, pid := orphanOperationReason(ops, key, exists)
		if err := ops.FailOrphanOperation(operation.ID, reason); err != nil {
			return failed, interrupted, fmt.Errorf("falhando operação órfã %s: %w", operation.ID, err)
		}
		if exists {
			ops.ReleaseLeaseIfDead(key, now)
		}
		updated, err := ops.Get(operation.ID)
		if err != nil || updated.Status != StatusFailed || updated.Result["orphan"] != true {
			continue
		}
		failed++
		if operation.RunID != "" {
			interrupted[operation.RunID] = true
		}
		if operation.RunID != "" && runExists(cfg, operation.RunID) {
			meta := map[string]any{
				"operation_id": operation.ID,
				"action":       operation.Action,
				"run_id":       operation.RunID,
				"status":       StatusFailed,
				"result":       "orphan",
				"reason":       reason,
			}
			if pid > 0 {
				meta["pid"] = pid
			}
			pipeline.AppendRunEvent(cfg, operation.RunID, "control.operation.recovered", meta)
		}
	}
	return failed, interrupted, nil
}

func recoverOrphanLeases(cfg *config.Config, ops *OperationStore, now time.Time, interrupted map[string]bool) int {
	if ops == nil || ops.leases == nil {
		return 0
	}
	released := ops.leases.pruneOrphansDetailed(now)
	for _, item := range released {
		if item.key != "" {
			interrupted[item.key] = true
		}
		if item.key != "" && runExists(cfg, item.key) {
			meta := map[string]any{
				"run_id": item.key,
				"reason": item.reason,
			}
			if item.pid > 0 {
				meta["pid"] = item.pid
			}
			pipeline.AppendRunEvent(cfg, item.key, "control.lease.recovered", meta)
		}
	}
	return len(released)
}

func recoverOrphanClaims(cfg *config.Config, store *state.Store, now time.Time, interrupted map[string]bool) ([]state.ClaimInfo, int, error) {
	if store == nil {
		return nil, 0, nil
	}
	ttl := time.Duration(0)
	if cfg != nil {
		ttl = cfg.Defaults.ClaimTTL.Std()
	}
	removed, err := store.ReleaseOrphanClaims(now, ttl)
	if err != nil {
		return nil, 0, err
	}
	for _, info := range removed {
		if info.RunID != "" {
			interrupted[info.RunID] = true
		}
		if info.RunID != "" && runExists(cfg, info.RunID) {
			reason := "ttl_expirado"
			if info.PID > 0 && !process.Alive(info.PID) {
				reason = "pid_morto"
			}
			meta := map[string]any{
				"claim_source": info.Source,
				"claim_id":     info.ID,
				"key":          info.Key,
				"run_id":       info.RunID,
				"pid":          info.PID,
				"reason":       reason,
			}
			pipeline.AppendRunEvent(cfg, info.RunID, "control.claim.recovered", meta)
		}
	}
	return removed, len(removed), nil
}

func recoveryRunCandidate(run *pipeline.RunState, interrupted map[string]bool) bool {
	if run == nil {
		return false
	}
	switch run.Status {
	case "succeeded", "failed", "canceled", "needs_input", "waiting_network":
		return false
	case "running":
		return true
	case "paused":
		if run.Delivery == nil || !isPRDeliveryRun(run) {
			return false
		}
		status := strings.TrimSpace(run.Delivery.Status)
		if pipeline.IsActiveDeliveryStatus(status) {
			return true
		}
		if interrupted[run.ID] && (status == pipeline.DeliveryStatusWaitingCI || status == pipeline.DeliveryStatusAutoMergeEnabled) {
			return true
		}
	}
	return false
}

func isPRDeliveryRun(run *pipeline.RunState) bool {
	if run == nil {
		return false
	}
	if run.DeliveryMode == pipeline.DeliveryModeLocal || (run.Delivery != nil && run.Delivery.Kind == "local") {
		return false
	}
	if run.DeliveryMode == pipeline.DeliveryModePR {
		return true
	}
	if run.Delivery != nil && run.Delivery.Kind == "pull_request" {
		return true
	}
	return run.DeliveryMode == "" && strings.TrimSpace(run.PRURL) != ""
}

func reconcilePausedTaskRecord(cfg *config.Config, store *state.Store, runID string) error {
	if cfg == nil || store == nil || strings.TrimSpace(runID) == "" {
		return nil
	}
	run, err := pipeline.LoadRun(cfg, runID)
	if err != nil || run == nil || run.Status != "paused" {
		return nil
	}
	record, ok := store.FindByRunID(runID)
	if !ok {
		return nil
	}
	if record.Status != "running" && record.Status != "pr_open" {
		return nil
	}
	record.Status = "paused"
	return store.Put(record)
}

func recoveryGateAllows(ctx context.Context, cfg *config.Config, store *state.Store, run *pipeline.RunState) bool {
	if cfg == nil || run == nil || run.Status != "paused" {
		return false
	}
	switch run.Status {
	case "succeeded", "failed", "canceled", "needs_input", "waiting_network":
		return false
	}
	if pause.Active(cfg.DataDir()) || draining.Active(cfg.DataDir()) {
		return false
	}
	if deliveryPollPaused(cfg, run.ID) {
		return false
	}
	if source.HasLabel(run.Task.Labels, source.HoldLabel) {
		return false
	}
	gate := runner.EvaluateDependencies(ctx, cfg, store, run)
	if gate.Blocked || gate.Held {
		return false
	}
	if deliveryPollHoldInSource(ctx, cfg, run) {
		return false
	}
	return true
}

func recoveryResumePrepare(ctx context.Context, cfg *config.Config, runID string) func() error {
	return func() error {
		current, err := pipeline.LoadRun(cfg, runID)
		if err != nil {
			return err
		}
		if current.Status != "paused" {
			return errRecoveryNotEligible
		}
		if pause.Active(cfg.DataDir()) || draining.Active(cfg.DataDir()) {
			return errRecoveryNotEligible
		}
		if deliveryPollPaused(cfg, current.ID) {
			return errRecoveryNotEligible
		}
		if source.HasLabel(current.Task.Labels, source.HoldLabel) {
			return errRecoveryNotEligible
		}
		if deliveryPollHoldInSource(ctx, cfg, current) {
			return errRecoveryNotEligible
		}
		return nil
	}
}

func enqueueRecoveryFollowUp(ctx context.Context, cfg *config.Config, store *state.Store, ops *OperationStore, runID string, now time.Time) (int, error) {
	if cfg == nil || ops == nil || strings.TrimSpace(runID) == "" {
		return 0, nil
	}
	run, err := pipeline.LoadRun(cfg, runID)
	if err != nil || run == nil || run.Status != "paused" {
		return 0, nil
	}
	if !recoveryGateAllows(ctx, cfg, store, run) {
		return 0, nil
	}
	pollMode := pipeline.NormalizeDeliveryPollMode(cfg.Delivery.Merge)
	reconcileMode := pipeline.NormalizeDeliveryReconcileMode(cfg.Delivery.Merge)
	interval := cfg.Delivery.PollIntervalValue()
	knownMerged := run.PRMerged || (run.Delivery != nil && run.Delivery.Status == pipeline.DeliveryStatusMerged)
	hasPR := isPRDeliveryRun(run) && run.Delivery != nil
	recoveredActiveAuto := pollMode == "" && hasPR && !knownMerged

	action := ActionResume
	args := map[string]any{"recovery": true}
	prepare := recoveryResumePrepare(ctx, cfg, runID)
	pollSelected := false

	if pollMode != "" && interval > 0 {
		if eligible, _ := pipeline.DeliveryPollEligible(run, pollMode); eligible {
			action = ActionDeliveryPoll
			args = nil
			next := now.Add(interval).UTC()
			prepare = func() error {
				current, err := pipeline.LoadRun(cfg, runID)
				if err != nil {
					return err
				}
				if pause.Active(cfg.DataDir()) || draining.Active(cfg.DataDir()) {
					return errRecoveryNotEligible
				}
				if eligible, _ := pipeline.DeliveryPollEligible(current, pollMode); !eligible {
					return errRecoveryNotEligible
				}
				if deliveryPollPaused(cfg, current.ID) {
					return errRecoveryNotEligible
				}
				if source.HasLabel(current.Task.Labels, source.HoldLabel) {
					return errRecoveryNotEligible
				}
				if deliveryPollHoldInSource(ctx, cfg, current) {
					return errRecoveryNotEligible
				}
				if current.Delivery == nil {
					return errRecoveryNotEligible
				}
				current.Delivery.NextPollAt = next
				return pipeline.SaveRun(cfg, current)
			}
			pollSelected = true
		}
	}
	if !pollSelected && !recoveredActiveAuto && reconcileMode != "" {
		if eligible, _ := pipeline.DeliveryReconcileEligible(run, reconcileMode); eligible {
			action = ActionDeliveryPoll
			args = deliveryReconcileArgs()
			prepare = func() error {
				current, err := pipeline.LoadRun(cfg, runID)
				if err != nil {
					return err
				}
				if pause.Active(cfg.DataDir()) || draining.Active(cfg.DataDir()) {
					return errRecoveryNotEligible
				}
				if pollMode != "" {
					if eligible, _ := pipeline.DeliveryPollEligible(current, pollMode); eligible {
						return errRecoveryNotEligible
					}
				}
				if eligible, _ := pipeline.DeliveryReconcileEligible(current, reconcileMode); !eligible {
					return errRecoveryNotEligible
				}
				if deliveryPollPaused(cfg, current.ID) {
					return errRecoveryNotEligible
				}
				if source.HasLabel(current.Task.Labels, source.HoldLabel) {
					return errRecoveryNotEligible
				}
				if deliveryPollHoldInSource(ctx, cfg, current) {
					return errRecoveryNotEligible
				}
				return nil
			}
		}
	}

	_, ok, err := ops.EnqueueIfIdle(action, runID, args, prepare)
	if err != nil {
		if errors.Is(err, errRecoveryNotEligible) || errors.Is(err, errDeliveryPollNotEligible) {
			return 0, nil
		}
		return 0, err
	}
	if ok {
		return 1, nil
	}
	return 0, nil
}

func recoverRunUnderLease(
	ctx context.Context,
	cfg *config.Config,
	store *state.Store,
	ops *OperationStore,
	runID string,
	now time.Time,
	interrupted bool,
) (bool, error) {
	acquired, err := ops.AcquireLease(runID)
	if err != nil || !acquired {
		return false, nil
	}
	defer ops.ReleaseLease(runID)
	live, err := hasLiveOperationForRun(ops, runID, now)
	if err != nil {
		return false, err
	}
	if live {
		return false, nil
	}
	if store != nil {
		if _, exists, claimLive := store.InspectClaimByRunID(runID, now, cfg.Defaults.ClaimTTL.Std()); exists && claimLive {
			return false, nil
		}
	}
	res, err := pipeline.RecoverInterruptedRun(cfg, runID, interrupted)
	if err != nil {
		return false, err
	}
	return res.Changed, nil
}

func recoverOrphanRuns(
	ctx context.Context,
	cfg *config.Config,
	store *state.Store,
	ops *OperationStore,
	now time.Time,
	interrupted map[string]bool,
	claims []state.ClaimInfo,
) (int, int, error) {
	recovered, enqueued := 0, 0
	for _, run := range loadRunsSorted(cfg) {
		if err := ctx.Err(); err != nil {
			return recovered, enqueued, err
		}
		if !recoveryRunCandidate(run, interrupted) {
			continue
		}
		live, err := hasLiveOperationForRun(ops, run.ID, now)
		if err != nil {
			return recovered, enqueued, err
		}
		if live {
			continue
		}
		if store != nil {
			if _, exists, claimLive := store.InspectClaimByRunID(run.ID, now, cfg.Defaults.ClaimTTL.Std()); exists && claimLive {
				continue
			}
		}
		if ops.leases != nil {
			if exists, leaseLive := ops.leases.inspectLease(run.ID, now); exists {
				if leaseLive {
					continue
				}
				ops.ReleaseLeaseIfDead(run.ID, now)
			}
		}
		changed, err := recoverRunUnderLease(ctx, cfg, store, ops, run.ID, now, interrupted[run.ID])
		if err != nil {
			return recovered, enqueued, err
		}
		if !changed {
			continue
		}
		recovered++
		if err := reconcilePausedTaskRecord(cfg, store, run.ID); err != nil {
			return recovered, enqueued, err
		}
		count, err := enqueueRecoveryFollowUp(ctx, cfg, store, ops, run.ID, now)
		if err != nil {
			return recovered, enqueued, err
		}
		enqueued += count
	}
	for _, info := range claims {
		if err := ctx.Err(); err != nil {
			return recovered, enqueued, err
		}
		if info.RunID == "" {
			continue
		}
		if err := reconcilePausedTaskRecord(cfg, store, info.RunID); err != nil {
			return recovered, enqueued, err
		}
	}
	return recovered, enqueued, nil
}

// RecoverOrphanState detecta e recupera operações, leases, claims e runs
// órfãos de processo comprovadamente morto ou lease/claim vencido pelo TTL,
// normaliza runs interrompidas sem chamar engine nem tocar no worktree e
// enfileira a retomada/verificação adequada respeitando os gates. É idempotente.
func RecoverOrphanState(ctx context.Context, cfg *config.Config, store *state.Store, ops *OperationStore, now time.Time) (RecoveryResult, error) {
	var res RecoveryResult
	if cfg == nil || ops == nil {
		return res, nil
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	interrupted := map[string]bool{}
	failed, interruptedOps, err := recoverOrphanOperations(ctx, cfg, ops, now)
	res.OperationsFailed += failed
	for runID := range interruptedOps {
		interrupted[runID] = true
	}
	if err != nil {
		return res, err
	}
	res.LeasesReleased += recoverOrphanLeases(cfg, ops, now, interrupted)
	claims, releasedClaims, err := recoverOrphanClaims(cfg, store, now, interrupted)
	res.ClaimsReleased += releasedClaims
	if err != nil {
		return res, err
	}
	recovered, enqueued, err := recoverOrphanRuns(ctx, cfg, store, ops, now, interrupted, claims)
	res.RunsRecovered += recovered
	res.OperationsEnqueued += enqueued
	if err != nil {
		return res, err
	}
	return res, nil
}

// RecoverOrphanActiveDeliveryStates mantém a assinatura histórica e delega ao
// fluxo completo de recuperação de órfãos, devolvendo o número de runs
// normalizadas nesta passagem.
func RecoverOrphanActiveDeliveryStates(ctx context.Context, cfg *config.Config, store *state.Store, ops *OperationStore, now time.Time) (int, error) {
	res, err := RecoverOrphanState(ctx, cfg, store, ops, now)
	return res.RunsRecovered, err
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
