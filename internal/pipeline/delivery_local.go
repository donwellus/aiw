package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

type localPreparation struct {
	MainRef  string
	MainSHA  string
	DiffHash string
}

func (p *Pipeline) sourceDriver(run *RunState) string {
	return p.sourceDriverName(run.Source)
}

func (p *Pipeline) sourceDriverName(name string) string {
	sc, err := p.Cfg.SourceConfig(name)
	if err != nil {
		return ""
	}
	return sc.Driver
}

func (p *Pipeline) deliverLocal(ctx context.Context, run *RunState, trace telemetry.Trace, driver string, budget float64) error {
	mainRef := worktree.DefaultBranch(ctx, run.Repo)
	if p.autoMerge() {
		return p.finishLocalDelivery(ctx, run, mainRef, driver, trace, budget, false)
	}
	prepared, err := p.prepareLocalDelivery(ctx, run, trace, mainRef, budget)
	if err != nil {
		return err
	}
	p.markLocalReview(run, prepared)
	return fmt.Errorf("%w: revisão manual necessária para a entrega local (diff %s)", ErrDeliveryPending, prepared.DiffHash)
}

func (p *Pipeline) prepareLocalDelivery(ctx context.Context, run *RunState, trace telemetry.Trace, mainRef string, budget float64) (*localPreparation, error) {
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit}
	mainSHA, err := wt.RevParse(ctx, mainRef)
	if err != nil {
		return nil, fmt.Errorf("resolvendo %s: %w", mainRef, err)
	}
	contains, err := wt.Contains(ctx, mainSHA)
	if err != nil {
		return nil, err
	}
	if !contains {
		conflicts, err := wt.Merge(ctx, mainRef)
		if err != nil && len(conflicts) == 0 {
			return nil, fmt.Errorf("integrando %s na branch da run: %w", mainRef, err)
		}
		if len(conflicts) > 0 {
			for _, file := range conflicts {
				if protectedConflictPath(file) {
					p.abortMerge(ctx, wt)
					return nil, p.failLocalConflict(ctx, run, fmt.Errorf("conflito em arquivo de requisitos/spec/plano: %s", file))
				}
			}
			conflict := &ConflictState{Attempts: 1, BaseRef: mainRef, BaseCommit: mainSHA, Files: conflicts}
			handled, conflictErr := p.resolveConflictWithEngine(ctx, run, trace, wt, mainRef, conflicts, conflict, budget, func(err error) (bool, error) {
				return true, p.failLocalConflict(ctx, run, err)
			})
			if conflictErr != nil {
				return nil, conflictErr
			}
			if !handled {
				return nil, p.failLocalConflict(ctx, run, errors.New("conflito de integração não resolvido"))
			}
		}
		appendEvent(p.runDir(run), "delivery.integrated", map[string]any{"main": mainRef, "commit": mainSHA})
	}
	run.BaseCommit = mainSHA
	wt.BaseCommit = mainSHA
	p.save(run, p.runDir(run))

	ok, log, err := p.runTests(ctx, run, trace)
	if err != nil {
		return nil, err
	}
	if !ok {
		p.ensureLocalDelivery(run).Status = "tests_failed"
		p.save(run, p.runDir(run))
		return nil, fmt.Errorf("%w: testes falharam após integrar %s\n%s", ErrDeliveryPending, mainRef, truncateForPrompt(log, 20000))
	}
	diff, err := p.snapshotDiff(run)
	if err != nil {
		return nil, err
	}
	return &localPreparation{MainRef: mainRef, MainSHA: mainSHA, DiffHash: hashString(diff)}, nil
}

func (p *Pipeline) markPRReview(run *RunState) {
	if run.Delivery == nil {
		run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch}
	}
	run.Delivery.Status = "manual_review"
	p.setDeliveryStatus(run, "manual_review")
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "delivery.manual_review", map[string]any{"pr_url": run.PRURL})
}

func (p *Pipeline) markLocalReview(run *RunState, prepared *localPreparation) {
	delivery := p.ensureLocalDelivery(run)
	delivery.Status = "manual_review"
	delivery.ReviewMain = prepared.MainSHA
	delivery.ReviewDiffHash = prepared.DiffHash
	p.setDeliveryStatus(run, "manual_review")
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "delivery.manual_review", map[string]any{"main": prepared.MainRef, "diff_hash": prepared.DiffHash})
}

func (p *Pipeline) finishLocalDelivery(ctx context.Context, run *RunState, mainRef, driver string, trace telemetry.Trace, budget float64, writeBack bool) error {
	if run.Status == "succeeded" && run.Delivery != nil && run.Delivery.Status == "merged" {
		if writeBack {
			p.writeBack(ctx, run, nil, Options{})
		}
		return nil
	}
	unlock, err := worktree.LockRepo(ctx, run.Repo)
	if err != nil {
		return fmt.Errorf("%w: lock do repositório: %v", ErrDeliveryPending, err)
	}
	defer unlock()
	prepared, err := p.prepareLocalDelivery(ctx, run, trace, mainRef, budget)
	if err != nil {
		return err
	}
	retryingPush := run.Delivery != nil && run.Delivery.Status == "push_failed"
	if !retryingPush && run.Delivery != nil && run.Delivery.ReviewDiffHash != "" && run.Delivery.ReviewDiffHash != prepared.DiffHash {
		p.markLocalReview(run, prepared)
		return fmt.Errorf("%w: o diff mudou desde a revisão; revise novamente antes do merge", ErrDeliveryPending)
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit}
	head, err := wt.Head(ctx)
	if err != nil {
		return err
	}
	if err := worktree.FastForward(ctx, run.Repo, mainRef, head); err != nil {
		p.ensureLocalDelivery(run).Status = "needs_clean_main"
		p.save(run, p.runDir(run))
		return fmt.Errorf("%w: atualizando %s: %v", ErrDeliveryPending, mainRef, err)
	}
	if driver == "github" {
		if err := worktree.PushBranch(ctx, run.Repo, "origin", mainRef); err != nil {
			p.ensureLocalDelivery(run).Status = "push_failed"
			p.save(run, p.runDir(run))
			return fmt.Errorf("%w: push de %s: %v", ErrDeliveryPending, mainRef, err)
		}
		remote, err := worktree.RemoteBranchSHA(ctx, run.Repo, "origin", mainRef)
		if err != nil {
			p.ensureLocalDelivery(run).Status = "push_failed"
			p.save(run, p.runDir(run))
			return fmt.Errorf("%w: verificando %s remoto: %v", ErrDeliveryPending, mainRef, err)
		}
		if remote != head {
			p.ensureLocalDelivery(run).Status = "push_failed"
			p.save(run, p.runDir(run))
			return fmt.Errorf("%w: %s remoto não foi atualizado (local %s, remoto %s)", ErrDeliveryPending, mainRef, head, remote)
		}
	}
	delivery := p.ensureLocalDelivery(run)
	delivery.Status = "merged"
	delivery.MergedAt = time.Now().UTC()
	delivery.ReviewMain = ""
	delivery.ReviewDiffHash = ""
	run.Status = "succeeded"
	run.Stage = "done"
	run.Error = ""
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "delivery.local_merged", map[string]any{"main": mainRef, "commit": head, "pushed": driver == "github"})
	if writeBack {
		p.writeBack(ctx, run, nil, Options{})
	}
	return nil
}

func (p *Pipeline) MergeRun(ctx context.Context, runID string) (*RunState, error) {
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(run.PRURL) != "" {
		if err := p.MergePR(ctx, runID); err != nil {
			return nil, err
		}
		return LoadRun(p.Cfg, runID)
	}
	return p.MergeLocal(ctx, runID)
}

func (p *Pipeline) MergeLocal(ctx context.Context, runID string) (*RunState, error) {
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return nil, err
	}
	driver := p.sourceDriver(run)
	if driver != "github" && driver != "folder" {
		return nil, fmt.Errorf("source %s não suporta merge local", driver)
	}
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "aiw.merge_local"})
	defer trace.End(map[string]any{"run_id": run.ID, "main": worktree.DefaultBranch(ctx, run.Repo)}, nil)
	mainRef := worktree.DefaultBranch(ctx, run.Repo)
	if err := p.finishLocalDelivery(ctx, run, mainRef, driver, trace, 0, true); err != nil {
		return nil, err
	}
	return run, nil
}

func (p *Pipeline) failLocalConflict(ctx context.Context, run *RunState, err error) error {
	p.ensureLocalDelivery(run).Status = "conflict"
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "delivery.local_conflict", map[string]any{"error": err.Error()})
	return fmt.Errorf("%w: conflito ao integrar a main: %v", ErrDeliveryPending, err)
}

func (p *Pipeline) ensureLocalDelivery(run *RunState) *DeliveryState {
	if run.Delivery == nil {
		run.Delivery = &DeliveryState{Provider: p.sourceDriver(run), Kind: "local", Branch: run.Branch}
	}
	if run.Delivery.Kind == "" {
		run.Delivery.Kind = "local"
	}
	if run.Delivery.Branch == "" {
		run.Delivery.Branch = run.Branch
	}
	return run.Delivery
}

func hashString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func hasLocalDelivery(run *RunState) bool {
	return run != nil && run.Delivery != nil && run.Delivery.Kind == "local" && strings.TrimSpace(run.Delivery.Status) != ""
}
