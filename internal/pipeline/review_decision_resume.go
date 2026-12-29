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

func decisionResumePendingReason(run *RunState) string {
	if run != nil && run.ExternalReview != nil && run.ExternalReview.DecisionResume != nil {
		dr := run.ExternalReview.DecisionResume
		if isActiveDecisionResumePhase(dr.Phase) {
			return fmt.Sprintf("decision_resume phase=%s amendment_id=%s", dr.Phase, dr.AmendmentID)
		}
	}
	return externalDecisionPendingReason
}

func decisionResumeActiveError(run *RunState) error {
	return fmt.Errorf("%w: %s", ErrDeliveryPending, decisionResumePendingReason(run))
}

const decisionResumeFixingReason = "corrigindo itens aceitos na decisão"

// decisionResumeBlockedError distingue estruturalmente um bloqueio persistido
// da retomada (que já transicionou a entrega para needs_decision) de pausa ou
// erro comum de engine/validação/commit, sem depender apenas de
// errors.Is(err, ErrDeliveryPending).
type decisionResumeBlockedError struct {
	err error
}

func (e *decisionResumeBlockedError) Error() string {
	if e == nil || e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *decisionResumeBlockedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func isDecisionResumeBlockedError(err error) bool {
	var blocked *decisionResumeBlockedError
	return errors.As(err, &blocked)
}

func decisionResumeBlockedTransitionReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "bloqueio na retomada de decisão"
	}
	return "retomada de decisão bloqueada: " + reason
}

func (p *Pipeline) enterDecisionResumeFixing(run *RunState) {
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:         DeliveryStatusFixing,
		ReviewOrigin:   ReviewOriginExternal,
		Reason:         decisionResumeFixingReason,
		WorktreeInUse:  true,
		WorktreeReason: decisionResumeFixingReason,
	})
}

func (p *Pipeline) transitionDecisionResumeBlocked(run *RunState, reason string) {
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:          DeliveryStatusNeedsDecision,
		ReviewOrigin:    ReviewOriginExternal,
		Reason:          decisionResumeBlockedTransitionReason(reason),
		DecisionBlocker: DecisionBlockerExternal,
	})
}

// restoreDecisionResumeDelivery desfaz a entrada em fixing quando a retomada é
// interrompida por pausa/erro comum. Restaura o snapshot apenas se ele for não
// ativo; snapshot ausente/ativo cai no fallback needs_decision para nunca
// deixar a run parada em um estado ativo.
func (p *Pipeline) restoreDecisionResumeDelivery(run *RunState, snapshot *DeliveryState) {
	if snapshot != nil && strings.TrimSpace(snapshot.Status) != "" && !IsActiveDeliveryStatus(snapshot.Status) {
		p.restoreDeliverySnapshot(run, snapshot, "")
		return
	}
	reason := decisionResumePendingReason(run)
	if strings.TrimSpace(reason) == "" {
		reason = externalDecisionPendingReason
	}
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:          DeliveryStatusNeedsDecision,
		ReviewOrigin:    ReviewOriginExternal,
		Reason:          reason,
		DecisionBlocker: DecisionBlockerExternal,
	})
}

// settleDecisionResumePendingDelivery garante que uma retomada concluída com
// itens ainda pendentes de decisão humana não fique persistida em fixing.
func (p *Pipeline) settleDecisionResumePendingDelivery(run *RunState) {
	if run == nil || run.ExternalReview == nil || len(run.ExternalReview.PendingDecision) == 0 {
		return
	}
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:          DeliveryStatusNeedsDecision,
		ReviewOrigin:    ReviewOriginExternal,
		Reason:          externalDecisionPendingReason,
		DecisionBlocker: DecisionBlockerExternal,
	})
}

func batchDecisionsForResume(run *RunState, dr *ExternalReviewDecisionResume) []ExternalReviewDecision {
	if run == nil || run.ExternalReview == nil || dr == nil {
		return nil
	}
	previewID := ""
	if amendment, ok := amendmentByID(run.ExternalReview, dr.AmendmentID); ok {
		previewID = amendment.PreviewID
	}
	out := make([]ExternalReviewDecision, 0)
	for _, decision := range run.ExternalReview.Decisions {
		if decision.AmendmentID == dr.AmendmentID {
			out = append(out, decision)
			continue
		}
		if previewID != "" && decision.PreviewID == previewID {
			out = append(out, decision)
		}
	}
	return out
}

func acceptedDecisionsForResume(run *RunState, dr *ExternalReviewDecisionResume) []ExternalReviewDecision {
	acceptedSet := map[string]bool{}
	for _, id := range dr.AcceptedItemIDs {
		acceptedSet[id] = true
	}
	batch := batchDecisionsForResume(run, dr)
	out := make([]ExternalReviewDecision, 0, len(dr.AcceptedItemIDs))
	for _, decision := range batch {
		if decision.Action == ReviewDecisionAccept && acceptedSet[decision.ItemID] {
			out = append(out, decision)
		}
	}
	return out
}

func acceptedFeedbackText(decisions []ExternalReviewDecision) string {
	items := make([]source.PullRequestFeedback, 0, len(decisions))
	for _, decision := range decisions {
		if decision.Feedback != nil {
			items = append(items, *decision.Feedback)
			continue
		}
		items = append(items, source.PullRequestFeedback{ID: decision.ItemID, Kind: "review", Body: decision.Reason})
	}
	return externalFeedbackText(items)
}

// strictExternalDecision devolve a última linha DECISION do texto (mesma
// precedência de parseExternalVerdict) e se ela é um veredito reconhecido.
func strictExternalDecision(text string) (string, bool) {
	decision := ""
	found := false
	valid := false
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		upper := strings.ToUpper(line)
		if !strings.HasPrefix(upper, "DECISION:") {
			continue
		}
		value := strings.ToUpper(strings.TrimSpace(line[len("DECISION:"):]))
		value = strings.ReplaceAll(value, "-", "_")
		value = strings.ReplaceAll(value, " ", "_")
		decision = value
		found = true
		switch value {
		case "FIXED", "NO_ACTION", "CONFLICT", "NEEDS_CLARIFICATION":
			valid = true
		default:
			valid = false
		}
	}
	if !found {
		return "", false
	}
	return decision, valid
}

// runDecisionResume executa a retomada condicional persistida em
// ExternalReview.DecisionResume. Devolve handled=true quando havia retomada.
func (p *Pipeline) runDecisionResume(ctx context.Context, run *RunState, trace telemetry.Trace, opts Options, budget float64) (bool, error) {
	if run == nil || run.ExternalReview == nil || run.ExternalReview.DecisionResume == nil {
		return false, nil
	}
	dr := run.ExternalReview.DecisionResume
	if dr.Phase == DecisionResumePhaseCompleted {
		run.ExternalReview.DecisionResume = nil
		p.save(run, p.runDir(run))
		p.settleDecisionResumePendingDelivery(run)
		return true, nil
	}
	if !isActiveDecisionResumePhase(dr.Phase) {
		return false, nil
	}

	previousDelivery := snapshotDeliveryState(run)
	p.enterDecisionResumeFixing(run)

	handleErr := func(err error) (bool, error) {
		if !isDecisionResumeBlockedError(err) {
			p.restoreDecisionResumeDelivery(run, previousDelivery)
		}
		return true, err
	}

	resumedFromProportionalBlocked := dr.Phase == DecisionResumePhaseProportionalBlocked
	var resumeErr error
	switch dr.Phase {
	case DecisionResumePhasePendingCorrection, DecisionResumePhaseCorrectionBlocked:
		resumeErr = p.runDecisionCorrectionRound(ctx, run, dr, trace, budget)
	case DecisionResumePhaseValidating:
		// segue para a validação proporcional abaixo.
	case DecisionResumePhaseProportionalBlocked:
		appendEvent(p.runDir(run), "external_review.proportional_resumed", map[string]any{
			"attempt":      dr.ProportionalAttempts + 1,
			"items":        append([]string(nil), dr.AcceptedItemIDs...),
			"amendment_id": dr.AmendmentID,
		})
	default:
		resumeErr = fmt.Errorf("%w: fase de decision_resume desconhecida: %s", ErrDeliveryPending, dr.Phase)
	}
	if resumeErr != nil {
		return handleErr(resumeErr)
	}
	if dr.Phase == DecisionResumePhaseValidating || dr.Phase == DecisionResumePhaseProportionalBlocked {
		// Retomada explícita de proportional_blocked não chama o corretor:
		// apenas reexecuta a validação proporcional sobre o worktree atual.
		if err := p.runDecisionProportionalValidation(ctx, run, dr, trace, budget, !resumedFromProportionalBlocked); err != nil {
			return handleErr(err)
		}
	}
	p.settleDecisionResumePendingDelivery(run)
	return true, nil
}

func (p *Pipeline) runDecisionCorrectionRound(ctx context.Context, run *RunState, dr *ExternalReviewDecisionResume, trace telemetry.Trace, budget float64) error {
	dr.CorrectionAttempts++
	dr.Phase = DecisionResumePhasePendingCorrection
	dr.LastError = ""
	dr.ArtifactPath = ""
	p.save(run, p.runDir(run))
	accepted := acceptedDecisionsForResume(run, dr)
	batch := batchDecisionsForResume(run, dr)
	feedback := acceptedFeedbackText(accepted)
	humanDecisions := reviewDecisionHumanDecisions(batch)
	artifactName := fmt.Sprintf("external-review-decision-round-%d.md", dr.CorrectionAttempts)
	appendEvent(p.runDir(run), "external_review.decision_correction", map[string]any{
		"items":                   append([]string(nil), dr.AcceptedItemIDs...),
		"amendment_id":            dr.AmendmentID,
		"consumes_max_fix_rounds": false,
		"attempt":                 dr.CorrectionAttempts,
		"phase":                   DecisionResumePhasePendingCorrection,
	})
	if err := p.runExternalCorrectionRound(ctx, run, trace, dr.CorrectionAttempts, artifactName, feedback, humanDecisions, budget); err != nil {
		return err
	}
	artifactText := p.readWork(run, artifactName)
	decision, valid := strictExternalDecision(artifactText)
	verdict := parseExternalVerdict(artifactText)
	state := p.externalState(run)
	state.LastDecision = verdict.Decision
	state.LastFeedbackAt = time.Now().UTC()
	if !valid {
		reason := "invalid_verdict"
		verdict.Decision = strings.TrimSpace(decision)
		if verdict.Decision == "" {
			verdict.Decision = "INVALID"
		}
		return p.blockDecisionCorrection(run, dr, reason, verdict, verdict.Details, "external-review-decision-blocked.md")
	}
	verdict.Decision = decision
	switch decision {
	case "FIXED":
		subject, failure := externalCommitSubject(verdict)
		if !failure.ok() {
			appendEvent(p.runDir(run), "external_review.commit_invalid", map[string]any{
				"attempt": 1,
				"reason":  failure.Reason,
				"detail":  failure.Detail,
				"blocked": false,
				"items":   append([]string(nil), dr.AcceptedItemIDs...),
			})
			finalVerdict, retrySubject, retryFailure, retryErr := p.retryDecisionCorrectionCommit(
				ctx, run, trace, dr, artifactName, feedback, humanDecisions, artifactText, verdict, failure, budget,
			)
			if retryErr != nil {
				return retryErr
			}
			state.LastDecision = finalVerdict.Decision
			if !retryFailure.ok() {
				reason := triggerReasonForRetryFailure(retryFailure.Reason)
				artifactName := decisionCorrectionArtifactForReason(reason)
				return p.blockDecisionCorrection(run, dr, reason, finalVerdict, retryFailure.Detail, artifactName)
			}
			verdict = finalVerdict
			subject = retrySubject
		}
		replyTexts := map[string]string{}
		for _, id := range dr.AcceptedItemIDs {
			outcome, ok := verdict.ItemOutcomes[id]
			if !ok || outcome.Outcome != "FIXED" || strings.TrimSpace(outcome.Text) == "" {
				return p.blockDecisionCorrection(run, dr, "incomplete_item_replies", verdict,
					fmt.Sprintf("item %s sem ITEM_REPLY FIXED", id), "external-review-decision-blocked.md")
			}
			replyTexts[id] = outcome.Text
		}
		dr.LastVerdict = "FIXED"
		dr.CommitSubject = subject
		dr.ItemReplyTexts = replyTexts
		dr.LastError = ""
		dr.ArtifactPath = ""
		dr.Phase = DecisionResumePhaseValidating
		p.save(run, p.runDir(run))
		return nil
	case "NO_ACTION":
		return p.blockDecisionCorrection(run, dr, "no_action", verdict, verdict.Details, "external-review-decision-no-action.md")
	case "CONFLICT":
		return p.blockDecisionCorrection(run, dr, "conflict", verdict, verdict.Details, "external-review-decision-conflict.md")
	case "NEEDS_CLARIFICATION":
		return p.blockDecisionCorrection(run, dr, "needs_clarification", verdict, verdict.Details, "external-review-decision-blocked.md")
	default:
		return p.blockDecisionCorrection(run, dr, "invalid_verdict", verdict, verdict.Details, "external-review-decision-blocked.md")
	}
}

func (p *Pipeline) retryDecisionCorrectionCommit(
	ctx context.Context,
	run *RunState,
	trace telemetry.Trace,
	dr *ExternalReviewDecisionResume,
	artifactName, feedback, humanDecisions, firstText string,
	first externalVerdict,
	failure commitSubjectFailure,
	budget float64,
) (externalVerdict, string, commitSubjectFailure, error) {
	prompt, _, err := p.externalCorrectionPromptRound(run, dr.CorrectionAttempts, artifactName, feedback, humanDecisions)
	if err != nil {
		return first, "", failure, err
	}
	retryPrompt := prompt + commitSubjectRetryInstruction(failure)
	engineName, model := p.engineFor(run, "correct")
	res, err := p.callEngineNamed(ctx, run, trace, "deliver", "external-review", engineName, model, retryPrompt, budget)
	if err != nil {
		return first, "", failure, err
	}
	combined := firstText + "\n" + p.readWork(run, artifactName) + "\n" + res.Output
	decision, valid := strictExternalDecision(combined)
	verdict := parseExternalVerdict(combined)
	if !valid {
		verdict.Decision = decision
		if strings.TrimSpace(verdict.Decision) == "" {
			verdict.Decision = "INVALID"
		}
		return verdict, "", commitSubjectFailure{
			Reason: "invalid_verdict",
			Detail: "veredito final inválido após nova tentativa: " + decision,
		}, nil
	}
	if decision != "FIXED" {
		verdict.Decision = decision
		return verdict, "", commitSubjectFailure{
			Reason: retryReasonForDecision(decision),
			Detail: "decisão final após nova tentativa: " + decision,
		}, nil
	}
	verdict.Decision = decision
	subject, subjectFailure := externalCommitSubject(verdict)
	return verdict, subject, subjectFailure, nil
}

func retryReasonForDecision(decision string) string {
	switch strings.ToUpper(strings.TrimSpace(decision)) {
	case "CONFLICT":
		return "conflict"
	case "NEEDS_CLARIFICATION":
		return "needs_clarification"
	case "NO_ACTION":
		return "no_action"
	default:
		return "invalid_verdict"
	}
}

func triggerReasonForRetryFailure(reason string) string {
	switch reason {
	case "conflict", "needs_clarification", "no_action", "invalid_verdict":
		return reason
	default:
		return "commit_invalid"
	}
}

func decisionCorrectionArtifactForReason(reason string) string {
	switch reason {
	case "conflict":
		return "external-review-decision-conflict.md"
	case "no_action":
		return "external-review-decision-no-action.md"
	default:
		return "external-review-decision-blocked.md"
	}
}

func decisionCorrectionBlockedArtifact(verdict externalVerdict, reason, detail string) string {
	var builder strings.Builder
	builder.WriteString("# Review externo bloqueado (decisão humana)\n\n")
	fmt.Fprintf(&builder, "Motivo: %s\n", reason)
	if strings.TrimSpace(verdict.Decision) != "" {
		fmt.Fprintf(&builder, "DECISION: %s\n", verdict.Decision)
	}
	if strings.TrimSpace(detail) != "" {
		fmt.Fprintf(&builder, "\nDETAILS:\n%s\n", detail)
	}
	if strings.TrimSpace(verdict.Details) != "" && verdict.Details != detail {
		fmt.Fprintf(&builder, "\nDetalhes do veredito:\n%s\n", verdict.Details)
	}
	return builder.String()
}

func (p *Pipeline) blockDecisionCorrection(run *RunState, dr *ExternalReviewDecisionResume, reason string, verdict externalVerdict, detail, artifactName string) error {
	p.writeWork(run, artifactName, decisionCorrectionBlockedArtifact(verdict, reason, detail))
	dr.Phase = DecisionResumePhaseCorrectionBlocked
	dr.LastError = reason
	if strings.TrimSpace(verdict.Decision) != "" {
		dr.LastVerdict = verdict.Decision
	}
	dr.ArtifactPath = p.workArtifact(run, artifactName)
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "external_review.decision_correction_blocked", map[string]any{
		"reason":        reason,
		"amendment_id":  dr.AmendmentID,
		"items":         append([]string(nil), dr.AcceptedItemIDs...),
		"artifact_path": dr.ArtifactPath,
	})
	p.transitionDecisionResumeBlocked(run, reason)
	p.mirror(run)
	return &decisionResumeBlockedError{err: fmt.Errorf("%w: rodada de decisão bloqueada (%s); veja %s", ErrDeliveryPending, reason, dr.ArtifactPath)}
}

func parseProportionalReview(text string) (string, []string) {
	decision := ""
	blockers := make([]string, 0)
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "DECISION:"):
			decision = strings.ToUpper(strings.TrimSpace(line[len("DECISION:"):]))
		case strings.HasPrefix(upper, "BLOCKING:"):
			blockers = append(blockers, line)
		}
	}
	return decision, blockers
}

func proportionalBlockedArtifact(reason, detail string, blockers []string, attempt int) string {
	var builder strings.Builder
	builder.WriteString("# Validação proporcional bloqueada\n\n")
	fmt.Fprintf(&builder, "Tentativa: %d\n\nMotivo: %s\n", attempt, reason)
	if strings.TrimSpace(detail) != "" {
		builder.WriteString("\n## Detalhe\n\n")
		builder.WriteString(detail)
		builder.WriteString("\n")
	}
	if len(blockers) > 0 {
		builder.WriteString("\n## Bloqueadores\n\n")
		for _, blocker := range blockers {
			fmt.Fprintf(&builder, "- %s\n", blocker)
		}
	}
	return builder.String()
}

func (p *Pipeline) blockDecisionProportional(run *RunState, dr *ExternalReviewDecisionResume, reason, detail string, blockers []string, verdict string) error {
	artifactContent := proportionalBlockedArtifact(reason, detail, blockers, dr.ProportionalAttempts)
	p.writeWork(run, "external-review-proportional-blocked.md", artifactContent)
	dr.Phase = DecisionResumePhaseProportionalBlocked
	dr.LastError = reason
	if strings.TrimSpace(verdict) != "" {
		dr.LastVerdict = verdict
	}
	dr.ArtifactPath = p.workArtifact(run, "external-review-proportional-blocked.md")
	p.save(run, p.runDir(run))
	meta := map[string]any{
		"attempt":      dr.ProportionalAttempts,
		"reason":       reason,
		"items":        append([]string(nil), dr.AcceptedItemIDs...),
		"amendment_id": dr.AmendmentID,
	}
	if len(blockers) > 0 {
		meta["blockers"] = blockers
	}
	if strings.TrimSpace(detail) != "" {
		meta["detail"] = detail
	}
	appendEvent(p.runDir(run), "external_review.proportional_blocked", meta)
	p.transitionDecisionResumeBlocked(run, reason)
	p.mirror(run)
	return &decisionResumeBlockedError{err: fmt.Errorf("%w: validação proporcional bloqueada (%s); veja %s", ErrDeliveryPending, reason, dr.ArtifactPath)}
}

func (p *Pipeline) runDecisionProportionalValidation(ctx context.Context, run *RunState, dr *ExternalReviewDecisionResume, trace telemetry.Trace, budget float64, allowCorrectionRetry bool) error {
	dr.Phase = DecisionResumePhaseValidating
	dr.ProportionalAttempts++
	dr.LastError = ""
	dr.ArtifactPath = ""
	p.save(run, p.runDir(run))

	accepted := acceptedDecisionsForResume(run, dr)
	batch := batchDecisionsForResume(run, dr)
	feedback := acceptedFeedbackText(accepted)
	humanDecisions := reviewDecisionHumanDecisions(batch)
	artifactName := fmt.Sprintf("external-review-decision-round-%d.md", dr.CorrectionAttempts)
	if artifactName == "external-review-decision-round-0.md" {
		artifactName = "external-review-decision-round.md"
	}
	var (
		ok      bool
		log     string
		failure string
		err     error
	)
	if allowCorrectionRetry {
		ok, log, failure, err = p.runValidationWithRetry(ctx, run, trace, "deliver", dr.CorrectionAttempts, func(kind, failedLog string) error {
			retryFeedback := feedback + "\n\n" + p.validationFailureFeedback(run, kind, failedLog)
			return p.runExternalCorrectionRound(ctx, run, trace, dr.CorrectionAttempts, artifactName, retryFeedback, humanDecisions, budget)
		})
	} else {
		ok, log, failure, err = p.runValidation(ctx, run, trace)
	}
	if err != nil {
		return err
	}
	if !ok {
		logPath := p.promptLogPathForFailure(run, failure)
		logBlock := p.digestLogBlock(run, "review_decision.validation", logPath, log, 20000)
		return p.blockDecisionProportional(run, dr, "tests_failed", logBlock, nil, "")
	}

	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	diff, err := wt.DiffFrom(ctx, dr.BaselineHead)
	if err != nil {
		return fmt.Errorf("gerando diff proporcional: %w", err)
	}
	data := p.promptData(run)
	data.Worktree = run.Worktree
	data.ProportionalDiff = diff
	data.ReviewDecisionSpec = p.readWork(run, "spec.md")
	data.ReviewDecisionPlan = p.readWork(run, "plan.md")
	data.HumanDecisions = reviewDecisionHumanDecisions(accepted)
	data.AmendmentID = dr.AmendmentID
	prompt, err := p.renderPrompt(run, "proportional-review", data)
	if err != nil {
		return err
	}
	engineName, model := p.engineFor(run, "review")
	res, err := p.callEngineNamed(ctx, run, trace, "deliver", "proportional-review", engineName, model, prompt, budget)
	if err != nil {
		return err
	}
	verdict, blockers := parseProportionalReview(res.Output)
	if verdict == "BLOCKED" {
		return p.blockDecisionProportional(run, dr, "review_blocked", res.Output, blockers, verdict)
	}
	if verdict != "APPROVED" || len(blockers) > 0 {
		return p.blockDecisionProportional(run, dr, "invalid_review_verdict", res.Output, blockers, verdict)
	}

	subject := strings.TrimSpace(dr.CommitSubject)
	if subject == "" {
		return p.blockDecisionProportional(run, dr, "commit_invalid", "assunto de commit ausente na retomada", nil, "FIXED")
	}
	committed, err := wt.Commit(ctx, subject)
	if err != nil {
		return p.blockDecisionProportional(run, dr, "commit_failed", err.Error(), nil, "APPROVED")
	}
	head, headErr := wt.Head(ctx)
	if headErr != nil || strings.TrimSpace(head) == "" {
		return fmt.Errorf("%w: obtendo SHA da correção por decisão: %v", ErrDeliveryPending, headErr)
	}
	head = strings.TrimSpace(head)
	if !committed && head == strings.TrimSpace(dr.BaselineHead) {
		return p.blockDecisionProportional(run, dr, "nothing_to_commit", "a correção não alterou o worktree", nil, "APPROVED")
	}
	if worktree.NormalizeRemote(wt.Remote) == "" {
		return fmt.Errorf("%w: codebase local sem remote; retomada de decisão exige remote", ErrDeliveryPending)
	}
	if err := p.checkPushPins(ctx, run, wt, ""); err != nil {
		return fmt.Errorf("%w: push da correção por decisão: %v", ErrDeliveryPending, err)
	}
	if err := wt.Push(ctx); err != nil {
		return fmt.Errorf("%w: push da correção por decisão: %v", ErrDeliveryPending, err)
	}
	sha, err := wt.Head(ctx)
	if err != nil || strings.TrimSpace(sha) == "" {
		if err == nil {
			err = errors.New("SHA vazio")
		}
		return fmt.Errorf("%w: obtendo SHA após push da correção por decisão: %v", ErrDeliveryPending, err)
	}
	sha = strings.TrimSpace(sha)

	reviewer, reviewerErr := p.externalReviewer(ctx, run)
	pr := source.PullRequest{
		ExternalID: prNumberFromURL(run.PRURL),
		URL:        run.PRURL,
		Branch:     run.Branch,
		TaskID:     run.Task.ExternalID,
	}
	if reviewerErr != nil {
		p.Log.Warn("falha ao resolver reviewer para resposta ACCEPT", "error", reviewerErr)
		for _, decision := range accepted {
			appendEvent(p.runDir(run), "external_review.reply_failed", map[string]any{
				"item_id": decision.ItemID,
				"action":  ReviewDecisionAccept,
				"phase":   "decision_accept",
				"error":   reviewerErr.Error(),
			})
		}
	} else {
		p.publishAcceptedDecisionReplies(ctx, run, dr, accepted, sha, reviewer, pr)
	}
	markProcessedIDs(run, append([]string(nil), dr.AcceptedItemIDs...))
	acceptedSet := map[string]bool{}
	for _, id := range dr.AcceptedItemIDs {
		acceptedSet[id] = true
	}
	if run.ExternalReview != nil {
		for i := range run.ExternalReview.Decisions {
			decision := &run.ExternalReview.Decisions[i]
			if decision.Action != ReviewDecisionAccept || !acceptedSet[decision.ItemID] {
				continue
			}
			if decision.AmendmentID != "" && decision.AmendmentID != dr.AmendmentID {
				continue
			}
			decision.Status = ReviewDecisionStatusFixed
			decision.FixedSHA = sha
		}
	}
	dr.Phase = DecisionResumePhaseCompleted
	dr.LastError = ""
	dr.ArtifactPath = ""
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "external_review.proportional_approved", map[string]any{
		"attempt":      dr.ProportionalAttempts,
		"items":        append([]string(nil), dr.AcceptedItemIDs...),
		"amendment_id": dr.AmendmentID,
		"sha":          sha,
	})
	appendEvent(p.runDir(run), "external_review.decision_items_fixed", map[string]any{
		"items":        append([]string(nil), dr.AcceptedItemIDs...),
		"amendment_id": dr.AmendmentID,
		"sha":          sha,
	})
	run.ExternalReview.DecisionResume = nil
	p.save(run, p.runDir(run))
	p.mirror(run)
	return nil
}

func acceptedReplyBody(text, amendmentID, sha string) string {
	body := strings.TrimSpace(text)
	if body == "" {
		body = "Correção aplicada conforme a emenda."
	}
	if strings.TrimSpace(amendmentID) != "" {
		body += "\n\nEmenda: " + strings.TrimSpace(amendmentID) + "."
	}
	if strings.TrimSpace(sha) != "" {
		body += "\n\nCorrigido em " + strings.TrimSpace(sha) + "."
	}
	return body
}

func (p *Pipeline) publishAcceptedDecisionReplies(ctx context.Context, run *RunState, dr *ExternalReviewDecisionResume, accepted []ExternalReviewDecision, sha string, reviewer source.PullRequestReviewer, pr source.PullRequest) {
	if run == nil || run.ExternalReview == nil || !p.externalReplyAllowed(false) || reviewer == nil {
		return
	}
	if len(accepted) == 0 {
		return
	}
	state := run.ExternalReview
	findIndex := func(itemID string) int {
		for i := range state.Decisions {
			d := &state.Decisions[i]
			if d.ItemID == itemID && d.Action == ReviewDecisionAccept {
				return i
			}
		}
		return -1
	}
	type threadlessEntry struct {
		index int
		body  string
		item  source.PullRequestFeedback
	}
	threadless := make([]threadlessEntry, 0)
	now := time.Now().UTC()
	for _, decision := range accepted {
		text := dr.ItemReplyTexts[decision.ItemID]
		body := acceptedReplyBody(text, dr.AmendmentID, sha)
		feedback := decision.Feedback
		if feedback == nil {
			feedback = &source.PullRequestFeedback{ID: decision.ItemID, Kind: "comment"}
		}
		if idx := findIndex(decision.ItemID); idx >= 0 && state.Decisions[idx].Feedback != nil && feedback.ThreadID == "" {
			feedback = state.Decisions[idx].Feedback
		}
		if strings.TrimSpace(feedback.ThreadID) != "" {
			if err := reviewer.ReplyPullRequestFeedback(ctx, pr, *feedback, body); err != nil {
				p.Log.Warn("falha ao responder item ACCEPT de review externo", "feedback", decision.ItemID, "error", err)
				appendEvent(p.runDir(run), "external_review.reply_failed", map[string]any{
					"item_id": decision.ItemID,
					"action":  ReviewDecisionAccept,
					"phase":   "decision_accept",
					"error":   err.Error(),
				})
				continue
			}
			if idx := findIndex(decision.ItemID); idx >= 0 {
				state.Decisions[idx].ReplyPublishedAt = now
			}
			continue
		}
		threadless = append(threadless, threadlessEntry{index: findIndex(decision.ItemID), body: body, item: *feedback})
	}
	if len(threadless) == 0 {
		return
	}
	var builder strings.Builder
	builder.WriteString("Itens de feedback sem thread corrigidos nesta rodada:")
	for _, entry := range threadless {
		builder.WriteString("\n- " + entry.item.ID)
		if author := strings.TrimSpace(entry.item.Author); author != "" {
			builder.WriteString(" (" + author + ")")
		}
		if url := strings.TrimSpace(entry.item.URL); url != "" {
			builder.WriteString(" " + url)
		}
		builder.WriteString(" — " + strings.ReplaceAll(entry.body, "\n", " "))
	}
	aggregate := source.PullRequestFeedback{ID: externalAggregateFeedbackID, Kind: "comment"}
	if err := reviewer.ReplyPullRequestFeedback(ctx, pr, aggregate, builder.String()); err != nil {
		p.Log.Warn("falha ao responder itens ACCEPT sem thread", "error", err)
		for _, entry := range threadless {
			appendEvent(p.runDir(run), "external_review.reply_failed", map[string]any{
				"item_id": entry.item.ID,
				"action":  ReviewDecisionAccept,
				"phase":   "decision_accept",
				"error":   err.Error(),
			})
		}
		return
	}
	for _, entry := range threadless {
		if entry.index >= 0 {
			state.Decisions[entry.index].ReplyPublishedAt = now
		}
	}
}
