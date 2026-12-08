package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

// prPassOutcome é o resultado de uma passagem única de review/CI. Ela não faz
// polling nem espera review humana: cada execução avança no máximo um passo.
type prPassOutcome struct {
	Status       prStatus
	Merged       bool
	Changed      bool   // feedback/conflito/CI/refresh exige nova passagem
	Ready        bool   // APPROVED + CI/mergeabilidade OK
	AlreadyArmed bool   // status.AutoMergeRequest != nil
	Reason       string // motivo legível quando não está pronto/mudou
}

type delegatedOutcome struct {
	Merged           bool
	AutoMergeEnabled bool
}

// prReviewPass lê o status e executa no máximo uma ação (conflito, feedback
// externo, remediação de CI, refresh). Reutiliza os helpers do fluxo auto sem
// alterar a ordem/semântica dele.
func (p *Pipeline) prReviewPass(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64, resume bool) (prPassOutcome, error) {
	status, err := p.checkProvider().Checks(ctx, run)
	if err != nil {
		return prPassOutcome{}, err
	}
	out := prPassOutcome{Status: status, AlreadyArmed: status.AutoMergeRequest != nil}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}

	seenHeads := map[string]bool{}
	external, err := p.reconcileHead(ctx, run, status, seenHeads)
	if err != nil {
		return out, err
	}
	if external {
		out.Changed = true
		out.Reason = "head externo reconciliado; nova passagem necessária"
		return out, nil
	}

	if strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
		out.Merged = true
		return out, nil
	}
	if state := strings.TrimSpace(status.State); state != "" && !strings.EqualFold(state, "OPEN") {
		out.Reason = "PR está " + state
		return out, nil
	}

	if resume {
		recheck, err := p.applyResumePolicy(ctx, run, status, trace)
		if err != nil {
			return out, err
		}
		if recheck {
			wt.BaseCommit = run.BaseCommit
			out.Changed = true
			out.Reason = "refresh de CI aplicado; nova passagem necessária"
			return out, nil
		}
	}

	currentHead := strings.TrimSpace(p.ciFixState(run).LastHead)
	if !staleHead(status, currentHead) && p.resolveConflictsEnabled() && prHasConflict(status) {
		p.setDeliveryStatus(run, "resolving_conflict")
		handled, err := p.resolveMergeConflict(ctx, run, trace, wt, status, budget)
		if err != nil {
			return out, err
		}
		if handled {
			if head, headErr := wt.Head(ctx); headErr == nil {
				p.setPushedHead(ctx, run, head)
			}
			out.Changed = true
			out.Reason = "conflito resolvido; nova passagem necessária"
			return out, nil
		}
	}

	reviewer, err := p.externalReviewer(run)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrDeliveryPending, err)
	}
	pr := source.PullRequest{
		ExternalID: prNumberFromURL(run.PRURL),
		URL:        run.PRURL,
		Branch:     run.Branch,
		TaskID:     run.Task.ExternalID,
	}
	if reviewer != nil {
		review, err := reviewer.ReadPullRequestReview(ctx, pr)
		if err != nil {
			return out, fmt.Errorf("%w: lendo review externo: %v", ErrDeliveryPending, err)
		}
		outcome, err := p.handleExternalReview(ctx, run, trace, wt, reviewer, pr, review.Feedback, budget)
		if err != nil {
			return out, err
		}
		if outcome.Fixed {
			if head, headErr := wt.Head(ctx); headErr == nil {
				p.setPushedHead(ctx, run, head)
			}
			out.Changed = true
			out.Reason = "feedback externo corrigido; nova passagem necessária"
			return out, nil
		}
		if decision := strings.TrimSpace(review.Decision); decision != "" {
			status.ReviewDecision = decision
			out.Status = status
		}
	}

	currentHead = strings.TrimSpace(p.ciFixState(run).LastHead)
	if staleHead(status, currentHead) {
		status.Mergeable = "UNKNOWN"
		out.Status = status
		out.Reason = "aguardando o PR refletir o head " + currentHead
		return out, nil
	}

	if failures := p.failedCIFixChecks(status); len(failures) > 0 {
		p.setDeliveryStatus(run, "remediating")
		fixed, err := p.remediateCIFailure(ctx, run, trace, wt, failures[0], budget)
		if err != nil {
			if errors.Is(err, ErrCITransient) {
				out.Reason = "CI transitório; nova passagem necessária"
				return out, nil
			}
			return out, err
		}
		if fixed {
			head := ""
			if run.CIFix != nil {
				head = strings.TrimSpace(run.CIFix.LastHead)
			}
			if head == "" {
				if resolved, resolveErr := wt.RevParse(ctx, "HEAD"); resolveErr == nil {
					head = strings.TrimSpace(resolved)
				}
			}
			p.setPushedHead(ctx, run, head)
			out.Changed = true
			out.Reason = "CI corrigido; nova passagem necessária"
			return out, nil
		}
	}

	// Aprovação explícita é gate adicional do delegated, independentemente do
	// modo de external_review.
	approved := strings.EqualFold(strings.TrimSpace(status.ReviewDecision), "APPROVED")
	if !approved {
		out.Reason = "PR aguardando aprovação (reviewDecision=" + strings.TrimSpace(status.ReviewDecision) + ")"
		return out, nil
	}
	ready, pending, reason := p.evaluatePRStatus(status)
	if reason != "" {
		out.Reason = reason
		return out, nil
	}
	if ready {
		out.Ready = true
		return out, nil
	}
	if pending {
		out.Reason = "checks obrigatórios ou mergeabilidade pendentes"
	}
	return out, nil
}

// delegatedPRPass orquestra a passagem única de review/CI e arma o auto-merge
// nativo quando pronto. Nunca faz merge direto.
func (p *Pipeline) delegatedPRPass(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64, resume bool) (delegatedOutcome, error) {
	out, err := p.prReviewPass(ctx, run, trace, budget, resume)
	if err != nil {
		if errors.Is(err, ErrDeliveryPending) {
			p.ensurePRReview(run)
		}
		return delegatedOutcome{}, err
	}
	if out.Merged {
		if _, err := p.recordPRMerged(run, out.Status); err != nil {
			return delegatedOutcome{}, err
		}
		return delegatedOutcome{Merged: true}, nil
	}
	// Push/conflito/refresh vence a prontidão: o head mudou e precisa de nova
	// passagem antes de armar auto-merge.
	if out.Changed {
		p.ensurePRReview(run)
		reason := strings.TrimSpace(out.Reason)
		if reason == "" {
			reason = "nova passagem necessária"
		}
		return delegatedOutcome{}, fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	if out.AlreadyArmed && out.Ready {
		return p.enableAutoMerge(ctx, run, out.Status)
	}
	if out.Ready {
		return p.enableAutoMerge(ctx, run, out.Status)
	}
	p.ensurePRReview(run)
	reason := strings.TrimSpace(out.Reason)
	if reason == "" {
		reason = "PR aguardando aprovação ou CI"
	}
	return delegatedOutcome{}, fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
}
