package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

type conflictVerdict struct {
	Decision string
	Details  string
}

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
	if state.Attempts >= maxRounds {
		message := fmt.Sprintf("conflito de merge excedeu %d rodada(s)", maxRounds)
		p.writeWork(run, "conflict-limit.md", "# Conflito de merge bloqueado\n\n"+message+"\n")
		state.Status = "paused"
		state.LastError = message
		p.transitionDeliveryState(run, DeliveryTransition{
			Status:          DeliveryStatusNeedsDecision,
			Reason:          truncateReason(message, 120),
			DecisionBlocker: DecisionBlockerConflict,
		})
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "conflict.limit", map[string]any{"attempts": state.Attempts})
		p.mirror(run)
		return false, fmt.Errorf("%w: %s", ErrDeliveryPending, message)
	}

	round, err := p.beginDeliveryRound(ctx, run, wt, keepState(&run.Conflict),
		"conflict.md", fmt.Sprintf("conflict-round-%d.md", state.Attempts+1))
	if err != nil {
		return false, err
	}
	handled, err := p.runMergeConflictRound(ctx, run, trace, wt, status, budget)
	return handled, round.settle(ctx, err)
}

func (p *Pipeline) runMergeConflictRound(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, status prStatus, budget float64) (bool, error) {
	state := p.conflictState(run)
	baseRef := strings.TrimSpace(status.BaseRefName)
	if baseRef == "" {
		baseRef = baseBranch(ctx, run)
	}
	remote := remoteEfetivo(run)
	state.Attempts++
	state.BaseRef = baseRef
	state.Status = "resolving"
	state.LastError = ""
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "conflict.detected", map[string]any{"attempt": state.Attempts, "base": baseRef})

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
	conflicts, err := wt.MergeNoCommit(ctx, targetRef)
	if err != nil {
		return p.failConflict(ctx, run, wt, oldHead, state, fmt.Errorf("merge da base %s: %w", baseRef, err))
	}
	if len(conflicts) > 0 {
		state.Files = append([]string(nil), conflicts...)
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

	ok, log, err := p.runTests(ctx, run, trace)
	if err != nil {
		return p.failConflictNoAbort(run, state, err)
	}
	if !ok {
		p.writeWork(run, "conflict-blocked.md", "# Conflito de merge bloqueado\n\nOs testes falharam após a resolução.\n\n```\n"+truncateForPrompt(log, 20000)+"\n```\n")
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
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "conflict.resolved", map[string]any{"attempt": state.Attempts, "base": baseRef, "files": state.Files})
	p.mirror(run)
	return true, nil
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
	round := state.Attempts
	data := p.promptData(run)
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
	if err := wt.CommitMerge(ctx, conflicts...); err != nil {
		return failAfterReset(p, ctx, wt, oldHead, err, onFail)
	}
	if err := wt.RequireClean(ctx); err != nil {
		return afterCommitFail(fmt.Errorf("commit de merge deixou alterações não commitadas: %w", err))
	}
	appendEvent(p.runDir(run), "conflict.engine_resolved", map[string]any{"attempt": round, "base": baseRef, "files": conflicts})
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
