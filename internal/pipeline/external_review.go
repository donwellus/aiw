package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/config"
	hostgithub "github.com/donwellus/aiw/internal/host/github"
	"github.com/donwellus/aiw/internal/reviewers"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

type externalReviewOutcome struct {
	Handled bool
	Fixed   bool
}

// externalItemOutcome é o desfecho local de publicação de um item de feedback.
// Outcome é FIXED, DEFENDED ou SKIP; Text é o corpo publicado nos dois
// primeiros.
type externalItemOutcome struct {
	Outcome string
	Text    string
}

type externalVerdict struct {
	Decision      string
	Commit        string
	CommitPresent bool
	Reply         string
	ItemOutcomes  map[string]externalItemOutcome
	Details       string
}

// externalAggregateFeedbackID identifica o item sintético usado para publicar
// um único comentário de topo por rodada. Ele nunca é gravado em Processed.
const externalAggregateFeedbackID = "external-review:aggregate"

// externalDecisionRequiredReply é a mensagem mínima de conflito quando o
// veredito não traz DETAILS.
const externalDecisionRequiredReply = "aiw: este ponto aguarda decisão humana."

// externalConflictReply monta a mensagem global de uma rodada em conflito. O
// DETAILS do veredito é a fonte principal; o REPLY global não é usado.
func externalConflictReply(decision, details string) string {
	message := externalDecisionRequiredReply
	if decision = strings.TrimSpace(decision); decision != "" {
		message = fmt.Sprintf("aiw: review externo retornou %s; este ponto aguarda decisão humana.", decision)
	}
	if details = strings.TrimSpace(details); details != "" {
		message += "\n\n" + details
	}
	return message
}

// externalLimitMessage mantém a mensagem histórica e acrescenta a indicação de
// decisão humana.
func externalLimitMessage(maxRounds int) string {
	return fmt.Sprintf("review externo excedeu %d rodada(s); este ponto aguarda decisão humana.", maxRounds)
}

// externalDecisionPendingReason é o motivo estável de uma entrega parada por
// feedback em pending_decision.
const externalDecisionPendingReason = "feedback externo aguardando decisão humana"

func externalDecisionPendingError() error {
	return fmt.Errorf("%w: %s", ErrDeliveryPending, externalDecisionPendingReason)
}

func (p *Pipeline) externalReviewMode() string {
	return codebase.ExternalReviewMode(p.Cfg)
}

// externalReviewer resolve o reviewer pelo host do codebase, nunca pela source
// da tarefa. O slug owner/repo vem de run.PRURL e, como fallback, do remote do
// codebase.
func (p *Pipeline) externalReviewer(ctx context.Context, run *RunState) (source.PullRequestReviewer, error) {
	if p.externalReviewMode() == "ignore" {
		return nil, nil
	}
	if err := codebase.ValidateExternalReviewMode(p.Cfg, run.CodebaseProvider); err != nil {
		return nil, err
	}
	if p.reviewerFn != nil {
		return p.reviewerFn(run)
	}
	slug, ok := hostgithub.SlugFromPullRequestURL(strings.TrimSpace(run.PRURL))
	if !ok {
		if remote := remoteEfetivo(run); remote != "" {
			if raw, exists, err := worktree.RemoteURL(ctx, run.Repo, remote); err == nil && exists {
				slug, ok = hostgithub.SlugFromRemote(raw)
			}
		}
	}
	if !ok {
		return nil, fmt.Errorf(
			"delivery.external_review: %s exige PR GitHub em run.PRURL ou codebase.remote GitHub (PRURL=%q)",
			p.externalReviewMode(), run.PRURL,
		)
	}
	return hostgithub.NewReviewer(slug, nil), nil
}

func (p *Pipeline) externalState(run *RunState) *ExternalReviewState {
	if run.ExternalReview == nil {
		run.ExternalReview = &ExternalReviewState{}
	}
	return run.ExternalReview
}

func (p *Pipeline) pendingExternalFeedback(run *RunState, feedback []source.PullRequestFeedback) []source.PullRequestFeedback {
	state := p.externalState(run)
	processed := make(map[string]bool, len(state.Processed))
	for _, id := range state.Processed {
		processed[id] = true
	}
	allowlist := externalBotAllowlist(p.Cfg.Delivery.ExternalReviewBots)
	pending := make([]source.PullRequestFeedback, 0, len(feedback))
	for _, item := range feedback {
		if processed[item.ID] || strings.TrimSpace(item.Body) == "" {
			continue
		}
		if externalFeedbackIsBot(item) && !allowlist[strings.ToLower(strings.TrimSpace(item.Author))] {
			continue
		}
		pending = append(pending, item)
	}
	return pending
}

// externalBotAllowlist normaliza logins de bots de review liberados. A
// comparação é pelo login completo e case-insensitive: `dependabot` não libera
// `dependabot[bot]`.
func externalBotAllowlist(logins []string) map[string]bool {
	allowlist := make(map[string]bool, len(logins))
	for _, login := range logins {
		if key := strings.ToLower(strings.TrimSpace(login)); key != "" {
			allowlist[key] = true
		}
	}
	return allowlist
}

func externalFeedbackIsBot(item source.PullRequestFeedback) bool {
	return item.IsBot || externalBotLogin(item.Author)
}

func externalBotLogin(login string) bool {
	login = strings.ToLower(strings.TrimSpace(login))
	return strings.HasSuffix(login, "[bot]")
}

func (p *Pipeline) handleExternalReview(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, reviewer source.PullRequestReviewer, pr source.PullRequest, request externalReviewRequest, budget float64) (externalReviewOutcome, error) {
	queue := p.buildExternalQueue(run, request)
	pending := queue.Items
	if len(pending) == 0 {
		if run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0 {
			run.ExternalReview.PendingDecision = nil
			p.save(run, p.runDir(run))
		}
		return externalReviewOutcome{}, nil
	}
	state := p.externalState(run)
	// Sem feedback novo (todo item já registrado em pending_decision), a
	// passagem não reanalisa a decisão — inclusive em resume/merge explícito.
	if queue.allRegistered() {
		if p.prunePendingDecision(run, pending) {
			p.save(run, p.runDir(run))
		}
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:          DeliveryStatusNeedsDecision,
			Round:           state.Rounds,
			ReviewOrigin:    ReviewOriginExternal,
			Reason:          externalDecisionPendingReason,
			DecisionBlocker: DecisionBlockerExternal,
		})
		return externalReviewOutcome{Handled: true}, externalDecisionPendingError()
	}
	maxRounds := p.Cfg.Delivery.MaxFixRounds
	if maxRounds <= 0 {
		maxRounds = 3
	}
	if state.Rounds >= maxRounds {
		message := externalLimitMessage(maxRounds)
		path := p.workArtifact(run, "external-review-limit.md")
		p.writeWork(run, "external-review-limit.md", "# Review externo bloqueado\n\n"+message+"\n\n## Feedback pendente\n\n"+externalFeedbackText(pending)+"\n")
		state.ConflictPath = path
		p.setExternalPendingDecision(run, pending)
		p.emitExternalRoundStarted(run, state.Rounds, len(pending))
		p.emitExternalRoundEnded(run, state.Rounds, "LIMIT", "limit", len(pending), nil)
		limitReason := "limite de rodadas do review externo"
		if run.Delivery != nil && run.Delivery.Status == DeliveryStatusNeedsDecision {
			// Mesmo estado: não reinicia started_at nem reemite transição, mas o
			// motivo observável passa a ser o limite e o estado alterado
			// (ConflictPath/PendingDecision) deve ser persistido mesmo quando o
			// motivo não muda.
			run.Delivery.Reason = limitReason
			run.Delivery.Round = state.Rounds
			run.Delivery.ReviewOrigin = ReviewOriginExternal
			run.Delivery.WorktreeInUse = false
			run.Delivery.WorktreeReason = ""
			run.Delivery.DecisionBlocker = DecisionBlockerExternal
			p.save(run, p.runDir(run))
		} else {
			p.transitionDeliveryState(run, DeliveryTransition{
				Status:          DeliveryStatusNeedsDecision,
				Round:           state.Rounds,
				ReviewOrigin:    ReviewOriginExternal,
				Reason:          limitReason,
				WorktreeInUse:   false,
				WorktreeReason:  "",
				DecisionBlocker: DecisionBlockerExternal,
			})
		}
		p.replyExternalReview(ctx, reviewer, pr, pending, message, nil, "", true)
		appendEvent(p.runDir(run), "external_review.limit", map[string]any{"round": state.Rounds, "feedback": len(pending)})
		p.mirror(run)
		return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: %s", ErrDeliveryPending, message)
	}

	next := state.Rounds + 1
	reversible, err := p.beginDeliveryRound(ctx, run, wt, keepState(&run.ExternalReview),
		fmt.Sprintf("external-review-feedback-round-%d.md", next), fmt.Sprintf("external-review-round-%d.md", next), "test.log")
	if err != nil {
		return externalReviewOutcome{Handled: true}, err
	}
	previousDelivery := snapshotDeliveryState(run)
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:         DeliveryStatusFixing,
		Round:          next,
		ReviewOrigin:   ReviewOriginExternal,
		Reason:         "corretor corrigindo feedback de review",
		WorktreeInUse:  true,
		WorktreeReason: "corretor corrigindo feedback de review",
	})
	p.emitExternalRoundStarted(run, next, len(pending))
	outcome, err := p.runExternalReviewRound(ctx, run, trace, wt, reviewer, pr, request, queue, budget)
	err = reversible.settle(ctx, err)
	if errors.Is(err, ErrPauseRequested) {
		p.restoreDeliverySnapshot(run, previousDelivery, "pausa durante rodada de review externo")
	}
	return outcome, err
}

func (p *Pipeline) emitExternalRoundStarted(run *RunState, round, feedbackCount int) {
	appendEvent(p.runDir(run), "external_review.round.started", map[string]any{
		"round":         round,
		"review_origin": ReviewOriginExternal,
		"feedback":      feedbackCount,
	})
}

func (p *Pipeline) emitExternalRoundEnded(run *RunState, round int, verdict, outcome string, feedbackCount int, err error) {
	meta := map[string]any{
		"round":         round,
		"review_origin": ReviewOriginExternal,
		"verdict":       verdict,
		"outcome":       outcome,
		"feedback":      feedbackCount,
	}
	if err != nil {
		meta["error"] = err.Error()
	}
	appendEvent(p.runDir(run), "external_review.round.ended", meta)
}

func (p *Pipeline) runExternalReviewRound(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, reviewer source.PullRequestReviewer, pr source.PullRequest, request externalReviewRequest, queue externalQueue, budget float64) (out externalReviewOutcome, retErr error) {
	pending := queue.Items
	state := p.externalState(run)
	state.Rounds++
	round := state.Rounds
	feedbackCount := len(pending)
	outcomeKind := ""
	verdictName := ""
	defer func() {
		if verdictName == "" {
			verdictName = "UNKNOWN"
		}
		if errors.Is(retErr, ErrPauseRequested) {
			outcomeKind = "pause"
		}
		if outcomeKind == "" {
			if retErr != nil {
				outcomeKind = "error"
			} else {
				outcomeKind = "completed"
			}
		}
		p.emitExternalRoundEnded(run, round, verdictName, outcomeKind, feedbackCount, retErr)
	}()
	pendingFeedback := externalFeedbackText(pending)
	p.writeWork(run, fmt.Sprintf("external-review-feedback-round-%d.md", round), pendingFeedback)
	if err := p.runExternalCorrection(ctx, run, trace, round, pendingFeedback, budget); err != nil {
		return externalReviewOutcome{Handled: true}, err
	}
	verdict := parseExternalVerdict(p.readWork(run, fmt.Sprintf("external-review-round-%d.md", round)))
	state.LastDecision = verdict.Decision
	verdictName = verdict.Decision
	state.LastFeedbackAt = time.Now().UTC()
	if verdict.Decision == "FIXED" {
		// Até o push concluir, só o grupo 2 continua em espera: o grupo 1 volta
		// em Feedback na próxima passagem; o grupo 2 sumiria da fila.
		p.setExternalPendingDecision(run, queue.Held)
	}
	p.save(run, p.runDir(run))

	switch verdict.Decision {
	case "FIXED":
		firstText := p.readWork(run, fmt.Sprintf("external-review-round-%d.md", round))
		subject, failure := externalCommitSubject(verdict)
		if !failure.ok() {
			appendEvent(p.runDir(run), "external_review.commit_invalid", map[string]any{
				"round":    round,
				"attempt":  1,
				"reason":   failure.Reason,
				"detail":   failure.Detail,
				"blocked":  false,
				"feedback": len(pending),
			})
			finalVerdict, retrySubject, retryFailure, retryErr := p.retryExternalReviewCommit(
				ctx, run, trace, round, pendingFeedback, firstText, verdict, failure, budget,
			)
			if retryErr != nil {
				if !errors.Is(retryErr, ErrPauseRequested) {
					outcomeKind = "error"
					p.transitionExternalRestAfterFailure(run, "nova tentativa do corretor falhou")
				}
				return externalReviewOutcome{Handled: true}, retryErr
			}
			state.LastDecision = finalVerdict.Decision
			verdictName = finalVerdict.Decision
			p.save(run, p.runDir(run))
			if !retryFailure.ok() {
				outcomeKind = "commit_invalid"
				p.transitionExternalRestAfterFailure(run, "COMMIT: inválido após retry")
				return externalReviewOutcome{Handled: true}, p.blockExternalReviewCommit(run, round, retryFailure, pending)
			}
			verdict = finalVerdict
			subject = retrySubject
		}
		ok, log, err := p.runTestsWithRetry(ctx, run, trace, "external-correct", round, func(failedLog string) error {
			feedback := pendingFeedback + "\n\n" + testFailureFeedback(failedLog)
			return p.runExternalCorrection(ctx, run, trace, round, feedback, budget)
		})
		if err != nil {
			if !errors.Is(err, ErrPauseRequested) {
				outcomeKind = "tests_failed"
				p.transitionExternalRestAfterFailure(run, "testes falharam após correção de review")
			}
			return externalReviewOutcome{Handled: true}, err
		}
		if !ok {
			p.writeWork(run, "external-review-blocked.md", "# Review externo bloqueado\n\nOs testes falharam após a correção.\n\n```\n"+truncateForPrompt(log, 20000)+"\n```\n")
			p.mirror(run)
			outcomeKind = "tests_failed"
			p.transitionExternalRestAfterFailure(run, "testes falharam após correção de review")
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: testes falharam após correção de review externo", ErrDeliveryPending)
		}
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:         DeliveryStatusAnswering,
			Round:          round,
			ReviewOrigin:   ReviewOriginExternal,
			Reason:         "commit, push e respostas do review",
			WorktreeInUse:  true,
			WorktreeReason: "commit, push e respostas do review",
		})
		if _, err := p.snapshotDiff(run); err != nil {
			p.transitionExternalRestAfterFailure(run, "falha ao gerar diff da correção externa")
			return externalReviewOutcome{Handled: true}, err
		}
		committed, err := wt.Commit(ctx, subject)
		if err != nil {
			p.transitionExternalRestAfterFailure(run, "falha no commit da correção externa")
			return externalReviewOutcome{Handled: true}, err
		}
		if !committed {
			p.transitionExternalRestAfterFailure(run, "corretor externo não alterou o worktree")
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: corretor externo não alterou o worktree", ErrDeliveryPending)
		}
		if worktree.NormalizeRemote(wt.Remote) == "" {
			p.transitionExternalRestAfterFailure(run, "codebase local sem remote")
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: codebase local sem remote; correção de review externo exige remote", ErrDeliveryPending)
		}
		sha, err := wt.Head(ctx)
		if err != nil || strings.TrimSpace(sha) == "" {
			if err == nil {
				err = errors.New("SHA vazio")
			}
			p.transitionExternalRestAfterFailure(run, "falha ao obter SHA da correção externa")
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: obtendo SHA da correção externa: %v", ErrDeliveryPending, err)
		}
		sha = strings.TrimSpace(sha)
		if err := p.checkPushPins(ctx, run, wt, ""); err != nil {
			p.transitionExternalRestAfterFailure(run, "push da correção externa bloqueado")
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: push da correção externa: %v", ErrDeliveryPending, err)
		}
		if err := wt.Push(ctx); err != nil {
			p.transitionExternalRestAfterFailure(run, "falha no push da correção externa")
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: push da correção externa: %v", ErrDeliveryPending, err)
		}
		p.replyExternalReview(ctx, reviewer, pr, pending, verdict.Reply, verdict.ItemOutcomes, sha, false)
		p.markExternalProcessed(run, externalRecognizedFeedback(pending, verdict.ItemOutcomes))
		p.setExternalPendingDecision(run, queue.unresolved(verdict.ItemOutcomes))
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "external_review.fixed", map[string]any{"round": round, "feedback": len(pending)})
		p.mirror(run)
		p.requestExternalReReview(ctx, run, wt, reviewer, pr, pending, verdict.ItemOutcomes, round)
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:       DeliveryStatusWaitingCI,
			Round:        round,
			ReviewOrigin: ReviewOriginExternal,
			Reason:       "aguardando CI e nova revisão do PR",
		})
		outcomeKind = "fixed"
		return externalReviewOutcome{Handled: true, Fixed: true}, nil
	case "NO_ACTION":
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:         DeliveryStatusAnswering,
			Round:          round,
			ReviewOrigin:   ReviewOriginExternal,
			Reason:         "publicando respostas do review",
			WorktreeInUse:  true,
			WorktreeReason: "publicando respostas do review",
		})
		p.replyExternalReview(ctx, reviewer, pr, pending, verdict.Reply, verdict.ItemOutcomes, "", false)
		p.markExternalProcessed(run, externalRecognizedFeedback(pending, verdict.ItemOutcomes))
		p.setExternalPendingDecision(run, queue.unresolved(verdict.ItemOutcomes))
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "external_review.no_action", map[string]any{"round": round, "feedback": len(pending)})
		p.mirror(run)
		outcomeKind = "no_action"
		if request.BlockOnDecision && len(state.PendingDecision) > 0 {
			p.transitionDeliveryState(run, DeliveryTransition{
				Status:          DeliveryStatusNeedsDecision,
				Round:           round,
				ReviewOrigin:    ReviewOriginExternal,
				Reason:          externalDecisionPendingReason,
				DecisionBlocker: DecisionBlockerExternal,
			})
			return externalReviewOutcome{Handled: true}, externalDecisionPendingError()
		}
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:       DeliveryStatusWaitingCI,
			Round:        round,
			ReviewOrigin: ReviewOriginExternal,
			Reason:       "aguardando revisão após respostas",
		})
		return externalReviewOutcome{Handled: true}, nil
	default:
		message := externalConflictReply(verdict.Decision, verdict.Details)
		path := p.workArtifact(run, "external-review-conflict.md")
		p.writeWork(run, "external-review-conflict.md", "# Review externo exige decisão humana\n\nDECISION: "+verdict.Decision+"\n\n"+verdict.Details+"\n\n## Feedback\n\n"+externalFeedbackText(pending)+"\n")
		state.ConflictPath = path
		p.setExternalPendingDecision(run, pending)
		p.save(run, p.runDir(run))
		p.replyExternalReview(ctx, reviewer, pr, pending, message, nil, "", true)
		appendEvent(p.runDir(run), "external_review.conflict", map[string]any{"round": round, "decision": verdict.Decision})
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:          DeliveryStatusNeedsDecision,
			Round:           round,
			ReviewOrigin:    ReviewOriginExternal,
			Reason:          "review externo retornou " + verdict.Decision,
			DecisionBlocker: DecisionBlockerExternal,
		})
		p.mirror(run)
		outcomeKind = "conflict"
		return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: review externo exige mudança de requisitos/spec/plano; veja %s", ErrDeliveryPending, path)
	}
}

// transitionExternalRestAfterFailure deixa a run em repouso quando a rodada
// externa falha em caminhos que preservam o fluxo atual (testes falhando ou
// COMMIT: inválido), sem emitir manual_review em fluxo PR.
func (p *Pipeline) transitionExternalRestAfterFailure(run *RunState, reason string) {
	if run == nil || run.Delivery == nil {
		return
	}
	round := run.Delivery.Round
	if run.ExternalReview != nil {
		round = run.ExternalReview.Rounds
	}
	target := DeliveryStatusAwaitingReview
	switch p.mergeMode() {
	case MergeModeDelegated:
		target = DeliveryStatusPRReview
	case MergeModeAuto:
		target = DeliveryStatusWaitingCI
	}
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:       target,
		Round:        round,
		ReviewOrigin: ReviewOriginExternal,
		Reason:       reason,
	})
}

// externalCorrectionPrompt renderiza o prompt `external-correct` da rodada e
// devolve o caminho do artefato append-only correspondente.
func (p *Pipeline) externalCorrectionPrompt(run *RunState, round int, feedback string) (string, string, error) {
	data := p.promptData(run)
	data.ExternalFeedback = feedback
	data.ExternalPath = p.workArtifact(run, fmt.Sprintf("external-review-round-%d.md", round))
	data.ExternalRound = round
	prompt, err := p.renderPrompt(run, "external-correct", data)
	return prompt, data.ExternalPath, err
}

func (p *Pipeline) runExternalCorrection(
	ctx context.Context,
	run *RunState,
	trace telemetry.Trace,
	round int,
	feedback string,
	budget float64,
) error {
	prompt, artifactPath, err := p.externalCorrectionPrompt(run, round, feedback)
	if err != nil {
		return err
	}
	engineName, model := p.engineFor(run, "correct")
	res, err := p.callEngineNamed(ctx, run, trace, "deliver", "external-review", engineName, model, prompt, budget)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(artifactPath); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		if strings.TrimSpace(res.Output) == "" {
			return fmt.Errorf("engine %s não gerou external-review-round-%d.md", engineName, round)
		}
		p.writeWork(run, fmt.Sprintf("external-review-round-%d.md", round), res.Output+"\n")
	}
	return nil
}

// externalAggregateItem é um item sem thread selecionado para o comentário
// agregado da rodada, com o corpo já formatado para publicação.
type externalAggregateItem struct {
	Feedback source.PullRequestFeedback
	Body     string
}

func (p *Pipeline) replyExternalReview(ctx context.Context, reviewer source.PullRequestReviewer, pr source.PullRequest, feedback []source.PullRequestFeedback, reply string, outcomes map[string]externalItemOutcome, fixedSHA string, conflict bool) {
	if !p.externalReplyAllowed(conflict) {
		return
	}
	globalReply := strings.TrimSpace(reply)

	// Em conflito/limite a mensagem global é publicada em todos os pendentes; os
	// desfechos locais não são usados. Esse é o comportamento preservado da #135.
	if conflict {
		if globalReply == "" {
			globalReply = externalDecisionRequiredReply
		}
		threadItems := make([]source.PullRequestFeedback, 0, len(feedback))
		threadlessItems := make([]externalAggregateItem, 0, len(feedback))
		for _, item := range feedback {
			if strings.TrimSpace(item.ThreadID) != "" {
				threadItems = append(threadItems, item)
				continue
			}
			threadlessItems = append(threadlessItems, externalAggregateItem{Feedback: item})
		}
		for _, item := range threadItems {
			if err := reviewer.ReplyPullRequestFeedback(ctx, pr, item, globalReply); err != nil {
				p.Log.Warn("falha ao responder review externo", "feedback", item.ID, "error", err)
			}
		}
		if len(threadlessItems) == 0 {
			return
		}
		aggregate := source.PullRequestFeedback{
			ID:   externalAggregateFeedbackID,
			Kind: "comment",
		}
		if err := reviewer.ReplyPullRequestFeedback(ctx, pr, aggregate, externalAggregateReply(globalReply, threadlessItems)); err != nil {
			p.Log.Warn("falha ao responder review externo", "feedback", externalAggregateFeedbackID, "error", err)
		}
		return
	}

	threadlessItems := make([]externalAggregateItem, 0, len(feedback))
	for _, item := range feedback {
		outcome, ok := outcomes[item.ID]
		if !ok {
			continue
		}
		if outcome.Outcome != "FIXED" && outcome.Outcome != "DEFENDED" {
			continue
		}
		body := strings.TrimSpace(outcome.Text)
		if body == "" {
			continue
		}
		if outcome.Outcome == "FIXED" && strings.TrimSpace(fixedSHA) != "" {
			body += "\n\nCorrigido em " + strings.TrimSpace(fixedSHA) + "."
		}
		if strings.TrimSpace(item.ThreadID) != "" {
			if err := reviewer.ReplyPullRequestFeedback(ctx, pr, item, body); err != nil {
				p.Log.Warn("falha ao responder review externo", "feedback", item.ID, "error", err)
			}
			continue
		}
		threadlessItems = append(threadlessItems, externalAggregateItem{Feedback: item, Body: body})
	}
	if len(threadlessItems) == 0 {
		return
	}
	aggregate := source.PullRequestFeedback{
		ID:   externalAggregateFeedbackID,
		Kind: "comment",
	}
	if err := reviewer.ReplyPullRequestFeedback(ctx, pr, aggregate, externalAggregateReply(globalReply, threadlessItems)); err != nil {
		p.Log.Warn("falha ao responder review externo", "feedback", externalAggregateFeedbackID, "error", err)
	}
}

// externalAggregateReply monta o único comentário de topo da rodada para os
// itens sem thread já filtrados (publicáveis). O REPLY global é apenas
// cabeçalho opcional, nunca corpo por item.
func externalAggregateReply(reply string, items []externalAggregateItem) string {
	var builder strings.Builder
	if header := strings.TrimSpace(reply); header != "" {
		builder.WriteString(header)
		builder.WriteString("\n\n")
	}
	builder.WriteString("Itens de feedback sem thread nesta rodada:")
	for _, entry := range items {
		item := entry.Feedback
		builder.WriteString("\n- ")
		builder.WriteString(item.ID)
		if author := strings.TrimSpace(item.Author); author != "" {
			fmt.Fprintf(&builder, " (%s)", author)
		}
		if url := strings.TrimSpace(item.URL); url != "" {
			builder.WriteString(" " + url)
		}
		if body := strings.TrimSpace(entry.Body); body != "" {
			builder.WriteString(" — " + body)
		}
	}
	return builder.String()
}

// externalRecognizedFeedback devolve apenas os itens com desfecho local
// reconhecido (FIXED, DEFENDED ou SKIP). Itens sem ITEM_REPLY permanecem
// pendentes para a próxima rodada.
func externalRecognizedFeedback(feedback []source.PullRequestFeedback, outcomes map[string]externalItemOutcome) []source.PullRequestFeedback {
	if len(outcomes) == 0 {
		return nil
	}
	out := make([]source.PullRequestFeedback, 0, len(feedback))
	for _, item := range feedback {
		if _, ok := outcomes[item.ID]; ok {
			out = append(out, item)
		}
	}
	return out
}

// requestExternalReReview pede nova revisão apenas aos autores de itens
// `FIXED` desta rodada. Humanos são pedidos em lote via `gh pr edit
// --add-reviewer`; bots recebem o comando configurado por login como comentário
// de topo. Falhas nunca bloqueiam a entrega.
func (p *Pipeline) requestExternalReReview(ctx context.Context, run *RunState, wt *worktree.Worktree, reviewer source.PullRequestReviewer, pr source.PullRequest, feedback []source.PullRequestFeedback, outcomes map[string]externalItemOutcome, round int) {
	type botRequester struct {
		login string
	}
	seen := make(map[string]bool, len(feedback))
	humans := make([]string, 0, len(feedback))
	bots := make([]botRequester, 0, len(feedback))
	for _, item := range feedback {
		outcome, ok := outcomes[item.ID]
		if !ok || outcome.Outcome != "FIXED" {
			continue
		}
		login := strings.TrimSpace(item.Author)
		if login == "" {
			continue
		}
		key := strings.ToLower(login)
		if seen[key] {
			continue
		}
		seen[key] = true
		if externalFeedbackIsBot(item) {
			bots = append(bots, botRequester{login: login})
			continue
		}
		humans = append(humans, login)
	}

	if len(humans) > 0 {
		fields := map[string]any{"round": round, "kind": "human", "reviewers": humans}
		if err := reviewers.Request(ctx, wt.Path, run.PRURL, humans); err != nil {
			p.Log.Warn("falha ao pedir nova revisão", "reviewers", humans, "error", err)
			fields["status"] = "failed"
			fields["error"] = err.Error()
		} else {
			fields["status"] = "requested"
		}
		appendEvent(p.runDir(run), "external_review.rereview", fields)
	}

	for _, bot := range bots {
		fields := map[string]any{"round": round, "kind": "bot", "reviewers": []string{bot.login}}
		command, ok := config.ExternalReviewBotCommand(p.Cfg.Delivery.ExternalReviewBotCommands, bot.login)
		if !ok {
			p.Log.Warn("bot sem comando de nova revisão configurado", "reviewer", bot.login)
			fields["status"] = "skipped"
			fields["reason"] = "bot_command_missing"
			appendEvent(p.runDir(run), "external_review.rereview", fields)
			continue
		}
		synthetic := source.PullRequestFeedback{ID: "external-review:rereview", Kind: "comment"}
		if err := reviewer.ReplyPullRequestFeedback(ctx, pr, synthetic, command); err != nil {
			p.Log.Warn("falha ao pedir nova revisão de bot", "reviewer", bot.login, "error", err)
			fields["status"] = "failed"
			fields["error"] = err.Error()
		} else {
			fields["status"] = "requested"
		}
		appendEvent(p.runDir(run), "external_review.rereview", fields)
	}
}

func (p *Pipeline) externalReplyAllowed(conflict bool) bool {
	switch strings.ToLower(strings.TrimSpace(p.Cfg.Delivery.ExternalReply)) {
	case "never":
		return false
	case "auto":
		return true
	default:
		return !conflict
	}
}

func (p *Pipeline) markExternalProcessed(run *RunState, feedback []source.PullRequestFeedback) {
	state := p.externalState(run)
	existing := make(map[string]bool, len(state.Processed))
	for _, id := range state.Processed {
		existing[id] = true
	}
	for _, item := range feedback {
		if item.ID == "" || existing[item.ID] {
			continue
		}
		state.Processed = append(state.Processed, item.ID)
		existing[item.ID] = true
	}
}

// setExternalPendingDecision grava os IDs reais do feedback que aguarda decisão
// humana. O agregado sintético e IDs vazios nunca entram. A lista segura a
// passagem periódica (externalQueue.allRegistered); não marca itens como
// tratados, papel de Processed.
func (p *Pipeline) setExternalPendingDecision(run *RunState, feedback []source.PullRequestFeedback) {
	state := p.externalState(run)
	ids := make([]string, 0, len(feedback))
	seen := make(map[string]bool, len(feedback))
	for _, item := range feedback {
		id := item.ID
		if strings.TrimSpace(id) == "" || id == externalAggregateFeedbackID || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		state.PendingDecision = nil
		return
	}
	state.PendingDecision = ids
}

func externalFeedbackText(feedback []source.PullRequestFeedback) string {
	var builder strings.Builder
	for _, item := range feedback {
		location := item.Kind
		if item.Path != "" {
			location += " " + item.Path
			if item.Line > 0 {
				location += fmt.Sprintf(":%d", item.Line)
			}
		}
		fmt.Fprintf(&builder, "### %s — %s", item.ID, location)
		if item.Author != "" {
			fmt.Fprintf(&builder, " (%s)", item.Author)
		}
		if item.State != "" {
			fmt.Fprintf(&builder, " [%s]", item.State)
		}
		builder.WriteString("\n\n")
		builder.WriteString(truncateForPrompt(item.Body, 12000))
		builder.WriteString("\n\n")
	}
	return strings.TrimSpace(builder.String())
}

func parseExternalVerdict(text string) externalVerdict {
	verdict := externalVerdict{
		Decision:     "NEEDS_CLARIFICATION",
		ItemOutcomes: map[string]externalItemOutcome{},
	}
	lines := strings.Split(text, "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "DECISION:"):
			verdict.Decision = normalizeExternalDecision(strings.TrimSpace(line[len("DECISION:"):]))
		case strings.HasPrefix(upper, "COMMIT:"):
			verdict.Commit = strings.TrimSpace(line[len("COMMIT:"):])
			verdict.CommitPresent = true
		case strings.HasPrefix(upper, "ITEM_REPLY:"):
			payload := strings.TrimSpace(line[len("ITEM_REPLY:"):])
			parts := strings.SplitN(payload, "|", 3)
			if len(parts) != 3 {
				continue
			}
			id := strings.TrimSpace(parts[0])
			outcome := strings.ToUpper(strings.TrimSpace(parts[1]))
			itemText := strings.TrimSpace(parts[2])
			if id == "" || outcome == "" {
				continue
			}
			switch outcome {
			case "FIXED", "DEFENDED":
				if itemText == "" {
					continue
				}
			case "SKIP":
			default:
				continue
			}
			verdict.ItemOutcomes[id] = externalItemOutcome{Outcome: outcome, Text: itemText}
		case strings.HasPrefix(upper, "REPLY:"):
			verdict.Reply = strings.TrimSpace(line[len("REPLY:"):])
		}
	}
	if idx := strings.Index(strings.ToUpper(text), "DETAILS:"); idx >= 0 {
		verdict.Details = strings.TrimSpace(text[idx+len("DETAILS:"):])
	}
	return verdict
}

// externalCommitSubject extrai e valida o assunto devolvido em `COMMIT:`.
func externalCommitSubject(verdict externalVerdict) (string, commitSubjectFailure) {
	if !verdict.CommitPresent {
		return "", commitSubjectFailure{Reason: "missing", Detail: "COMMIT: ausente"}
	}
	return normalizeCommitSubject(verdict.Commit)
}

// retryExternalReviewCommit faz a única nova chamada ao corretor na mesma
// rodada, combinando a primeira resposta, o artefato relido e o stdout para
// que o último DECISION/COMMIT vença. Não incrementa Rounds.
func (p *Pipeline) retryExternalReviewCommit(
	ctx context.Context,
	run *RunState,
	trace telemetry.Trace,
	round int,
	feedback string,
	firstText string,
	first externalVerdict,
	failure commitSubjectFailure,
	budget float64,
) (externalVerdict, string, commitSubjectFailure, error) {
	prompt, _, err := p.externalCorrectionPrompt(run, round, feedback)
	if err != nil {
		return first, "", failure, err
	}
	retryPrompt := prompt + commitSubjectRetryInstruction(failure)
	engineName, model := p.engineFor(run, "correct")
	res, err := p.callEngineNamed(ctx, run, trace, "deliver", "external-review", engineName, model, retryPrompt, budget)
	if err != nil {
		return first, "", failure, err
	}
	combined := firstText + "\n" + p.readWork(run, fmt.Sprintf("external-review-round-%d.md", round)) + "\n" + res.Output
	verdict := parseExternalVerdict(combined)
	if verdict.Decision != "FIXED" {
		return verdict, "", commitSubjectFailure{
			Reason: "decision_changed",
			Detail: "decisão final após nova tentativa: " + verdict.Decision,
		}, nil
	}
	subject, subjectFailure := externalCommitSubject(verdict)
	return verdict, subject, subjectFailure, nil
}

// blockExternalReviewCommit bloqueia a rodada sem commit/push/resposta e
// registra o motivo da validação de COMMIT:.
func (p *Pipeline) blockExternalReviewCommit(run *RunState, round int, failure commitSubjectFailure, pending []source.PullRequestFeedback) error {
	reason := failure.Reason
	if reason == "" {
		reason = "invalid"
	}
	detail := failure.Detail
	var builder strings.Builder
	builder.WriteString("# Review externo bloqueado\n\n")
	builder.WriteString("A decisão FIXED exige um assunto de commit válido em `COMMIT:`.\n\n")
	fmt.Fprintf(&builder, "Motivo: %s\n", reason)
	if strings.TrimSpace(detail) != "" {
		fmt.Fprintf(&builder, "Detalhe: %s\n", detail)
	}
	builder.WriteString("\n## Feedback pendente\n\n")
	builder.WriteString(externalFeedbackText(pending))
	builder.WriteString("\n")
	p.writeWork(run, "external-review-blocked.md", builder.String())
	state := p.externalState(run)
	state.ConflictPath = p.workArtifact(run, "external-review-blocked.md")
	appendEvent(p.runDir(run), "external_review.commit_invalid", map[string]any{
		"round":    round,
		"attempt":  2,
		"reason":   reason,
		"detail":   detail,
		"blocked":  true,
		"feedback": len(pending),
	})
	p.save(run, p.runDir(run))
	p.mirror(run)
	return fmt.Errorf("%w: COMMIT: inválido (%s)", ErrDeliveryPending, reason)
}

func normalizeExternalDecision(value string) string {
	value = strings.ToUpper(strings.TrimSpace(value))
	value = strings.ReplaceAll(value, "-", "_")
	value = strings.ReplaceAll(value, " ", "_")
	switch value {
	case "FIXED", "NO_ACTION", "CONFLICT", "NEEDS_CLARIFICATION":
		return value
	default:
		return "NEEDS_CLARIFICATION"
	}
}
