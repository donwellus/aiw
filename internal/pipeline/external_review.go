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
	Decision     string
	Reply        string
	ItemOutcomes map[string]externalItemOutcome
	Details      string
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

func (p *Pipeline) handleExternalReview(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, reviewer source.PullRequestReviewer, pr source.PullRequest, feedback []source.PullRequestFeedback, budget float64) (externalReviewOutcome, error) {
	pending := p.pendingExternalFeedback(run, feedback)
	if len(pending) == 0 {
		if run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0 {
			run.ExternalReview.PendingDecision = nil
			p.save(run, p.runDir(run))
		}
		return externalReviewOutcome{}, nil
	}
	state := p.externalState(run)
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
		p.save(run, p.runDir(run))
		p.replyExternalReview(ctx, reviewer, pr, pending, message, nil, "", true)
		appendEvent(p.runDir(run), "external_review.limit", map[string]any{"round": state.Rounds, "feedback": len(pending)})
		p.mirror(run)
		return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: %s", ErrDeliveryPending, message)
	}

	state.Rounds++
	round := state.Rounds
	pendingFeedback := externalFeedbackText(pending)
	p.writeWork(run, fmt.Sprintf("external-review-feedback-round-%d.md", round), pendingFeedback)
	if err := p.runExternalCorrection(ctx, run, trace, round, pendingFeedback, budget); err != nil {
		return externalReviewOutcome{Handled: true}, err
	}
	verdict := parseExternalVerdict(p.readWork(run, fmt.Sprintf("external-review-round-%d.md", round)))
	state.LastDecision = verdict.Decision
	state.LastFeedbackAt = time.Now().UTC()
	p.save(run, p.runDir(run))

	switch verdict.Decision {
	case "FIXED":
		ok, log, err := p.runTestsWithRetry(ctx, run, trace, "external-correct", round, func(failedLog string) error {
			feedback := pendingFeedback + "\n\n" + testFailureFeedback(failedLog)
			return p.runExternalCorrection(ctx, run, trace, round, feedback, budget)
		})
		if err != nil {
			return externalReviewOutcome{Handled: true}, err
		}
		if !ok {
			p.writeWork(run, "external-review-blocked.md", "# Review externo bloqueado\n\nOs testes falharam após a correção.\n\n```\n"+truncateForPrompt(log, 20000)+"\n```\n")
			p.mirror(run)
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: testes falharam após correção de review externo", ErrDeliveryPending)
		}
		if _, err := p.snapshotDiff(run); err != nil {
			return externalReviewOutcome{Handled: true}, err
		}
		committed, err := wt.Commit(ctx, fmt.Sprintf("aiw: address external review (%s)", run.ID))
		if err != nil {
			return externalReviewOutcome{Handled: true}, err
		}
		if !committed {
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: corretor externo não alterou o worktree", ErrDeliveryPending)
		}
		if worktree.NormalizeRemote(wt.Remote) == "" {
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: codebase local sem remote; correção de review externo exige remote", ErrDeliveryPending)
		}
		sha, err := wt.Head(ctx)
		if err != nil || strings.TrimSpace(sha) == "" {
			if err == nil {
				err = errors.New("SHA vazio")
			}
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: obtendo SHA da correção externa: %v", ErrDeliveryPending, err)
		}
		sha = strings.TrimSpace(sha)
		if err := wt.Push(ctx); err != nil {
			return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: push da correção externa: %v", ErrDeliveryPending, err)
		}
		p.replyExternalReview(ctx, reviewer, pr, pending, verdict.Reply, verdict.ItemOutcomes, sha, false)
		p.markExternalProcessed(run, externalRecognizedFeedback(pending, verdict.ItemOutcomes))
		state.PendingDecision = nil
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "external_review.fixed", map[string]any{"round": round, "feedback": len(pending)})
		p.mirror(run)
		p.requestExternalReReview(ctx, run, wt, reviewer, pr, pending, verdict.ItemOutcomes, round)
		return externalReviewOutcome{Handled: true, Fixed: true}, nil
	case "NO_ACTION":
		p.replyExternalReview(ctx, reviewer, pr, pending, verdict.Reply, verdict.ItemOutcomes, "", false)
		p.markExternalProcessed(run, externalRecognizedFeedback(pending, verdict.ItemOutcomes))
		state.PendingDecision = nil
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "external_review.no_action", map[string]any{"round": round, "feedback": len(pending)})
		p.mirror(run)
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
		p.mirror(run)
		return externalReviewOutcome{Handled: true}, fmt.Errorf("%w: review externo exige mudança de requisitos/spec/plano; veja %s", ErrDeliveryPending, path)
	}
}

func (p *Pipeline) runExternalCorrection(
	ctx context.Context,
	run *RunState,
	trace telemetry.Trace,
	round int,
	feedback string,
	budget float64,
) error {
	data := p.promptData(run)
	data.ExternalFeedback = feedback
	data.ExternalPath = p.workArtifact(run, fmt.Sprintf("external-review-round-%d.md", round))
	data.ExternalRound = round
	prompt, err := p.renderPrompt(run, "external-correct", data)
	if err != nil {
		return err
	}
	engineName, model := p.engineFor(run, "correct")
	res, err := p.callEngineNamed(ctx, run, trace, "deliver", "external-review", engineName, model, prompt, budget)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(data.ExternalPath); statErr != nil {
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

// setExternalPendingDecision grava os IDs reais do feedback pendente de
// decisão humana. O agregado sintético e IDs vazios nunca entram; a lista é
// apenas observabilidade e não filtra a fila (Processed).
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
