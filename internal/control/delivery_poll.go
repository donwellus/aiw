package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/sources"
	"github.com/donwellus/aiw/internal/state"
)

// errDeliveryPollNotEligible é a sentinela interna usada pelo prepare do
// EnqueueIfIdle quando a run deixou de ser elegível entre a varredura e o
// enfileiramento. É tratada como skip silencioso.
var errDeliveryPollNotEligible = errors.New("run inelegível para passagem de delivery")

const (
	argDeliveryReconcile      = "reconcile"
	deliveryReconcileMergedPR = "merged_pr"
)

func deliveryReconcileArgs() map[string]any {
	return map[string]any{argDeliveryReconcile: deliveryReconcileMergedPR}
}

func isDeliveryReconcileOperation(operation *Operation) bool {
	if operation == nil || operation.Args == nil {
		return false
	}
	mode, _ := operation.Args[argDeliveryReconcile].(string)
	return mode == deliveryReconcileMergedPR
}

// EnqueueDeliveryPolls enfileira no máximo uma passagem de delivery por run
// manual ou delegated elegível, incluindo a reconciliação leve de PR já
// mergeado em runs pausadas fora dos estados da passagem periódica. Em auto
// somente a reconciliação é enfileirada: não há passagem periódica, auto-merge
// de PR OPEN nem recuperação de órfãos no tick. O next_poll_at é gravado
// somente no prepare da passagem periódica, sob o lease da run e antes de a
// operação ficar visível ao executor; a reconciliação não grava nem altera
// next_poll_at.
func EnqueueDeliveryPolls(
	ctx context.Context,
	cfg *config.Config,
	store *state.Store,
	ops *OperationStore,
	now time.Time,
) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	interval := cfg.Delivery.PollIntervalValue()
	if interval <= 0 {
		return 0, nil
	}
	if pause.Active(cfg.DataDir()) || draining.Active(cfg.DataDir()) {
		return 0, nil
	}
	pollMode := pipeline.NormalizeDeliveryPollMode(cfg.Delivery.Merge)
	reconcileMode := pipeline.NormalizeDeliveryReconcileMode(cfg.Delivery.Merge)
	if pollMode == "" && reconcileMode == "" {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	enqueued := 0
	if pollMode != "" {
		recovery, err := RecoverOrphanState(ctx, cfg, store, ops, now)
		if err != nil {
			return 0, err
		}
		enqueued += recovery.OperationsEnqueued
	}
	next := now.Add(interval).UTC()

	var firstErr error
	for _, record := range state.LatestByID(store.All()) {
		if err := ctx.Err(); err != nil {
			return enqueued, err
		}
		if record.Status != "paused" || record.RunID == "" {
			continue
		}
		run, err := pipeline.LoadRun(cfg, record.RunID)
		if err != nil {
			continue
		}
		pollEligible := false
		if pollMode != "" {
			pollEligible, _ = pipeline.DeliveryPollEligible(run, pollMode)
		}
		reconcileEligible := false
		if !pollEligible {
			reconcileEligible, _ = pipeline.DeliveryReconcileEligible(run, reconcileMode)
		}
		if !pollEligible && !reconcileEligible {
			continue
		}
		if deliveryPollPaused(cfg, run.ID) {
			continue
		}
		if source.HasLabel(run.Task.Labels, source.HoldLabel) {
			continue
		}
		// Hold aplicado depois da criação da run: best-effort. Falha de
		// open/fetch usa somente o cache e não interrompe o tick.
		if deliveryPollHoldInSource(ctx, cfg, run) {
			continue
		}
		if reconcileEligible {
			_, ok, err := ops.EnqueueIfIdle(ActionDeliveryPoll, run.ID, deliveryReconcileArgs(), func() error {
				current, err := pipeline.LoadRun(cfg, run.ID)
				if err != nil {
					return err
				}
				if pause.Active(cfg.DataDir()) || draining.Active(cfg.DataDir()) {
					return errDeliveryPollNotEligible
				}
				if pollMode != "" {
					if eligible, _ := pipeline.DeliveryPollEligible(current, pollMode); eligible {
						return errDeliveryPollNotEligible
					}
				}
				if eligible, _ := pipeline.DeliveryReconcileEligible(current, reconcileMode); !eligible {
					return errDeliveryPollNotEligible
				}
				if deliveryPollPaused(cfg, current.ID) {
					return errDeliveryPollNotEligible
				}
				if source.HasLabel(current.Task.Labels, source.HoldLabel) {
					return errDeliveryPollNotEligible
				}
				if deliveryPollHoldInSource(ctx, cfg, current) {
					return errDeliveryPollNotEligible
				}
				// Reconciliação não grava NextPollAt nem SaveRun.
				return nil
			})
			if err != nil {
				if errors.Is(err, errDeliveryPollNotEligible) {
					continue
				}
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if ok {
				enqueued++
			}
			continue
		}
		if pollMode == "" {
			continue
		}
		_, ok, err := ops.EnqueueIfIdle(ActionDeliveryPoll, run.ID, nil, func() error {
			current, err := pipeline.LoadRun(cfg, run.ID)
			if err != nil {
				return err
			}
			if eligible, _ := pipeline.DeliveryPollEligible(current, pollMode); !eligible {
				return errDeliveryPollNotEligible
			}
			if deliveryPollPaused(cfg, current.ID) {
				return errDeliveryPollNotEligible
			}
			if source.HasLabel(current.Task.Labels, source.HoldLabel) {
				return errDeliveryPollNotEligible
			}
			if current.Delivery == nil {
				return errDeliveryPollNotEligible
			}
			current.Delivery.NextPollAt = next
			return pipeline.SaveRun(cfg, current)
		})
		if err != nil {
			if errors.Is(err, errDeliveryPollNotEligible) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if ok {
			enqueued++
		}
	}
	return enqueued, firstErr
}

func deliveryPollPaused(cfg *config.Config, runID string) bool {
	_, err := os.Stat(filepath.Join(cfg.RunsDir(), runID, pipeline.PauseMarker))
	return err == nil
}

func deliveryPollHoldInSource(ctx context.Context, cfg *config.Config, run *pipeline.RunState) bool {
	src, err := sources.NewRegistry(cfg).Open(run.Source)
	if err != nil {
		return false
	}
	task, err := src.Fetch(ctx, run.Ref)
	if err != nil || task == nil {
		return false
	}
	return source.HasLabel(task.Labels, source.HoldLabel)
}
