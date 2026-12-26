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

func (p *Pipeline) deliverLocal(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64) error {
	mainRef := baseBranch(ctx, run)
	if p.autoMerge() {
		return p.finishLocalDelivery(ctx, run, mainRef, trace, budget, false)
	}
	prepared, err := p.prepareLocalDelivery(ctx, run, trace, mainRef, budget)
	if err != nil {
		return err
	}
	p.markLocalReview(run, prepared)
	return fmt.Errorf("%w: revisão manual necessária para a entrega local (diff %s)", ErrDeliveryPending, prepared.DiffHash)
}

func (p *Pipeline) prepareLocalDelivery(ctx context.Context, run *RunState, trace telemetry.Trace, mainRef string, budget float64) (*localPreparation, error) {
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	mainSHA, err := wt.RevParse(ctx, mainRef)
	if err != nil {
		return nil, fmt.Errorf("resolvendo %s: %w", mainRef, err)
	}
	contains, err := wt.Contains(ctx, mainSHA)
	if err != nil {
		return nil, err
	}
	if !contains {
		oldHead, err := wt.Head(ctx)
		if err != nil {
			return nil, err
		}
		seq := p.conflictRoundSeqForCurrentAttempt(run, 1)
		round, err := p.beginDeliveryRound(ctx, run, wt, func() {}, fmt.Sprintf("conflict-round-%d.md", seq))
		if err != nil {
			return nil, err
		}
		conflicts, err := wt.Merge(ctx, mainRef)
		if err != nil && len(conflicts) == 0 {
			return nil, fmt.Errorf("integrando %s na branch da run: %w", mainRef, err)
		}
		if len(conflicts) > 0 {
			for _, file := range conflicts {
				if protectedConflictPath(file) {
					err := fmt.Errorf("conflito em arquivo de requisitos/spec/plano: %s", file)
					if rbErr := p.abortMergeAndReset(ctx, wt, oldHead); rbErr != nil {
						err = errors.Join(err, rbErr)
					}
					return nil, p.failLocalConflict(ctx, run, err)
				}
			}
			conflict := &ConflictState{Attempts: 1, RoundSeq: seq, BaseRef: mainRef, BaseCommit: mainSHA, Files: conflicts}
			handled, conflictErr := p.resolveConflictWithEngine(ctx, run, trace, wt, mainRef, oldHead, conflicts, conflict, budget, func(err error) (bool, error) {
				if rbErr := p.abortMergeAndReset(ctx, wt, oldHead); rbErr != nil {
					err = errors.Join(err, rbErr)
				}
				return true, p.failLocalConflict(ctx, run, err)
			})
			if conflictErr != nil {
				return nil, round.settle(ctx, conflictErr)
			}
			if !handled {
				err := errors.New("conflito de integração não resolvido")
				if rbErr := p.abortMergeAndReset(ctx, wt, oldHead); rbErr != nil {
					err = errors.Join(err, rbErr)
				}
				return nil, p.failLocalConflict(ctx, run, err)
			}
		}
		appendEvent(p.runDir(run), "delivery.integrated", map[string]any{"main": mainRef, "commit": mainSHA})
	}
	run.BaseCommit = mainSHA
	wt.BaseCommit = mainSHA
	p.save(run, p.runDir(run))

	ok, log, failure, err := p.runValidation(ctx, run, trace)
	if err != nil {
		return nil, err
	}
	if !ok {
		p.ensureLocalDelivery(run).Status = "tests_failed"
		p.save(run, p.runDir(run))
		logPath := p.promptLogPathForFailure(run, failure)
		logBlock := p.digestLogBlock(run, "delivery.validation", logPath, log, 20000)
		if failure == "lint" {
			return nil, fmt.Errorf("%w: lint local falhou após integrar %s\n%s", ErrDeliveryPending, mainRef, logBlock)
		}
		return nil, fmt.Errorf("%w: testes falharam após integrar %s\n%s", ErrDeliveryPending, mainRef, logBlock)
	}
	diff, err := p.snapshotDiff(run)
	if err != nil {
		return nil, err
	}
	return &localPreparation{MainRef: mainRef, MainSHA: mainSHA, DiffHash: hashString(diff)}, nil
}

func (p *Pipeline) markPRReview(run *RunState) {
	if run == nil {
		return
	}
	if run.Delivery != nil && run.Delivery.Kind == "local" {
		p.setPRDeliveryStatus(run, DeliveryStatusManualReview, "delivery.manual_review")
		return
	}
	if p.delegatedMerge() {
		p.ensurePRReview(run)
		return
	}
	if p.autoMerge() {
		p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Reason: "aguardando CI/revisão do PR"})
		return
	}
	p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusAwaitingReview, Reason: defaultAwaitingReviewReason})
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

func (p *Pipeline) finishLocalDelivery(ctx context.Context, run *RunState, mainRef string, trace telemetry.Trace, budget float64, writeBack bool) error {
	if run.Status == "succeeded" && run.Delivery != nil && run.Delivery.Status == "merged" {
		if writeBack {
			if err := p.writeBack(ctx, run, nil, Options{}); err != nil {
				return err
			}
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
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	head, err := wt.Head(ctx)
	if err != nil {
		return err
	}
	if err := worktree.CheckPushGitlinks(ctx, wt.Path, "", mainRef); err != nil {
		p.ensureLocalDelivery(run).Status = "push_failed"
		p.save(run, p.runDir(run))
		return fmt.Errorf("%w: push de %s bloqueado: %v; a task não foi concluída", ErrDeliveryPending, mainRef, err)
	}
	if err := worktree.FastForward(ctx, run.Repo, mainRef, head); err != nil {
		p.ensureLocalDelivery(run).Status = "needs_clean_main"
		p.save(run, p.runDir(run))
		return fmt.Errorf("%w: atualizando %s: %v", ErrDeliveryPending, mainRef, err)
	}
	remote := remoteEfetivo(run)
	if remote != "" {
		if err := worktree.PushBranch(ctx, run.Repo, remote, mainRef); err != nil {
			p.ensureLocalDelivery(run).Status = "push_failed"
			p.save(run, p.runDir(run))
			return fmt.Errorf("%w: push de %s para o remote %q falhou: %v; a task não foi concluída", ErrDeliveryPending, mainRef, remote, err)
		}
		remoteSHA, err := worktree.RemoteBranchSHA(ctx, run.Repo, remote, mainRef)
		if err != nil {
			p.ensureLocalDelivery(run).Status = "push_failed"
			p.save(run, p.runDir(run))
			return fmt.Errorf("%w: verificando %s no remote %q falhou: %v; a task não foi concluída", ErrDeliveryPending, mainRef, remote, err)
		}
		if remoteSHA != head {
			p.ensureLocalDelivery(run).Status = "push_failed"
			p.save(run, p.runDir(run))
			return fmt.Errorf("%w: %s no remote %q não foi atualizado (local %s, remoto %s); a task não foi concluída", ErrDeliveryPending, mainRef, remote, head, remoteSHA)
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
	appendEvent(p.runDir(run), "delivery.local_merged", map[string]any{"main": mainRef, "commit": head, "pushed": remote != ""})
	if writeBack {
		if err := p.writeBack(ctx, run, nil, Options{}); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pipeline) MergeRun(ctx context.Context, runID string) (*RunState, error) {
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return nil, err
	}
	ctx, envErr := p.prepareExecutionEnv(ctx, run)
	if envErr != nil {
		p.pauseRunForEnvFile(run, envErr)
		return nil, envErr
	}
	dir := p.runDir(run)
	if err := p.ensureCodebaseState(ctx, run, dir); err != nil {
		return nil, err
	}
	mode, err := p.ensureDeliveryMode(run, dir)
	if err != nil {
		return nil, err
	}
	switch mode {
	case DeliveryModePR:
		if strings.TrimSpace(run.PRURL) == "" {
			return nil, fmt.Errorf("run %s em delivery.mode pr sem PR registrado; sem fallback para merge local", runID)
		}
		if err := p.MergePR(ctx, runID); err != nil {
			return nil, err
		}
		return LoadRun(p.Cfg, runID)
	case DeliveryModeLocal:
		return p.MergeLocal(ctx, runID)
	case DeliveryModeNone:
		return nil, fmt.Errorf("run %s em delivery.mode none; nenhuma entrega será feita", runID)
	default:
		return nil, fmt.Errorf("delivery_mode inválido %q", mode)
	}
}

func (p *Pipeline) MergeLocal(ctx context.Context, runID string) (*RunState, error) {
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return nil, err
	}
	ctx, envErr := p.prepareExecutionEnv(ctx, run)
	if envErr != nil {
		p.pauseRunForEnvFile(run, envErr)
		return nil, envErr
	}
	dir := p.runDir(run)
	// backfill de codebase ANTES de inferir o modo em runs antigas.
	if err := p.ensureCodebaseState(ctx, run, dir); err != nil {
		return nil, err
	}
	mode, err := p.ensureDeliveryMode(run, dir)
	if err != nil {
		return nil, err
	}
	switch mode {
	case DeliveryModePR:
		return nil, fmt.Errorf("run %s em delivery.mode pr; faça o merge do PR %s", runID, run.PRURL)
	case DeliveryModeNone:
		return nil, fmt.Errorf("run %s em delivery.mode none; nenhuma entrega será feita", runID)
	case DeliveryModeLocal:
	default:
		return nil, fmt.Errorf("delivery_mode inválido %q", mode)
	}
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "aiw.merge_local"})
	mainRef := baseBranch(ctx, run)
	defer trace.End(map[string]any{"run_id": run.ID, "main": mainRef}, nil)
	if err := p.finishLocalDelivery(ctx, run, mainRef, trace, 0, true); err != nil {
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
		run.Delivery = &DeliveryState{Provider: codebaseProvider(run), Kind: "local", Branch: run.Branch}
	}
	if run.Delivery.Kind == "" {
		run.Delivery.Kind = "local"
	}
	if run.Delivery.Branch == "" {
		run.Delivery.Branch = run.Branch
	}
	run.Delivery.Provider = codebaseProvider(run)
	return run.Delivery
}

func hashString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
