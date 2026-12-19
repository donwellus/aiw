package control

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

var errStackResumeNotEligible = errors.New("run inelegível para resume automático de pilha")

func loadRunsSorted(cfg *config.Config) []*pipeline.RunState {
	entries, err := os.ReadDir(cfg.RunsDir())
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
	runs := make([]*pipeline.RunState, 0, len(names))
	for _, name := range names {
		run, err := pipeline.LoadRun(cfg, name)
		if err != nil || run == nil {
			continue
		}
		runs = append(runs, run)
	}
	return runs
}

type stackBehindInfo struct {
	valid    bool
	behind   bool
	target   string
	conflict bool
}

func checkStackBehind(ctx context.Context, run *pipeline.RunState) stackBehindInfo {
	if run == nil {
		return stackBehindInfo{}
	}
	if strings.TrimSpace(run.Worktree) == "" {
		return stackBehindInfo{}
	}
	info, err := os.Stat(run.Worktree)
	if err != nil || !info.IsDir() {
		return stackBehindInfo{}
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
		return stackBehindInfo{}
	}
	baseRef := strings.TrimSpace(run.BaseBranch)
	if baseRef == "" {
		return stackBehindInfo{}
	}
	behind, target, err := wt.BaseBehind(ctx, baseRef)
	if err != nil {
		return stackBehindInfo{}
	}
	conflict := run.BaseSync != nil && run.BaseSync.Status == "conflict" && run.BaseSync.ToCommit == target
	return stackBehindInfo{valid: true, behind: behind, target: target, conflict: conflict}
}

// EnqueueStackPropagations faz o sweep de pilha: retargets pendentes,
// propagação de commits do pai via sync_branch merge (sem force), conclusão de
// pendings já atuais e resume automático do modo auto após desempilhar.
func EnqueueStackPropagations(ctx context.Context, cfg *config.Config, store *state.Store, ops *OperationStore) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	_ = store
	p := pipeline.New(cfg)
	p.RetryPendingStackRetargets(ctx)

	runs := loadRunsSorted(cfg)
	enqueued := 0
	var firstErr error
	enqueuedSync := map[string]bool{}
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	enqueueSync := func(runID string) {
		if enqueuedSync[runID] {
			return
		}
		enqueuedSync[runID] = true
		_, ok, err := ops.EnqueueIfIdle(ActionSyncBranch, runID, map[string]any{
			"strategy": "merge",
			"force":    false,
			"stack":    true,
		}, nil)
		if err != nil {
			recordErr(err)
			return
		}
		if ok {
			enqueued++
		}
	}

	// 1) retry de retargets: quem ainda tem StackRetargetBase não sincroniza.
	for _, run := range runs {
		if run == nil || strings.TrimSpace(run.StackRetargetBase) != "" {
			continue
		}
		if run.StackParent == nil {
			continue
		}
		if run.Status != "paused" || pipeline.IsPreImplementationStage(run.Stage) {
			continue
		}
		info := checkStackBehind(ctx, run)
		if !info.valid || !info.behind || info.conflict {
			continue
		}
		enqueueSync(run.ID)
	}

	// 2) StackSyncPending: enfileira sync se atrás; conclui already_current.
	for _, run := range runs {
		if run == nil || !run.StackSyncPending {
			continue
		}
		if strings.TrimSpace(run.StackRetargetBase) != "" {
			continue
		}
		if run.Status != "paused" || pipeline.IsPreImplementationStage(run.Stage) {
			continue
		}
		info := checkStackBehind(ctx, run)
		if !info.valid {
			continue
		}
		if info.behind {
			if info.conflict {
				continue
			}
			enqueueSync(run.ID)
			continue
		}
		if err := p.CompleteStackPropagation(ctx, run.ID); err != nil {
			if pipeline.IsRunBusyForStackMutation(err) {
				continue
			}
			recordErr(err)
		}
	}

	// 3) auto resume pendente (inclui runs recém-concluídas no passo 2).
	runs = loadRunsSorted(cfg)
	auto := strings.EqualFold(strings.TrimSpace(cfg.Delivery.Merge), "auto")
	if auto {
		for _, run := range runs {
			if run == nil || !run.StackResumePending {
				continue
			}
			if run.StackParent != nil || strings.TrimSpace(run.StackRetargetBase) != "" || run.StackSyncPending {
				continue
			}
			if run.Status != "paused" {
				continue
			}
			runID := run.ID
			_, ok, err := ops.EnqueueIfIdle(ActionResume, runID, nil, func() error {
				current, err := pipeline.LoadRun(cfg, runID)
				if err != nil {
					return err
				}
				if !current.StackResumePending || current.StackParent != nil ||
					strings.TrimSpace(current.StackRetargetBase) != "" || current.StackSyncPending ||
					current.Status != "paused" {
					return errStackResumeNotEligible
				}
				current.StackResumePending = false
				return pipeline.SaveRun(cfg, current)
			})
			if err != nil {
				if errors.Is(err, errStackResumeNotEligible) {
					continue
				}
				recordErr(err)
				continue
			}
			if ok {
				enqueued++
			}
		}
	}
	return enqueued, firstErr
}
