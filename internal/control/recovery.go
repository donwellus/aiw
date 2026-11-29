package control

import (
	"context"
	"fmt"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

const maxBaseSyncAttempts = 3

func EnqueueBaseRecoveries(ctx context.Context, cfg *config.Config, store *state.Store, ops *OperationStore) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	enqueued := 0
	for _, record := range state.LatestByID(store.All()) {
		if record.Status != "needs_input" || record.RunID == "" {
			continue
		}
		if ops.HasActive(ActionResume, record.RunID) {
			continue
		}
		run, err := pipeline.LoadRun(cfg, record.RunID)
		if err != nil {
			continue
		}
		if run.Status != "needs_input" || !pipeline.IsPreImplementationStage(run.Stage) || run.Worktree == "" {
			continue
		}
		wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit}
		changed, err := wt.Changed(ctx)
		if err != nil || changed {
			continue
		}
		behind, target, err := wt.BaseBehind(ctx, "")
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
		if _, err := ops.Enqueue(ActionResume, run.ID, map[string]any{
			"sync_base":         true,
			"allow_needs_input": true,
		}); err != nil {
			return enqueued, fmt.Errorf("enfileirando recuperação da run %s: %w", run.ID, err)
		}
		enqueued++
	}
	return enqueued, nil
}
