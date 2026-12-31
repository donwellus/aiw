package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

// passOrigin distingue quem pediu a passagem de review/CI. O valor zero é o
// pedido de uma pessoa (resume/aiw merge); só PollDelivery usa passPeriodic.
// Não é persistido e não muda o efeito de resume sobre a resume_policy.
type passOrigin int

const (
	passRequested passOrigin = iota
	passPeriodic
)

// prPassOutcome é o resultado de uma passagem única de review/CI. Ela não faz
// polling nem espera review humana: cada execução avança no máximo um passo.
type prPassOutcome struct {
	Status       prStatus
	Merged       bool
	Changed      bool   // feedback/conflito/CI/refresh exige nova passagem
	Ready        bool   // APPROVED + CI/mergeabilidade OK
	AlreadyArmed bool   // status.AutoMergeRequest != nil
	Result       string // resultado estável da passagem (DeliveryPoll*)
	Reason       string // motivo legível quando não está pronto/mudou
}

type delegatedOutcome struct {
	Merged           bool
	AutoMergeEnabled bool
	Result           string
	Reason           string
}

// pendingError anexa o resultado estável quando um helper devolve uma pendência
// de entrega (ErrDeliveryPending) sem classificação específica.
func (out *prPassOutcome) pendingError(err error) error {
	if err != nil && errors.Is(err, ErrDeliveryPending) && out.Result == "" {
		out.Result = DeliveryPollChecksFailed
		if strings.TrimSpace(out.Reason) == "" {
			out.Reason = strings.TrimSpace(err.Error())
		}
	}
	return err
}

// needsDecisionStillActive diferencia um needs_decision ainda vigente nesta
// passagem de um estado antigo cujo bloqueio já foi resolvido no PR.
func (p *Pipeline) needsDecisionStillActive(run *RunState, out prPassOutcome) bool {
	if out.Result == DeliveryPollNeedsDecision {
		return true
	}
	if run == nil || run.Delivery == nil || NormalizeDeliveryStatus(run) != DeliveryStatusNeedsDecision {
		return false
	}
	return p.shouldHoldNeedsDecisionOnPoll(run, out.Status)
}

// requiredCheckFailed identifica um check obrigatório concluído com falha.
// Serve apenas para classificar o resultado da passagem; a remediação de CI é
// tratada antes, por failedCIFixChecks/remediateCIFailure.
func (p *Pipeline) requiredCheckFailed(status prStatus) (string, bool) {
	if !p.Cfg.Delivery.RequireCIEnabled() {
		return "", false
	}
	required := p.Cfg.Delivery.RequiredChecks
	if len(required) == 0 {
		for _, check := range status.StatusChecks {
			required = append(required, checkName(check))
		}
	}
	for _, name := range required {
		for _, check := range status.StatusChecks {
			if checkName(check) != name {
				continue
			}
			if checkFailed(check) {
				return name, true
			}
		}
	}
	return "", false
}

// prReviewPass lê o status e executa no máximo uma ação (conflito, feedback
// externo, remediação de CI, refresh). Reutiliza os helpers do fluxo auto sem
// alterar a ordem/semântica dele.
func (p *Pipeline) prReviewPass(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64, resume bool, origin passOrigin) (prPassOutcome, error) {
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	if outcome, absorbErr := p.absorbExternalHead(ctx, run, trace, externalSyncReviewPass, wt); absorbErr != nil {
		reason := strings.TrimSpace(absorbErr.Error())
		return prPassOutcome{Result: DeliveryPollChecksPending, Reason: reason}, absorbErr
	} else if outcome.Deferred {
		pendingErr := p.pendingForExternalOutcome(outcome, nil)
		return prPassOutcome{Result: DeliveryPollChecksPending, Reason: strings.TrimSpace(pendingErr.Error())}, pendingErr
	}
	status, err := p.checkProvider().Checks(ctx, run)
	if err != nil {
		return prPassOutcome{}, err
	}
	p.pruneCILogWaits(run, status)
	out := prPassOutcome{Status: status, AlreadyArmed: status.AutoMergeRequest != nil}

	// Estados terminais do PR vencem o hold de needs_decision: a run precisa
	// reconciliar merge/close mesmo quando o bloqueio anterior ainda persistiria.
	if strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
		out.Merged = true
		out.Result = DeliveryPollMerged
		out.Reason = "PR mergeado pelo host"
		return out, nil
	}
	if strings.EqualFold(strings.TrimSpace(status.State), "CLOSED") {
		p.recordPRClosed(ctx, run, status)
	}
	if state := strings.TrimSpace(status.State); state != "" && !strings.EqualFold(state, "OPEN") {
		out.Result = DeliveryPollClosed
		out.Reason = "PR está " + state
		return out, nil
	}

	if ActiveDecisionResume(run) {
		out.Result = DeliveryPollChecksFailed
		out.Reason = decisionResumePendingReason(run)
		return out, fmt.Errorf("%w: %s", ErrDeliveryPending, out.Reason)
	}

	pr := source.PullRequest{
		ExternalID: prNumberFromURL(run.PRURL),
		URL:        run.PRURL,
		Branch:     run.Branch,
		TaskID:     run.Task.ExternalID,
	}
	var prefetchedReview *source.PullRequestReview
	var prefetchedReviewer source.PullRequestReviewer
	if origin == passPeriodic && run != nil && run.Delivery != nil && NormalizeDeliveryStatus(run) == DeliveryStatusNeedsDecision {
		holdReason := firstNonEmpty(run.Delivery.Reason, defaultNeedsDecisionReason)
		hold := func() (prPassOutcome, error) {
			out.Result = DeliveryPollNeedsDecision
			out.Reason = holdReason
			return out, fmt.Errorf("%w: %s", ErrDeliveryPending, out.Reason)
		}
		structuralHold := p.shouldHoldNeedsDecisionOnPoll(run, status)
		reviewer, rerr := p.externalReviewer(ctx, run)
		if rerr != nil {
			return hold()
		}
		if reviewer != nil {
			review, rerr := reviewer.ReadPullRequestReview(ctx, pr)
			if rerr != nil {
				return hold()
			}
			queue := p.buildExternalQueue(run, externalReviewRequest{
				Feedback:         review.Feedback,
				Threads:          review.Threads,
				Origin:           origin,
				BlockOnDecision:  true,
				FeedbackComplete: true,
			})
			hadPending := run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0
			if p.prunePendingDecision(run, queue.Items) {
				p.save(run, p.runDir(run))
			}
			decisionIDs, limitIDs := p.externalPendingDecisionIDs(run)
			release := p.externalPendingGuidanceRelease(run)
			bypass := pendingDecisionStructuralBypass(run, queue)
			blockedDecision := len(decisionIDs) > 0 && !bypass
			blockedLimit := len(limitIDs) > 0 && !release && !bypass
			novel := len(queue.Items) > 0 && !queue.allRegistered()
			if blockedDecision || blockedLimit {
				return hold()
			}
			hasPending := len(decisionIDs) > 0 || len(limitIDs) > 0
			clearedPending := hadPending && !hasPending
			if !hasPending && !novel && !clearedPending && (structuralHold || len(queue.Items) > 0) {
				return hold()
			}
			prefetchedReview = review
			prefetchedReviewer = reviewer
		} else if structuralHold {
			return hold()
		}
	}

	// Itens em pending_decision exigem decisão humana (review-decision) e não
	// são reanalisados pela passagem nem por resume. Exceção preservada para
	// bloqueios estruturais (sync/CI/conflito) com feedback novo: a rodada pode
	// processar o feedback novo sem liberar os itens pendentes. Itens retidos só
	// pelo limite liberam com orientação vigente (PendingRetry + saldo).
	if prefetchedReview == nil && p.externalPendingBlocksDelivery(run) {
		out.Result = DeliveryPollNeedsDecision
		out.Reason = externalDecisionPendingReason
		return out, fmt.Errorf("%w: %s", ErrDeliveryPending, out.Reason)
	}

	seenHeads := map[string]bool{}
	external, err := p.reconcileHead(ctx, run, status, seenHeads)
	if err != nil {
		return out, out.pendingError(err)
	}
	if external {
		out.Changed = true
		out.Result = DeliveryPollChanged
		out.Reason = "head externo reconciliado; nova passagem necessária"
		p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Reason: out.Reason})
		return out, nil
	}

	if resume {
		recheck, err := p.applyResumePolicy(ctx, run, status, trace)
		if err != nil {
			out.Result = DeliveryPollChecksFailed
			out.Reason = strings.TrimSpace(err.Error())
			return out, err
		}
		if recheck {
			wt.BaseCommit = run.BaseCommit
			out.Changed = true
			out.Result = DeliveryPollChanged
			out.Reason = "refresh de CI aplicado; nova passagem necessária"
			p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Reason: out.Reason})
			return out, nil
		}
	}

	currentHead := strings.TrimSpace(p.ciFixState(run).LastHead)
	if !staleHead(status, currentHead) && p.resolveConflictsEnabled() && prHasConflict(status) {
		previous := snapshotDeliveryState(run)
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:         DeliveryStatusResolvingConflict,
			Reason:         "resolvendo conflito com o PR",
			WorktreeInUse:  true,
			WorktreeReason: "resolvendo conflito com o PR",
		})
		handled, err := p.resolveMergeConflict(ctx, run, trace, wt, status, budget)
		if err != nil {
			p.restoreDeliveryStateIfPaused(run, previous, err)
			if run.Delivery != nil && NormalizeDeliveryStatus(run) == DeliveryStatusNeedsDecision {
				out.Result = DeliveryPollNeedsDecision
				out.Reason = firstNonEmpty(run.Delivery.Reason, out.Reason)
			}
			return out, out.pendingError(err)
		}
		if handled {
			if head, headErr := wt.Head(ctx); headErr == nil {
				p.setPushedHead(ctx, run, head)
			}
			out.Changed = true
			out.Result = DeliveryPollChanged
			out.Reason = "conflito resolvido; nova passagem necessária"
			p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Reason: out.Reason})
			return out, nil
		}
	}

	reviewer := prefetchedReviewer
	if reviewer == nil {
		reviewer, err = p.externalReviewer(ctx, run)
		if err != nil {
			return out, err
		}
	}
	if reviewer != nil {
		var review *source.PullRequestReview
		if prefetchedReview != nil {
			review = prefetchedReview
		} else {
			review, err = reviewer.ReadPullRequestReview(ctx, pr)
			if err != nil {
				out.Result = DeliveryPollChecksPending
				out.Reason = "lendo review externo: " + err.Error()
				return out, fmt.Errorf("%w: lendo review externo: %v", ErrDeliveryPending, err)
			}
		}
		outcome, err := p.handleExternalReview(ctx, run, trace, wt, reviewer, pr, externalReviewRequest{
			Feedback:         review.Feedback,
			Threads:          review.Threads,
			Origin:           origin,
			BlockOnDecision:  true,
			FeedbackComplete: true,
		}, budget)
		if err != nil {
			if run.Delivery != nil && NormalizeDeliveryStatus(run) == DeliveryStatusNeedsDecision {
				out.Result = DeliveryPollNeedsDecision
				out.Reason = firstNonEmpty(run.Delivery.Reason, out.Reason, err.Error())
				return out, err
			}
			return out, out.pendingError(err)
		}
		if outcome.Fixed {
			if head, headErr := wt.Head(ctx); headErr == nil {
				p.setPushedHead(ctx, run, head)
			}
			out.Changed = true
			out.Result = DeliveryPollChanged
			out.Reason = "feedback externo corrigido; nova passagem necessária"
			p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Reason: out.Reason})
			return out, nil
		}
		if decision := strings.TrimSpace(review.Decision); decision != "" {
			status.ReviewDecision = decision
			out.Status = status
		}
	}

	currentHead = strings.TrimSpace(p.ciFixState(run).LastHead)
	if staleHead(status, currentHead) || p.statusChecksStaleForHead(status, currentHead) {
		status.Mergeable = "UNKNOWN"
		out.Status = status
		out.Result = DeliveryPollChecksPending
		out.Reason = "aguardando o PR refletir o head " + currentHead
		p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Reason: out.Reason})
		return out, nil
	}

	if failures := p.failedCIFixChecks(status); len(failures) > 0 {
		if origin == passRequested {
			// Retomada humana por resume/aiw merge recomeça o orçamento de
			// tentativas transitórias do log.
			p.resetCILogWaits(run)
		}
		// O status real de rodada (remediating) e o estado de espera
		// waiting_ci são persistidos em remediateCIFailure antes de chamar a
		// correção de CI; tentativa transitória não alterna o status.
		previous := snapshotDeliveryState(run)
		previousRound := 0
		if previous != nil {
			previousRound = previous.Round
		}
		fixed, transient, err := p.remediateCIFailures(ctx, run, trace, wt, failures, budget, previousRound)
		if err != nil {
			if errors.Is(err, ErrPauseRequested) {
				p.restoreDeliveryStateIfPaused(run, previous, err)
				return out, out.pendingError(err)
			}
			if isCITransientError(err) {
				p.clearCIFixTransientError(run)
				if run.Delivery != nil && IsActiveDeliveryStatus(run.Delivery.Status) {
					p.transitionDeliveryState(run, DeliveryTransition{
						Status:        DeliveryStatusWaitingCI,
						Round:         previousRound,
						RoundExplicit: true,
						Reason:        "CI transitório; aguardando novo check",
					})
				}
				out.Result = DeliveryPollChecksPending
				out.Reason = "CI transitório; nova passagem necessária"
				return out, nil
			}
			if errors.Is(err, ErrDeliveryPending) {
				if run.Delivery != nil && NormalizeDeliveryStatus(run) == DeliveryStatusNeedsDecision {
					out.Result = DeliveryPollNeedsDecision
					out.Reason = firstNonEmpty(run.Delivery.Reason, out.Reason)
				}
				return out, out.pendingError(err)
			}
			reason := truncateReason("falha operacional na correção de CI: "+err.Error(), 120)
			if previous != nil && run.Delivery != nil && IsActiveDeliveryStatus(run.Delivery.Status) {
				p.restoreDeliverySnapshot(run, previous, reason)
			}
			out.Result = DeliveryPollChecksPending
			out.Reason = reason
			return out, nil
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
			out.Result = DeliveryPollChanged
			out.Reason = "CI corrigido; nova passagem necessária"
			p.transitionDeliveryState(run, DeliveryTransition{
				Status:        DeliveryStatusWaitingCI,
				Round:         previousRound,
				RoundExplicit: true,
				Reason:        "correção de CI publicada; aguardando checks",
			})
			return out, nil
		}
		if transient != nil {
			p.clearCIFixTransientError(run)
			wait, pauseErr := p.ciTransientWait(run, *transient, time.Time{})
			if pauseErr != nil {
				out.Result = DeliveryPollChecksFailed
				out.Reason = strings.TrimSpace(pauseErr.Error())
				return out, out.pendingError(pauseErr)
			}
			out.Result = DeliveryPollChecksPending
			out.Reason = fmt.Sprintf("CI transitório; nova tentativa em %s", wait.Round(time.Second))
			return out, nil
		}
	}
	if cancelErr := p.pauseCancelledCIFix(run, status); cancelErr != nil {
		out.Result = DeliveryPollChecksFailed
		out.Reason = strings.TrimSpace(cancelErr.Error())
		return out, cancelErr
	}

	if resume {
		changed, baseErr := p.evaluateBaseUpdate(ctx, run, status, trace, baseKindFor(run))
		if baseErr != nil {
			return out, out.pendingError(baseErr)
		}
		if changed {
			wt.BaseCommit = run.BaseCommit
			out.Changed = true
			out.Result = DeliveryPollChanged
			out.Reason = "base atualizada; nova passagem necessária"
			return out, nil
		}
	}

	// Bloqueios sem correção automática (check obrigatório falho ou PR não
	// mergeável) são classificados como needs_decision antes do gate de
	// aprovação: em PR ainda não aprovado eles não podem virar awaiting_review
	// nem waiting_ci.
	if p.classifyPRBlockingNeedsDecision(run, status, &out) {
		return out, nil
	}

	// Aprovação explícita é gate adicional do delegated, independentemente do
	// modo de external_review. Checks/head pendentes têm prioridade sobre a
	// espera por aprovação para não deixar waiting_ci preso após o CI concluir.
	approved := strings.EqualFold(strings.TrimSpace(status.ReviewDecision), "APPROVED")
	if !approved {
		if p.prChecksPendingForApproval(status) {
			out.Result = DeliveryPollChecksPending
			out.Reason = "checks obrigatórios ou mergeabilidade pendentes"
			p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Reason: out.Reason})
			return out, nil
		}
		out.Result = DeliveryPollWaitingApproval
		out.Reason = "PR aguardando aprovação (reviewDecision=" + strings.TrimSpace(status.ReviewDecision) + ")"
		return out, nil
	}
	if name, failed := p.requiredCheckFailed(status); failed {
		wasNeedsDecision := run.Delivery != nil && NormalizeDeliveryStatus(run) == DeliveryStatusNeedsDecision
		out.Result = DeliveryPollChecksFailed
		out.Reason = "check " + name + " falhou"
		reason := "check " + name + " falhou sem correção automática"
		if run.CIFix == nil {
			run.CIFix = &CIFixState{}
		}
		run.CIFix.LastError = reason
		p.persistNeedsDecision(run, reason, DecisionBlockerCI)
		if wasNeedsDecision {
			out.Result = DeliveryPollNeedsDecision
			out.Reason = firstNonEmpty(run.Delivery.Reason, out.Reason)
		}
		return out, nil
	}
	ready, pending, reason := p.evaluatePRStatus(status)
	if reason != "" {
		wasNeedsDecision := run.Delivery != nil && NormalizeDeliveryStatus(run) == DeliveryStatusNeedsDecision
		out.Result = DeliveryPollChecksFailed
		out.Reason = reason
		blocker := DecisionBlockerCI
		if prHasConflict(status) || mergeabilityIssuePresent(status) {
			blocker = DecisionBlockerConflict
			if run.Conflict == nil {
				run.Conflict = &ConflictState{}
			}
			run.Conflict.Status = "paused"
			run.Conflict.LastError = reason
		} else {
			if run.CIFix == nil {
				run.CIFix = &CIFixState{}
			}
			run.CIFix.LastError = reason
		}
		p.persistNeedsDecision(run, truncateReason(reason, 120), blocker)
		if wasNeedsDecision {
			out.Result = DeliveryPollNeedsDecision
			out.Reason = firstNonEmpty(run.Delivery.Reason, out.Reason)
		}
		return out, nil
	}
	if ready {
		if p.externalPendingBlocksDelivery(run) {
			out.Ready = false
			out.Result = DeliveryPollNeedsDecision
			out.Reason = externalDecisionPendingReason
			p.transitionDeliveryState(run, DeliveryTransition{
				Status:          DeliveryStatusNeedsDecision,
				Reason:          externalDecisionPendingReason,
				DecisionBlocker: DecisionBlockerExternal,
			})
			return out, nil
		}
		if StackMergeLocked(run) {
			out.Ready = false
			out.Result = DeliveryPollChecksPending
			out.Reason = stackMergeBlockedReason(run)
			p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Reason: out.Reason})
			return out, nil
		}
		if outcome, absorbErr := p.absorbExternalHead(ctx, run, trace, externalSyncReviewPass, wt); absorbErr != nil {
			reason := strings.TrimSpace(absorbErr.Error())
			return prPassOutcome{Result: DeliveryPollChecksPending, Reason: reason}, absorbErr
		} else if outcome.Deferred {
			pendingErr := p.pendingForExternalOutcome(outcome, nil)
			return prPassOutcome{Result: DeliveryPollChecksPending, Reason: strings.TrimSpace(pendingErr.Error())}, pendingErr
		} else if outcome.Changed {
			out.Ready = false
			out.Changed = true
			out.Result = DeliveryPollChanged
			out.Reason = "head externo atualizado; nova passagem necessária"
			return out, nil
		}
		if err := p.ensurePublishedHeadForMerge(ctx, run, status); err != nil {
			out.Ready = false
			out.Result = DeliveryPollChecksPending
			out.Reason = strings.TrimSpace(err.Error())
			return out, nil
		}
		out.Ready = true
		out.Result = DeliveryPollAutoMerge
		return out, nil
	}
	if pending {
		out.Result = DeliveryPollChecksPending
		out.Reason = "checks obrigatórios ou mergeabilidade pendentes"
		p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Reason: out.Reason})
	}
	return out, nil
}

// classifyPRBlockingNeedsDecision classifica como needs_decision os bloqueios
// de CI/mergeabilidade que não têm correção automática disponível. É chamado
// antes do gate de aprovação para que PR não aprovado não esconda o bloqueio em
// waiting_approval/awaiting_review. Retorna true quando persistiu needs_decision.
func (p *Pipeline) classifyPRBlockingNeedsDecision(run *RunState, status prStatus, out *prPassOutcome) bool {
	wasNeedsDecision := run != nil && run.Delivery != nil && NormalizeDeliveryStatus(run) == DeliveryStatusNeedsDecision
	if name, failed := p.requiredCheckFailed(status); failed {
		shortReason := "check " + name + " falhou"
		reason := shortReason + " sem correção automática"
		if run.CIFix == nil {
			run.CIFix = &CIFixState{}
		}
		run.CIFix.LastError = reason
		out.Result = DeliveryPollChecksFailed
		out.Reason = shortReason
		p.persistNeedsDecision(run, reason, DecisionBlockerCI)
		if wasNeedsDecision {
			out.Result = DeliveryPollNeedsDecision
			out.Reason = firstNonEmpty(run.Delivery.Reason, out.Reason)
		}
		return true
	}
	if !mergeabilityIssuePresent(status) {
		return false
	}
	reason := "PR não está mergeável: " + strings.TrimSpace(status.Mergeable)
	if strings.EqualFold(strings.TrimSpace(status.Mergeable), "CONFLICTING") {
		reason = "PR com conflito de merge"
	}
	if run.Conflict == nil {
		run.Conflict = &ConflictState{}
	}
	run.Conflict.Status = "paused"
	run.Conflict.LastError = reason
	out.Result = DeliveryPollChecksFailed
	out.Reason = reason
	p.persistNeedsDecision(run, truncateReason(reason, 120), DecisionBlockerConflict)
	if wasNeedsDecision {
		out.Result = DeliveryPollNeedsDecision
		out.Reason = firstNonEmpty(run.Delivery.Reason, out.Reason)
	}
	return true
}

// delegatedPRPass orquestra a passagem única de review/CI e arma o auto-merge
// nativo quando pronto. Nunca faz merge direto.
func (p *Pipeline) delegatedPRPass(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64, resume bool, origin passOrigin) (delegatedOutcome, error) {
	out, err := p.prReviewPass(ctx, run, trace, budget, resume, origin)
	if err != nil {
		if errors.Is(err, ErrDeliveryPending) {
			if p.needsDecisionStillActive(run, out) {
				return delegatedOutcome{
					Result: DeliveryPollNeedsDecision,
					Reason: firstNonEmpty(out.Reason, deliveryReason(run), err.Error()),
				}, err
			}
			p.ensurePRReview(run)
			return delegatedOutcome{Result: out.Result, Reason: out.Reason}, err
		}
		return delegatedOutcome{}, err
	}
	if out.Merged {
		if _, err := p.recordPRMerged(ctx, run, out.Status); err != nil {
			return delegatedOutcome{}, err
		}
		return delegatedOutcome{Merged: true, Result: DeliveryPollMerged, Reason: "PR mergeado pelo host"}, nil
	}
	// Push/conflito/refresh vence a prontidão: o head mudou e precisa de nova
	// passagem antes de armar auto-merge.
	if out.Changed {
		p.ensurePRReview(run)
		reason := strings.TrimSpace(out.Reason)
		if reason == "" {
			reason = "nova passagem necessária"
		}
		return delegatedOutcome{Result: DeliveryPollChanged, Reason: reason}, fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	if out.Ready {
		if guardErr := p.ensurePublishedHeadForMerge(ctx, run, out.Status); guardErr != nil {
			p.ensurePRReview(run)
			return delegatedOutcome{Result: DeliveryPollChecksPending, Reason: strings.TrimSpace(guardErr.Error())}, guardErr
		}
	}
	if StackMergeLocked(run) && (out.Ready || out.AlreadyArmed) {
		p.ensurePRReview(run)
		reason := stackMergeBlockedReason(run)
		return delegatedOutcome{Result: DeliveryPollChecksPending, Reason: reason}, fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	if out.AlreadyArmed && out.Ready {
		return p.enableAutoMerge(ctx, run, out.Status)
	}
	if out.Ready {
		return p.enableAutoMerge(ctx, run, out.Status)
	}
	if p.needsDecisionStillActive(run, out) {
		reason := firstNonEmpty(out.Reason, deliveryReason(run), defaultNeedsDecisionReason)
		return delegatedOutcome{Result: DeliveryPollNeedsDecision, Reason: reason}, fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	reason := strings.TrimSpace(out.Reason)
	if reason == "" {
		reason = "PR aguardando aprovação ou CI"
	}
	p.ensurePRReviewWithReason(run, reason)
	result := out.Result
	if result == "" {
		result = DeliveryPollChecksPending
	}
	return delegatedOutcome{Result: result, Reason: reason}, fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
}
