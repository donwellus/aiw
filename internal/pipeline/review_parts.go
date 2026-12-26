package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
	"github.com/donwellus/aiw/prompts"
)

const reviewTestLogLimit = 30000

// applyReviewTestLog preenche o log de testes no dado de revisão com o extrato
// determinístico (linhas citadas, índice de falhas e métricas de bytes).
func (p *Pipeline) applyReviewTestLog(run *RunState, data *prompts.Data, testLog string) {
	logPath := p.workArtifact(run, "test.log")
	d := p.digestPromptLog(run, "review.test_log", logPath, testLog, reviewTestLogLimit)
	data.TestLog = d.Text
	data.TestLogTotalBytes = d.OriginalBytes
	data.TestLogShownBytes = d.ShownBytes
	data.TestLogTruncated = d.Truncated || d.Strategy != "full"
	data.TestLogStrategy = string(d.Strategy)
	data.TestLogFailureIndex = append([]string(nil), d.FailureIndex...)
	data.TestLogOmittedRanges = append([]string(nil), d.OmittedRanges...)
}

// removeReviewArtifact apaga o artefato alvo antes de uma chamada ao engine
// para que resíduos de rodadas anteriores não mascarem falha/fallback.
func (p *Pipeline) removeReviewArtifact(run *RunState, artifactName string) error {
	err := os.Remove(p.workArtifact(run, artifactName))
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// finalizeReviewArtifact lê o artefato produzido pelo engine nesta passada ou
// aplica fallback para a saída textual; sem nenhum dos dois retorna erro claro.
func (p *Pipeline) finalizeReviewArtifact(run *RunState, artifactName, output, engineName string) (string, error) {
	artifactPath := p.workArtifact(run, artifactName)
	content, err := os.ReadFile(artifactPath)
	if err == nil && strings.TrimSpace(string(content)) != "" {
		return string(content), nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if strings.TrimSpace(output) != "" {
		p.writeWork(run, artifactName, output+"\n")
		data, readErr := os.ReadFile(artifactPath)
		if readErr != nil {
			return "", readErr
		}
		return string(data), nil
	}
	return "", fmt.Errorf("engine %s não gerou %s nem retornou saída", engineName, artifactName)
}

func assembleReviewFinal(reviewBody, coverage string) string {
	body := strings.TrimRight(reviewBody, "\n")
	cov := strings.TrimRight(coverage, "\n")
	if body == "" {
		return cov + "\n"
	}
	return body + "\n\n" + cov + "\n"
}

func (p *Pipeline) reviewBaseData(run *RunState, testLog string, round, diffLen, limit int, decision reviewModeDecision, previousReview string) prompts.Data {
	data := p.promptData(run)
	p.applyReviewTestLog(run, &data, testLog)
	data.ReviewRound = round
	if round > 0 {
		data.CorrectionPath = p.workArtifact(run, fmt.Sprintf("correction-round-%d.md", round))
	}
	data.DiffTotalBytes = diffLen
	data.DiffLimitBytes = limit
	data.ReviewMode = decision.Mode
	data.PreviousReviewPath = previousReview
	return data
}

func (p *Pipeline) reviewStateFor(run *RunState, round int, currentTree string, decision reviewModeDecision, fullFiles []diffFile) reviewState {
	return reviewState{
		Version:       reviewStateVersion,
		Round:         round,
		Tree:          currentTree,
		BaseCommit:    run.BaseCommit,
		SpecSHA256:    decision.SpecSHA256,
		PlanSHA256:    decision.PlanSHA256,
		ReviewedFiles: diffFilePaths(fullFiles),
	}
}

func (p *Pipeline) emitReviewModeEvent(run *RunState, round int, decision reviewModeDecision) {
	fields := map[string]any{
		"round":        round,
		"mode":         decision.Mode,
		"reasons":      append([]string(nil), decision.Reasons...),
		"current_tree": decision.CurrentTree,
	}
	if decision.State != nil {
		fields["previous_round"] = decision.State.Round
		fields["previous_tree"] = decision.State.Tree
	}
	appendEvent(p.runDir(run), "review.mode", fields)
}

// runReviewDifference executa a re-revisão restrita à diferença entre a árvore
// da última revisão concluída e a árvore atual, conferindo bloqueios anteriores
// e preservando o diff completo apenas como consulta.
func (p *Pipeline) runReviewDifference(ctx context.Context, run *RunState, trace telemetry.Trace, round, limit int, diff string, fullFiles []diffFile, currentTree string, decision reviewModeDecision, previousReview, testLog, engineName, model string, budget float64, currentDiffHash string, blockersByID map[string]ReviewPendingBlocker, evidenceCandidates []ReviewEvidenceRecord) (reviewRunResult, error) {
	state := decision.State
	if state == nil {
		return reviewRunResult{}, errors.New("modo diferença sem estado revisado anterior")
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	delta, err := wt.DiffTrees(ctx, state.Tree, currentTree)
	if err != nil {
		return reviewRunResult{}, err
	}
	p.writeWork(run, ReviewDiffFile, delta)
	p.mirror(run)

	deltaFiles := sortDiffFiles(parseDiffFiles(delta))
	deltaSet := diffPathSet(deltaFiles)
	rawByDelta := diffRawSectionsByPath(delta)
	previousBlockers := p.resolveReviewBlockers(run, round, nil)
	_, pendingVerify := classifyPreviousBlockers(previousBlockers, deltaSet)
	supportFiles := reviewSupportFiles(previousBlockers, state.ReviewedFiles, deltaSet)
	deltaIndex := formatDiffIndex(deltaFiles)
	fullIndex := formatDiffIndex(fullFiles)
	deltaItems := make([]string, 0, len(deltaFiles))
	for _, f := range deltaFiles {
		deltaItems = append(deltaItems, f.Path)
	}

	seenCoverage := map[string]bool{}
	for _, f := range deltaFiles {
		seenCoverage[f.Path] = true
	}
	var previousCoverage []string
	for _, f := range sortDiffFiles(fullFiles) {
		if !seenCoverage[f.Path] {
			previousCoverage = append(previousCoverage, f.Path)
		}
	}

	appliedSet := map[string]bool{}
	addApplied := func(records []ReviewEvidenceRecord) {
		for _, record := range records {
			if record.ID != "" {
				appliedSet[record.ID] = true
			}
		}
	}
	appliedIDs := func() []string {
		if len(appliedSet) == 0 {
			return nil
		}
		ids := make([]string, 0, len(appliedSet))
		for id := range appliedSet {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return ids
	}

	writeFinal := func(body, coverage string) (string, error) {
		final := assembleReviewFinal(body, coverage)
		p.writeWork(run, "review.md", final)
		p.writeWork(run, fmt.Sprintf("review-round-%d.md", round), final)
		p.mirror(run)
		p.persistReviewState(run, p.reviewStateFor(run, round, currentTree, decision, fullFiles))
		return final, nil
	}

	baseData := func() prompts.Data {
		data := p.reviewBaseData(run, testLog, round, len(delta), limit, decision, previousReview)
		data.ReviewDiffPath = p.workArtifact(run, ReviewDiffFile)
		data.ReviewDiffIndex = deltaIndex
		data.ReviewPreviousBlockers = append([]string(nil), previousBlockers...)
		data.ReviewSupportFiles = append([]string(nil), supportFiles...)
		return data
	}

	// Sem diferença de arquivos, sem bloqueios anteriores e sem pendência ou
	// evidência para avaliar: não chama o engine.
	if len(deltaFiles) == 0 && strings.TrimSpace(delta) == "" && len(previousBlockers) == 0 &&
		len(evidenceCandidates) == 0 && !hasReviewPendingBlockers(run) {
		coverage, err := renderCoverageTableWithPrevious(nil, nil, previousCoverage)
		if err != nil {
			return reviewRunResult{}, err
		}
		final, err := writeFinal("APROVADO", coverage)
		if err != nil {
			return reviewRunResult{}, err
		}
		return reviewRunResult{Content: final}, nil
	}

	if len(delta) <= limit {
		p.persistReviewProgress(run, nil, round, ReviewStepReview, 1, 1, nil)
		appendEvent(p.runDir(run), "review.part.started", map[string]any{
			"round": round,
			"part":  1,
			"total": 1,
		})
		data := baseData()
		data.Diff = delta
		data.DiffOmitted = false
		addApplied(evidenceCandidates)
		applyReviewEvidenceToData(&data, evidenceCandidates, blockersByID, currentDiffHash)
		prompt, err := p.renderPrompt(run, "review", data)
		if err != nil {
			return reviewRunResult{}, err
		}
		if err := p.removeReviewArtifact(run, "review.md"); err != nil {
			return reviewRunResult{}, err
		}
		res, err := p.callEngine(ctx, run, trace, "review", engineName, model, prompt, budget)
		if err != nil {
			return reviewRunResult{}, err
		}
		p.writeWork(run, "review.output.md", res.Output+"\n")
		engineContent, err := p.finalizeReviewArtifact(run, "review.md", res.Output, engineName)
		if err != nil {
			return reviewRunResult{}, err
		}
		var coverage string
		if len(deltaFiles) == 0 {
			coverage, err = renderCoverageTableWithPrevious(nil, nil, previousCoverage)
		} else {
			coverage, err = renderCoverageTableWithPrevious(deltaFiles, []reviewPart{{Number: 1, Files: deltaItems}}, previousCoverage)
		}
		if err != nil {
			return reviewRunResult{}, err
		}
		final, err := writeFinal(engineContent, coverage)
		if err != nil {
			return reviewRunResult{}, err
		}
		result, blockers := reviewPartResult(final)
		appendEvent(p.runDir(run), "review.part.done", map[string]any{
			"round":    round,
			"part":     1,
			"total":    1,
			"result":   result,
			"blockers": blockers,
		})
		return reviewRunResult{
			Content:            final,
			Blockers:           parseBlocking(final),
			AppliedEvidenceIDs: appliedIDs(),
		}, nil
	}

	if len(deltaFiles) == 0 {
		return reviewRunResult{}, errors.New("diferença acima do limite sem seções de arquivo parseáveis para revisão por partes")
	}
	parts := partitionReviewParts(deltaFiles, limit)
	total := len(parts)
	store := p.loadReviewCheckpoints(run)
	partContents := make([]string, 0, len(parts))
	for _, part := range parts {
		partName := fmt.Sprintf("review-part-%d.md", part.Number)
		filesSorted := sortedCopy(part.Files)
		hash := reviewPartDigest(rawByDelta, filesSorted, ReviewModeDifference, state.Tree)
		recordsForPart := reviewEvidenceForPart(evidenceCandidates, blockersByID, part.Number, total)
		evidenceDigest := reviewEvidenceDigest(recordsForPart, currentDiffHash)
		if content, ok := findReviewCheckpoint(store, round, filesSorted, hash, evidenceDigest); ok {
			addApplied(recordsForPart)
			p.persistReviewProgress(run, nil, round, ReviewStepReview, part.Number, total, nil)
			appendEvent(p.runDir(run), "review.part.started", map[string]any{
				"round": round,
				"part":  part.Number,
				"total": total,
			})
			p.writeWork(run, partName, content)
			reusedMeta := map[string]any{
				"round": round,
				"part":  part.Number,
				"total": total,
				"files": append([]string(nil), filesSorted...),
				"hash":  hash,
			}
			if evidenceDigest != "" {
				reusedMeta["evidence_digest"] = evidenceDigest
			}
			appendEvent(p.runDir(run), "review.part.reused", reusedMeta)
			partContents = append(partContents, content)
			p.mirror(run)
			result, blockers := reviewPartResult(content)
			appendEvent(p.runDir(run), "review.part.done", map[string]any{
				"round":    round,
				"part":     part.Number,
				"total":    total,
				"result":   result,
				"blockers": blockers,
			})
			continue
		}
		if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
			return reviewRunResult{}, err
		}
		p.persistReviewProgress(run, nil, round, ReviewStepReview, part.Number, total, nil)
		appendEvent(p.runDir(run), "review.part.started", map[string]any{
			"round": round,
			"part":  part.Number,
			"total": total,
		})
		data := baseData()
		data.Diff = ""
		data.DiffOmitted = true
		data.DiffIndex = fullIndex
		data.ReviewPartNumber = part.Number
		data.ReviewPartTotal = total
		data.ReviewPartFiles = append([]string(nil), part.Files...)
		data.ReviewPath = p.workArtifact(run, partName)
		addApplied(recordsForPart)
		applyReviewEvidenceToData(&data, recordsForPart, blockersByID, currentDiffHash)
		prompt, err := p.renderPrompt(run, "review", data)
		if err != nil {
			return reviewRunResult{}, err
		}
		if err := p.removeReviewArtifact(run, partName); err != nil {
			return reviewRunResult{}, err
		}
		res, err := p.callEngine(ctx, run, trace, "review", engineName, model, prompt, budget)
		if err != nil {
			return reviewRunResult{}, err
		}
		p.writeWork(run, fmt.Sprintf("review-part-%d.output.md", part.Number), res.Output+"\n")
		content, err := p.finalizeReviewArtifact(run, partName, res.Output, engineName)
		if err != nil {
			return reviewRunResult{}, err
		}
		putReviewCheckpoint(&store, round, filesSorted, hash, evidenceDigest, content)
		if err := p.saveReviewCheckpoints(run, store); err != nil && p.Log != nil {
			p.Log.Warn("falha ao gravar checkpoints de revisão", "error", err)
		}
		partContents = append(partContents, content)
		p.mirror(run)
		result, blockers := reviewPartResult(content)
		appendEvent(p.runDir(run), "review.part.done", map[string]any{
			"round":    round,
			"part":     part.Number,
			"total":    total,
			"result":   result,
			"blockers": blockers,
		})
	}

	partBlockers := make([]reviewPartBlockers, 0, len(parts)+1)
	for i, content := range partContents {
		partBlockers = append(partBlockers, reviewPartBlockers{Part: parts[i].Number, Items: parseBlocking(content)})
	}
	if len(pendingVerify) > 0 {
		if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
			return reviewRunResult{}, err
		}
		verifyPart := len(parts) + 1
		p.persistReviewProgress(run, nil, round, ReviewStepReview, verifyPart, verifyPart, nil)
		appendEvent(p.runDir(run), "review.part.started", map[string]any{
			"round": round,
			"part":  verifyPart,
			"total": verifyPart,
		})
		const verifyName = "review-verify.md"
		data := baseData()
		data.ReviewMode = ReviewModeVerify
		data.ReviewPath = p.workArtifact(run, verifyName)
		data.Diff = ""
		data.DiffOmitted = true
		data.DiffIndex = fullIndex
		data.ReviewPreviousBlockers = append([]string(nil), pendingVerify...)
		addApplied(evidenceCandidates)
		applyReviewEvidenceToData(&data, evidenceCandidates, blockersByID, currentDiffHash)
		prompt, err := p.renderPrompt(run, "review", data)
		if err != nil {
			return reviewRunResult{}, err
		}
		if err := p.removeReviewArtifact(run, verifyName); err != nil {
			return reviewRunResult{}, err
		}
		res, err := p.callEngine(ctx, run, trace, "review", engineName, model, prompt, budget)
		if err != nil {
			return reviewRunResult{}, err
		}
		p.writeWork(run, "review-verify.output.md", res.Output+"\n")
		content, err := p.finalizeReviewArtifact(run, verifyName, res.Output, engineName)
		if err != nil {
			return reviewRunResult{}, err
		}
		partBlockers = append(partBlockers, reviewPartBlockers{Part: verifyPart, Items: parseBlocking(content)})
		verifyResult, verifyBlockers := reviewPartResult(content)
		appendEvent(p.runDir(run), "review.part.done", map[string]any{
			"round":    round,
			"part":     verifyPart,
			"total":    verifyPart,
			"result":   verifyResult,
			"blockers": verifyBlockers,
		})
	}

	blockers, partsByBlocker := groupReviewBlockersWithParts(partBlockers)
	baseBody := "APROVADO"
	if len(blockers) > 0 {
		baseBody = strings.Join(blockers, "\n")
	}
	coverage, err := renderCoverageTableWithPrevious(deltaFiles, parts, previousCoverage)
	if err != nil {
		return reviewRunResult{}, err
	}
	final, err := writeFinal(baseBody, coverage)
	if err != nil {
		return reviewRunResult{}, err
	}
	return reviewRunResult{
		Content:            final,
		Blockers:           blockers,
		PartsByBlocker:     partsByBlocker,
		AppliedEvidenceIDs: appliedIDs(),
	}, nil
}
