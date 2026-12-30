package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

type conflictVerdict struct {
	Decision string
	Details  string
}

const (
	ConflictEventAttemptsReset = "conflict.attempts.reset"

	ConflictResetReasonResolvedPushed       = "resolved_pushed"
	ConflictResetReasonExternalBaseResolved = "external_base_resolved"
)

func (p *Pipeline) resolveConflictsEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(p.Cfg.Delivery.ResolveConflicts)) {
	case "", "auto":
		return true
	default:
		return false
	}
}

func staleHead(status prStatus, fixedHead string) bool {
	return fixedHead != "" && status.State != "MERGED" && status.HeadRefOid != "" && status.HeadRefOid != fixedHead
}

func prHasConflict(status prStatus) bool {
	return strings.EqualFold(strings.TrimSpace(status.Mergeable), "CONFLICTING") ||
		strings.EqualFold(strings.TrimSpace(status.MergeStateStatus), "DIRTY")
}

func (p *Pipeline) conflictState(run *RunState) *ConflictState {
	if run.Conflict == nil {
		run.Conflict = &ConflictState{}
	}
	return run.Conflict
}

func (p *Pipeline) resolveMergeConflict(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, status prStatus, budget float64) (bool, error) {
	if !p.resolveConflictsEnabled() {
		return false, nil
	}
	wt.Remote = remoteEfetivo(run)
	state := p.conflictState(run)
	maxRounds := p.Cfg.Delivery.ConflictMaxRounds
	if maxRounds <= 0 {
		maxRounds = 2
	}
	if conflictLimitReached(run, state, maxRounds) {
		message := conflictLimitMessage(run, maxRounds)
		p.writeWork(run, "conflict-limit.md", "# Conflito de merge bloqueado\n\n"+message+"\n")
		state.Status = "paused"
		state.LastError = message
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:          DeliveryStatusNeedsDecision,
			Reason:          truncateReason(message, 120),
			DecisionBlocker: DecisionBlockerConflict,
		})
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "conflict.limit", map[string]any{
			"attempts":          state.Attempts,
			"lifetime_attempts": state.LifetimeAttempts,
			"round_seq":         state.RoundSeq,
		})
		p.mirror(run)
		return false, fmt.Errorf("%w: %s", ErrDeliveryPending, message)
	}

	if latestGuidance(run) != nil && state.PendingDecision {
		baseRef := strings.TrimSpace(status.BaseRefName)
		if baseRef == "" {
			baseRef = baseBranch(ctx, run)
		}
		currentHead := strings.TrimSpace(status.HeadRefOid)
		if currentHead == "" {
			if head, err := wt.Head(ctx); err == nil {
				currentHead = strings.TrimSpace(head)
			}
		}
		if guidanceConflictPendingBlocked(run, state, currentHead, baseRef) {
			message := "conflito de merge aguarda decisão humana; nova orientação ou mudança de head/base é necessária"
			state.Status = "paused"
			state.LastError = message
			p.setDeliveryStatus(run, "conflict")
			p.save(run, p.runDir(run))
			p.mirror(run)
			return false, fmt.Errorf("%w: %s", ErrDeliveryPending, message)
		}
	}

	seq := p.conflictNextRoundSeq(run, state)
	round, err := p.beginDeliveryRound(ctx, run, wt, keepState(&run.Conflict),
		"conflict.md", fmt.Sprintf("conflict-round-%d.md", seq))
	if err != nil {
		return false, err
	}
	handled, err := p.runMergeConflictRound(ctx, run, trace, wt, status, budget, seq)
	return handled, round.settle(ctx, err)
}

// conflictLimitMessage mantém a mensagem histórica e acrescenta o resumo da
// orientação vigente apenas quando ela existe.
func conflictLimitMessage(run *RunState, maxRounds int) string {
	message := fmt.Sprintf("conflito de merge excedeu %d rodada(s)", maxRounds)
	if details := guidancePauseDetails(run); details != "" {
		message += "\n\n" + details
	}
	return message
}

var conflictRoundArtifactRe = regexp.MustCompile(`^conflict-round-([0-9]+)\.md$`)

// conflictMaxArtifactSuffix encontra o maior sufixo N dos artefatos
// conflict-round-N.md no worktree (.aiw-run) e no diretório da run.
func (p *Pipeline) conflictMaxArtifactSuffix(run *RunState) int {
	maxSuffix := 0
	dirs := []string{filepath.Join(run.Worktree, ".aiw-run"), p.runDir(run)}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			match := conflictRoundArtifactRe.FindStringSubmatch(entry.Name())
			if match == nil {
				continue
			}
			n, err := strconv.Atoi(match[1])
			if err != nil || n <= maxSuffix {
				continue
			}
			maxSuffix = n
		}
	}
	return maxSuffix
}

// conflictNextRoundSeq devolve o próximo número sequencial de artefato de
// conflito para o estado persistido da run, onde Attempts conta as tentativas
// já concluídas. Runs antigas sem round_seq derivam de max(Attempts, maior
// sufixo de conflict-round-N.md encontrado no worktree e no diretório da run)
// + 1.
func (p *Pipeline) conflictNextRoundSeq(run *RunState, state *ConflictState) int {
	if state != nil && state.RoundSeq > 0 {
		return state.RoundSeq + 1
	}
	base := 0
	if state != nil {
		base = state.Attempts
	}
	if maxSuffix := p.conflictMaxArtifactSuffix(run); maxSuffix > base {
		base = maxSuffix
	}
	return base + 1
}

// conflictRoundSeqForCurrentAttempt deriva a sequência para um ConflictState
// efêmero cujo Attempts já representa a tentativa corrente (base sync, branch
// sync e delivery local). Não soma o Attempts corrente novamente: o primeiro
// conflito continua usando conflict-round-1.md, sem sobrescrever sufixos
// existentes.
func (p *Pipeline) conflictRoundSeqForCurrentAttempt(run *RunState, attempts int) int {
	previous := attempts - 1
	if previous < 0 {
		previous = 0
	}
	if maxSuffix := p.conflictMaxArtifactSuffix(run); maxSuffix > previous {
		previous = maxSuffix
	}
	return previous + 1
}

func (p *Pipeline) runMergeConflictRound(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, status prStatus, budget float64, seq int) (bool, error) {
	state := p.conflictState(run)
	baseRef := strings.TrimSpace(status.BaseRefName)
	if baseRef == "" {
		baseRef = baseBranch(ctx, run)
	}
	remote := remoteEfetivo(run)
	previousCumulative := state.CumulativeAttempts()
	state.Attempts++
	state.LifetimeAttempts = previousCumulative + 1
	state.CycleBaseCommit = ""
	if seq > 0 {
		state.RoundSeq = seq
	}
	state.PendingDecision = false
	state.PendingHead = ""
	state.PendingBase = ""
	state.BaseRef = baseRef
	state.Status = "resolving"
	state.LastError = ""
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "conflict.detected", map[string]any{"attempt": state.Attempts, "round_seq": state.RoundSeq, "base": baseRef})

	if remote != "" {
		if err := wt.Fetch(ctx, remote, baseRef); err != nil {
			return p.failConflict(ctx, run, wt, "", state, fmt.Errorf("fetch da base %s: %w", baseRef, err))
		}
	}
	oldHead, err := wt.Head(ctx)
	if err != nil {
		return p.failConflict(ctx, run, wt, "", state, err)
	}
	targetRef := remoteRef(run, baseRef)
	cycleBase := ""
	if targetRef != "" {
		if sha, rerr := wt.RevParse(ctx, targetRef); rerr == nil {
			cycleBase = strings.TrimSpace(sha)
		}
	}
	conflicts, err := wt.MergeNoCommit(ctx, targetRef)
	if err != nil {
		return p.failConflict(ctx, run, wt, oldHead, state, fmt.Errorf("merge da base %s: %w", baseRef, err))
	}
	if len(conflicts) > 0 {
		state.CycleBaseCommit = cycleBase
		state.Files = append([]string(nil), conflicts...)
		p.save(run, p.runDir(run))
		p.writeWork(run, "conflict.md", "# Conflito de merge\n\nBase: "+targetRef+"\n\n```\n"+strings.Join(conflicts, "\n")+"\n```\n")
		for _, file := range conflicts {
			if protectedConflictPath(file) {
				message := "conflito em arquivo de requisitos/spec/plano; decisão humana necessária: " + file
				return p.failConflict(ctx, run, wt, oldHead, state, errors.New(message))
			}
		}
		handled, err := p.resolveConflictWithEngine(ctx, run, trace, wt, baseRef, oldHead, conflicts, state, budget, nil)
		if err != nil {
			return handled, err
		}
	} else {
		if err := wt.AlignSubmodules(ctx); err != nil {
			return p.failConflict(ctx, run, wt, oldHead, state, fmt.Errorf("alinhando submódulos após merge da base %s: %w", baseRef, err))
		}
		merging, mergeErr := wt.HasMergeHead(ctx)
		if mergeErr != nil {
			return p.failConflict(ctx, run, wt, oldHead, state, mergeErr)
		}
		if merging {
			if err := wt.CommitMerge(ctx); err != nil {
				return p.failConflict(ctx, run, wt, oldHead, state, err)
			}
		}
	}

	ok, log, failure, err := p.runValidation(ctx, run, trace)
	if err != nil {
		return p.failConflictNoAbort(run, state, err)
	}
	if !ok {
		logPath := p.promptLogPathForFailure(run, failure)
		logBlock := p.digestLogBlock(run, "conflict.validation", logPath, log, 20000)
		if failure == "lint" {
			p.writeWork(run, "conflict-blocked.md", "# Conflito de merge bloqueado\n\nO lint local falhou após a resolução.\n\n```\n"+logBlock+"\n```\n")
			return p.failConflictNoAbort(run, state, errors.New("lint local falhou após resolver conflito de merge"))
		}
		p.writeWork(run, "conflict-blocked.md", "# Conflito de merge bloqueado\n\nOs testes falharam após a resolução.\n\n```\n"+logBlock+"\n```\n")
		return p.failConflictNoAbort(run, state, errors.New("testes falharam após resolver conflito de merge"))
	}
	if err := wt.RequireClean(ctx); err != nil {
		p.writeWork(run, "conflict-dirty.md", "# Entrega bloqueada: alterações não commitadas\n\n"+
			"O commit de merge não reflete todo o estado validado; o push foi bloqueado.\n\n```\n"+
			err.Error()+"\n```\n")
		return p.failConflictNoAbort(run, state, fmt.Errorf("testes deixaram alterações não commitadas; push bloqueado: %w", err))
	}
	if remote != "" {
		if err := p.checkPushPins(ctx, run, wt, baseRef); err != nil {
			return p.failConflictNoAbort(run, state, fmt.Errorf("push da resolução de conflito: %w", err))
		}
		if err := wt.Push(ctx); err != nil {
			return p.failConflictNoAbort(run, state, fmt.Errorf("push da resolução de conflito: %w", err))
		}
		if head, err := wt.Head(ctx); err == nil {
			p.setPushedHead(ctx, run, head)
		}
	}
	if baseSHA, err := wt.RevParse(ctx, targetRef); err == nil {
		run.BaseCommit = baseSHA
		wt.BaseCommit = baseSHA
		state.BaseCommit = baseSHA
	}
	state.Status = "resolved"
	state.ResolvedAt = time.Now().UTC()
	state.LastError = ""
	resolvedAttempt := state.Attempts
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "conflict.resolved", map[string]any{"attempt": resolvedAttempt, "base": baseRef, "files": state.Files})
	finalHead := ""
	if head, err := wt.Head(ctx); err == nil {
		finalHead = strings.TrimSpace(head)
	}
	if finalHead == "" {
		finalHead = oldHead
	}
	resetBase := strings.TrimSpace(state.CycleBaseCommit)
	if resetBase == "" {
		resetBase = strings.TrimSpace(state.BaseCommit)
	}
	p.resetConflictAttempts(run, state, ConflictResetReasonResolvedPushed, resetBase, finalHead)
	p.mirror(run)
	return true, nil
}

// resetConflictAttempts zera Attempts do ciclo atual preservando o contador
// cumulativo e registrando o reset. Retorna true se zerou.
func (p *Pipeline) resetConflictAttempts(run *RunState, state *ConflictState, reason, base, head string) bool {
	if state == nil || state.Attempts <= 0 {
		return false
	}
	base = strings.TrimSpace(base)
	head = strings.TrimSpace(head)
	if base != "" && head != "" &&
		strings.EqualFold(state.LastResetBase, base) &&
		strings.EqualFold(state.LastResetHead, head) {
		return false
	}
	before := state.Attempts
	cumulative := state.CumulativeAttempts()
	state.LifetimeAttempts = cumulative
	state.Attempts = 0
	state.LastResetBase = base
	state.LastResetHead = head
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), ConflictEventAttemptsReset, map[string]any{
		"reason":            reason,
		"attempts_before":   before,
		"attempts_after":    state.Attempts,
		"lifetime_attempts": state.LifetimeAttempts,
		"base":              base,
		"head":              head,
		"round_seq":         state.RoundSeq,
	})
	return true
}

// maybeResetConflictForExternalHead zera a contagem do ciclo quando o head
// externo contém a base que conflitava no ciclo (ancestralidade git).
func (p *Pipeline) maybeResetConflictForExternalHead(ctx context.Context, run *RunState, wt *worktree.Worktree, head string) bool {
	if run == nil || run.Conflict == nil {
		return false
	}
	state := run.Conflict
	head = strings.TrimSpace(head)
	base := strings.TrimSpace(state.CycleBaseCommit)
	if state.Attempts <= 0 || base == "" || head == "" || strings.EqualFold(base, head) {
		return false
	}
	if strings.EqualFold(state.LastResetBase, base) && strings.EqualFold(state.LastResetHead, head) {
		return false
	}
	if wt == nil {
		if strings.TrimSpace(run.Worktree) == "" {
			return false
		}
		if _, err := os.Stat(run.Worktree); err != nil {
			return false
		}
		wt = &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	}
	ancestor, err := wt.IsAncestor(ctx, base, head)
	if err != nil && strings.TrimSpace(wt.Remote) != "" && strings.TrimSpace(run.Branch) != "" {
		// Best-effort: no caminho de reconciliação o SHA externo pode ainda não
		// existir no object DB local; um fetch restrito da branch resolve.
		if fetchErr := wt.Fetch(ctx, wt.Remote, run.Branch); fetchErr == nil {
			ancestor, err = wt.IsAncestor(ctx, base, head)
		}
	}
	if err != nil || !ancestor {
		return false
	}
	return p.resetConflictAttempts(run, state, ConflictResetReasonExternalBaseResolved, base, head)
}

func (p *Pipeline) resolveConflictWithEngine(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, baseRef, oldHead string, conflicts []string, state *ConflictState, budget float64, onFail func(error) (bool, error)) (bool, error) {
	defaultFail := onFail == nil
	if onFail == nil {
		onFail = func(err error) (bool, error) {
			return p.failConflict(ctx, run, wt, oldHead, state, err)
		}
	}
	afterCommitFail := onFail
	if defaultFail {
		afterCommitFail = func(err error) (bool, error) {
			return p.failConflictNoAbort(run, state, err)
		}
	}
	round := state.RoundSeq
	if round <= 0 {
		// Aqui só chegam estados efêmeros (base/branch sync, delivery local),
		// cujo Attempts já inclui a tentativa corrente; o caminho persistido
		// (resolveMergeConflict/runMergeConflictRound) já define RoundSeq.
		round = p.conflictRoundSeqForCurrentAttempt(run, state.Attempts)
		state.RoundSeq = round
	}
	data := p.promptData(run)
	data.Guidance = currentGuidanceText(run)
	data.ConflictFiles = strings.Join(conflicts, "\n")
	data.ConflictPath = p.workArtifact(run, fmt.Sprintf("conflict-round-%d.md", round))
	data.ConflictRound = round
	prompt, err := p.renderPrompt(run, "conflict-correct", data)
	if err != nil {
		return failAfterReset(p, ctx, wt, oldHead, err, onFail)
	}
	engineName, model := p.engineFor(run, "correct")
	res, err := p.callEngineNamed(ctx, run, trace, "deliver", "conflict", engineName, model, prompt, budget)
	if errors.Is(err, ErrPauseRequested) {
		if rbErr := p.abortMergeAndReset(context.WithoutCancel(ctx), wt, oldHead); rbErr != nil {
			return onFail(fmt.Errorf("desfazendo merge interrompido pela pausa: %w", rbErr))
		}
		return false, err
	}
	if err != nil {
		return failAfterReset(p, ctx, wt, oldHead, err, onFail)
	}
	artifactPath := data.ConflictPath
	if _, statErr := os.Stat(artifactPath); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return failAfterReset(p, ctx, wt, oldHead, statErr, onFail)
		}
		if strings.TrimSpace(res.Output) == "" {
			return failAfterReset(p, ctx, wt, oldHead, fmt.Errorf("engine %s não gerou %s", engineName, filepath.Base(artifactPath)), onFail)
		}
		p.writeWork(run, fmt.Sprintf("conflict-round-%d.md", round), res.Output+"\n")
	}
	verdict := parseConflictVerdict(p.readWork(run, fmt.Sprintf("conflict-round-%d.md", round)))
	if verdict.Decision != "RESOLVED" {
		if state == run.Conflict && latestGuidance(run) != nil {
			state.PendingDecision = true
			state.PendingHead = oldHead
			state.PendingBase = baseRef
			p.save(run, p.runDir(run))
		}
		p.writeWork(run, "conflict.md", "# Conflito de merge exige decisão\n\nDECISION: "+verdict.Decision+"\n\n"+verdict.Details+"\n\n## Arquivos\n\n```\n"+strings.Join(conflicts, "\n")+"\n```\n")
		return failAfterReset(p, ctx, wt, oldHead, errors.New("resolvedor não concluiu o conflito: "+verdict.Decision), onFail)
	}
	for _, file := range conflicts {
		fullPath := filepath.Join(run.Worktree, file)
		info, statErr := os.Stat(fullPath)
		if statErr == nil && !info.Mode().IsRegular() {
			// Caminhos de submódulo (gitlink) aparecem como diretório no
			// worktree; a resolução do conflito é o ajuste do índice, sem
			// marcadores de conflito textuais para verificar.
			continue
		}
		data, err := os.ReadFile(fullPath)
		if err != nil {
			return failAfterReset(p, ctx, wt, oldHead, err, onFail)
		}
		if hasConflictMarkers(string(data)) {
			return failAfterReset(p, ctx, wt, oldHead, fmt.Errorf("marcadores de conflito permanecem em %s", file), onFail)
		}
	}
	if err := wt.Add(ctx, conflicts...); err != nil {
		return failAfterReset(p, ctx, wt, oldHead, err, onFail)
	}
	remaining, err := wt.ConflictFiles(ctx)
	if err != nil {
		return failAfterReset(p, ctx, wt, oldHead, err, onFail)
	}
	if len(remaining) > 0 {
		return failAfterReset(p, ctx, wt, oldHead, fmt.Errorf("conflitos ainda não resolvidos em %s", strings.Join(remaining, ", ")), onFail)
	}
	if err := wt.AlignSubmodules(ctx, conflicts...); err != nil {
		return failAfterReset(p, ctx, wt, oldHead, err, onFail)
	}
	if strings.TrimSpace(state.BaseMergeSHA) != "" {
		if err := wt.CommitBaseMerge(ctx, state.BaseMergeSHA); err != nil {
			return failAfterReset(p, ctx, wt, oldHead, err, onFail)
		}
	} else if err := wt.CommitMerge(ctx, conflicts...); err != nil {
		return failAfterReset(p, ctx, wt, oldHead, err, onFail)
	}
	if err := wt.RequireClean(ctx); err != nil {
		return afterCommitFail(fmt.Errorf("commit de merge deixou alterações não commitadas: %w", err))
	}
	if state == run.Conflict {
		state.PendingDecision = false
		state.PendingHead = ""
		state.PendingBase = ""
	}
	appendEvent(p.runDir(run), "conflict.engine_resolved", map[string]any{"attempt": state.Attempts, "round_seq": round, "base": baseRef, "files": conflicts})
	p.mirror(run)
	return true, nil
}

func failAfterReset(p *Pipeline, ctx context.Context, wt *worktree.Worktree, oldHead string, err error, onFail func(error) (bool, error)) (bool, error) {
	if rbErr := p.abortMergeAndReset(ctx, wt, oldHead); rbErr != nil {
		err = errors.Join(err, rbErr)
	}
	return onFail(err)
}

// failConflict aborta o merge em andamento (falhas pré-commit) e finaliza a run.
func (p *Pipeline) failConflict(ctx context.Context, run *RunState, wt *worktree.Worktree, oldHead string, state *ConflictState, err error) (bool, error) {
	if rbErr := p.abortMergeAndReset(ctx, wt, oldHead); rbErr != nil {
		err = errors.Join(err, rbErr)
	}
	return p.finishConflictFailure(run, state, err)
}

// failConflictNoAbort é usado depois que CommitMerge teve sucesso: não existe
// mais MERGE_HEAD e abortar não se aplica.
func (p *Pipeline) failConflictNoAbort(run *RunState, state *ConflictState, err error) (bool, error) {
	return p.finishConflictFailure(run, state, err)
}

func (p *Pipeline) finishConflictFailure(run *RunState, state *ConflictState, err error) (bool, error) {
	state.Status = "paused"
	state.LastError = err.Error()
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:          DeliveryStatusNeedsDecision,
		Reason:          truncateReason("conflito de merge: "+err.Error(), 120),
		DecisionBlocker: DecisionBlockerConflict,
	})
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "conflict.failed", map[string]any{"attempt": state.Attempts, "error": err.Error()})
	p.mirror(run)
	return true, fmt.Errorf("%w: conflito de merge: %v", ErrDeliveryPending, err)
}

func (p *Pipeline) abortMergeAndReset(ctx context.Context, wt *worktree.Worktree, oldHead string) error {
	if wt == nil || strings.TrimSpace(oldHead) == "" {
		return nil
	}
	if err := wt.AbortMergeAndReset(ctx, oldHead); err != nil {
		p.Log.Warn("falha ao abortar merge e restaurar HEAD", "error", err)
		return err
	}
	return nil
}

func protectedConflictPath(path string) bool {
	switch strings.ToLower(filepath.Clean(path)) {
	case "intake.md", "spec.md", "plan.md":
		return true
	default:
		return false
	}
}

func hasConflictMarkers(value string) bool {
	for _, line := range strings.Split(value, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "<<<<<<<") || strings.HasPrefix(line, "=======") || strings.HasPrefix(line, ">>>>>>>") {
			return true
		}
	}
	return false
}

func parseConflictVerdict(text string) conflictVerdict {
	verdict := conflictVerdict{Decision: "CONFLICT"}
	upper := strings.ToUpper(text)
	if idx := strings.Index(upper, "DETAILS:"); idx >= 0 {
		verdict.Details = strings.TrimSpace(text[idx+len("DETAILS:"):])
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToUpper(line), "DECISION:") {
			value := strings.ToUpper(strings.TrimSpace(line[len("DECISION:"):]))
			switch value {
			case "RESOLVED":
				verdict.Decision = "RESOLVED"
			case "CONFLICT", "NEEDS_CLARIFICATION":
				verdict.Decision = value
			default:
				verdict.Decision = "CONFLICT"
			}
			break
		}
	}
	return verdict
}
