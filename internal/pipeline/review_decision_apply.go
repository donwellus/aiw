package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/worktree"
)

// reviewDecisionApplyHook é uma seam de teste para injetar falhas nos pontos de
// escrita/rename/publicação/save do apply.
var reviewDecisionApplyHook func(step string) error

func callReviewDecisionApplyHook(step string) error {
	if reviewDecisionApplyHook == nil {
		return nil
	}
	return reviewDecisionApplyHook(step)
}

func acquireReviewDecisionApplyLock(runDir string) (*os.File, error) {
	path := reviewDecisionApplyLockPath(runDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, errors.New("já existe um apply de review-decision em andamento para esta run")
		}
		return nil, err
	}
	_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
	return file, nil
}

func releaseReviewDecisionApplyLock(file *os.File) {
	if file == nil {
		return
	}
	name := file.Name()
	_ = file.Close()
	_ = os.Remove(name)
}

func previewDecisionIDs(preview *ReviewDecisionPreview) []string {
	if preview == nil {
		return nil
	}
	ids := make([]string, 0, len(preview.Decisions))
	for _, decision := range preview.Decisions {
		ids = append(ids, decision.ItemID)
	}
	return ids
}

func appendAmendmentRefusedEvent(runDir, reason, previewID string, preview *ReviewDecisionPreview, extra map[string]any) {
	meta := map[string]any{
		"reason":     reason,
		"preview_id": previewID,
		"items":      previewDecisionIDs(preview),
	}
	if preview != nil && preview.Scope != "" {
		meta["scope"] = preview.Scope
	}
	if preview != nil && preview.ScopeReason != "" {
		meta["scope_reason"] = preview.ScopeReason
	}
	for key, value := range extra {
		meta[key] = value
	}
	appendEvent(runDir, "external_review.amendment_refused", meta)
}

func appendAmendmentAppliedEvent(runDir string, amendment *ExternalReviewAmendment) {
	appendEvent(runDir, "external_review.amendment_applied", map[string]any{
		"amendment_id":     amendment.AmendmentID,
		"preview_id":       amendment.PreviewID,
		"items":            amendment.ItemIDs,
		"scope":            amendment.Scope,
		"spec_before_hash": amendment.SpecBeforeHash,
		"spec_after_hash":  amendment.SpecAfterHash,
		"plan_before_hash": amendment.PlanBeforeHash,
		"plan_after_hash":  amendment.PlanAfterHash,
	})
}

func appendAmendmentRollbackEvent(runDir, previewID, amendmentID, reason string) {
	appendEvent(runDir, "external_review.amendment_rollback", map[string]any{
		"preview_id":   previewID,
		"amendment_id": amendmentID,
		"reason":       reason,
	})
}

func appendDecisionRecordedEvent(runDir, previewID, amendmentID string, decisions []ExternalReviewDecision) {
	items := make([]map[string]any, 0, len(decisions))
	decidedBy := make([]string, 0, len(decisions))
	seenBy := map[string]bool{}
	for _, decision := range decisions {
		items = append(items, map[string]any{
			"item_id": decision.ItemID,
			"action":  decision.Action,
		})
		if decision.DecidedBy != "" && !seenBy[decision.DecidedBy] {
			seenBy[decision.DecidedBy] = true
			decidedBy = append(decidedBy, decision.DecidedBy)
		}
	}
	meta := map[string]any{
		"items":      items,
		"decided_by": strings.Join(decidedBy, ","),
		"preview_id": previewID,
	}
	if amendmentID != "" {
		meta["amendment_id"] = amendmentID
	}
	appendEvent(runDir, "external_review.decision_recorded", meta)
}

// ApplyReviewDecision aplica exatamente o preview persistido sob o lock de
// apply, com rollback completo em falha e uso único em sucesso.
func (p *Pipeline) ApplyReviewDecision(ctx context.Context, runID, previewID string) (*ReviewDecisionApplyResult, error) {
	previewID = strings.TrimSpace(previewID)
	if !reviewDecisionPreviewIDPattern.MatchString(previewID) {
		return nil, fmt.Errorf("preview_id inválido: %q", previewID)
	}
	runDir := filepath.Join(p.Cfg.RunsDir(), runID)
	lock, err := acquireReviewDecisionApplyLock(runDir)
	if err != nil {
		return nil, err
	}
	defer releaseReviewDecisionApplyLock(lock)

	run, err := loadRun(filepath.Join(runDir, "run.json"))
	if err != nil {
		return nil, fmt.Errorf("carregando run %s: %w", runID, err)
	}
	if run.ID != runID {
		return nil, fmt.Errorf("run_id divergente no run.json: esperado %s, obtido %s", runID, run.ID)
	}

	path := reviewDecisionPreviewPath(runDir, previewID)
	previewData, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("preview %s não encontrado ou já consumido", previewID)
		}
		return nil, err
	}
	var preview ReviewDecisionPreview
	removePreview := func() {
		_ = os.Remove(path)
	}
	if err := json.Unmarshal(previewData, &preview); err != nil {
		removePreview()
		appendAmendmentRefusedEvent(runDir, "preview_invalid", previewID, nil, map[string]any{"detail": err.Error()})
		return nil, errors.New("preview expirado ou inválido")
	}
	if preview.PreviewID != previewID || reviewDecisionPreviewID(&preview) != previewID {
		removePreview()
		appendAmendmentRefusedEvent(runDir, "preview_invalid", previewID, &preview, nil)
		return nil, errors.New("preview expirado ou inválido")
	}
	if preview.RunID != run.ID {
		return nil, fmt.Errorf("preview %s pertence a outra run (%s)", previewID, preview.RunID)
	}

	// Idempotência de crash após persistir o estado: o preview ainda presente
	// não é reaplicado nem duplica histórico/eventos.
	if alreadyApplied(run, previewID) {
		removePreview()
		return alreadyAppliedResult(run, previewID), nil
	}

	if preview.CreatedAt.IsZero() || preview.ExpiresAt.IsZero() ||
		!preview.ExpiresAt.Equal(preview.CreatedAt.Add(reviewDecisionPreviewTTL)) {
		removePreview()
		appendAmendmentRefusedEvent(runDir, "preview_invalid", previewID, &preview, nil)
		return nil, errors.New("preview expirado ou inválido")
	}
	now := time.Now().UTC()
	if now.After(preview.ExpiresAt) {
		removePreview()
		appendAmendmentRefusedEvent(runDir, "preview_expired", previewID, &preview, nil)
		return nil, errors.New("preview expirado ou inválido")
	}
	if preview.Scope != ReviewDecisionScopeOK && preview.Scope != ReviewDecisionScopeChange {
		removePreview()
		appendAmendmentRefusedEvent(runDir, "preview_invalid", previewID, &preview, nil)
		return nil, errors.New("preview expirado ou inválido")
	}
	if preview.Scope == ReviewDecisionScopeChange {
		reason := strings.TrimSpace(preview.ScopeReason)
		if reason == "" {
			reason = "a emenda muda o objetivo da tarefa"
		}
		removePreview()
		appendAmendmentRefusedEvent(runDir, "scope_change", previewID, &preview, nil)
		return nil, fmt.Errorf("emenda recusada por SCOPE_CHANGE: %s; abra uma nova run", reason)
	}
	if sha256HexString(preview.SpecAfter) != preview.SpecAfterHash || sha256HexString(preview.PlanAfter) != preview.PlanAfterHash {
		removePreview()
		appendAmendmentRefusedEvent(runDir, "preview_invalid", previewID, &preview, nil)
		return nil, errors.New("preview expirado ou inválido")
	}

	// Validação de estado da run e do payload.
	if err := p.validateApplyRunAndPreview(run, &preview); err != nil {
		removePreview()
		appendAmendmentRefusedEvent(runDir, "preview_invalid", previewID, &preview, map[string]any{"detail": err.Error()})
		return nil, err
	}

	reviewer, pr, review, err := p.readExternalReviewForDecision(ctx, run)
	if err != nil {
		appendAmendmentRefusedEvent(runDir, "feedback_read_failed", previewID, &preview, map[string]any{"detail": err.Error()})
		return nil, err
	}
	if FeedbackFingerprint(review) != preview.FeedbackFingerprint {
		removePreview()
		appendAmendmentRefusedEvent(runDir, "feedback_changed", previewID, &preview, nil)
		return nil, errors.New("preview expirado ou inválido")
	}

	snapshotByID := make(map[string]source.PullRequestFeedback, len(preview.ItemsSnapshot))
	for _, item := range preview.ItemsSnapshot {
		snapshotByID[item.ID] = item
	}
	decisions := make([]ExternalReviewDecision, 0, len(preview.Decisions))
	hasAccept := false
	acceptedIDs := make([]string, 0)
	for _, normalized := range preview.Decisions {
		feedback, ok := snapshotByID[normalized.ItemID]
		if !ok {
			removePreview()
			appendAmendmentRefusedEvent(runDir, "preview_invalid", previewID, &preview, nil)
			return nil, errors.New("preview expirado ou inválido")
		}
		feedbackCopy := feedback
		status := ReviewDecisionStatusAcceptedPendingCorrection
		switch normalized.Decision {
		case ReviewDecisionAccept:
			hasAccept = true
			acceptedIDs = append(acceptedIDs, normalized.ItemID)
		case ReviewDecisionReject:
			status = ReviewDecisionStatusRejected
		case ReviewDecisionDefer:
			status = ReviewDecisionStatusDeferred
		}
		decision := ExternalReviewDecision{
			ItemID:    normalized.ItemID,
			Action:    normalized.Decision,
			Reason:    normalized.Reason,
			DecidedBy: normalized.DecidedBy,
			DecidedAt: now,
			PreviewID: previewID,
			Status:    status,
			Feedback:  &feedbackCopy,
		}
		if normalized.Decision == ReviewDecisionAccept {
			decision.AmendmentID = amendmentIDFromPreview(previewID)
		}
		decisions = append(decisions, decision)
	}

	decidedIDs := make(map[string]bool, len(decisions))
	for _, decision := range decisions {
		decidedIDs[decision.ItemID] = true
	}

	originalRunBytes, _ := os.ReadFile(filepath.Join(runDir, "run.json"))
	runDirForEvents := runDir

	if hasAccept {
		amendmentID := amendmentIDFromPreview(previewID)
		wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
		baselineHead, err := wt.Head(ctx)
		if err != nil || strings.TrimSpace(baselineHead) == "" {
			baselineHead = ""
			if run.CIFix != nil {
				baselineHead = strings.TrimSpace(run.CIFix.LastHead)
			}
		}
		baselineHead = strings.TrimSpace(baselineHead)
		if baselineHead == "" {
			appendAmendmentRefusedEvent(runDirForEvents, "apply_failed", previewID, &preview, map[string]any{"detail": "baseline_head indisponível"})
			return nil, errors.New("apply de review-decision falhou: baseline_head indisponível")
		}
		specPath := filepath.Join(run.Worktree, ".aiw-run", "spec.md")
		planPath := filepath.Join(run.Worktree, ".aiw-run", "plan.md")
		specBefore, err := os.ReadFile(specPath)
		if err != nil {
			appendAmendmentRefusedEvent(runDirForEvents, "apply_failed", previewID, &preview, map[string]any{"detail": err.Error()})
			return nil, err
		}
		planBefore, err := os.ReadFile(planPath)
		if err != nil {
			appendAmendmentRefusedEvent(runDirForEvents, "apply_failed", previewID, &preview, map[string]any{"detail": err.Error()})
			return nil, err
		}
		if sha256HexBytes(specBefore) != preview.SpecBeforeHash || sha256HexBytes(planBefore) != preview.PlanBeforeHash {
			removePreview()
			appendAmendmentRefusedEvent(runDirForEvents, "preview_invalid", previewID, &preview, nil)
			return nil, errors.New("preview expirado ou inválido")
		}
		specMode := fileModeOrDefault(specPath, 0o644)
		planMode := fileModeOrDefault(planPath, 0o644)

		amendmentsDir := filepath.Join(runDir, "amendments")
		if err := os.MkdirAll(amendmentsDir, 0o755); err != nil {
			appendAmendmentRefusedEvent(runDirForEvents, "apply_failed", previewID, &preview, map[string]any{"detail": err.Error()})
			return nil, err
		}
		historyFinal := filepath.Join(amendmentsDir, amendmentID)
		historyTemp, err := os.MkdirTemp(amendmentsDir, ".tmp-"+amendmentID+"-")
		if err != nil {
			appendAmendmentRefusedEvent(runDirForEvents, "apply_failed", previewID, &preview, map[string]any{"detail": err.Error()})
			return nil, err
		}
		rollback := func(cause error) (*ReviewDecisionApplyResult, error) {
			_ = writeFileAtomic(specPath, specBefore, specMode)
			_ = writeFileAtomic(planPath, planBefore, planMode)
			_ = os.RemoveAll(historyTemp)
			_ = os.RemoveAll(historyFinal)
			if len(originalRunBytes) > 0 {
				_ = writeFileAtomic(filepath.Join(runDir, "run.json"), originalRunBytes, 0o644)
			}
			appendAmendmentRefusedEvent(runDirForEvents, "apply_failed", previewID, &preview, map[string]any{"detail": cause.Error()})
			appendAmendmentRollbackEvent(runDirForEvents, previewID, amendmentID, cause.Error())
			return nil, fmt.Errorf("apply de review-decision falhou: %w", cause)
		}

		amendment := ExternalReviewAmendment{
			AmendmentID:    amendmentID,
			PreviewID:      previewID,
			AppliedAt:      now,
			DecidedBy:      joinDecidedBy(decisions),
			ItemIDs:        append([]string(nil), acceptedIDs...),
			Scope:          preview.Scope,
			ScopeReason:    preview.ScopeReason,
			SpecBeforeHash: preview.SpecBeforeHash,
			SpecAfterHash:  preview.SpecAfterHash,
			PlanBeforeHash: preview.PlanBeforeHash,
			PlanAfterHash:  preview.PlanAfterHash,
			HistoryPath:    historyFinal,
		}
		if err := writeAmendmentHistory(historyTemp, run, &amendment, decisions, specBefore, planBefore, []byte(preview.SpecAfter), []byte(preview.PlanAfter), preview.SpecDiff, preview.PlanDiff); err != nil {
			return rollback(err)
		}
		if err := callReviewDecisionApplyHook("history_written"); err != nil {
			return rollback(err)
		}
		if err := atomicReplaceWithHash(specPath, []byte(preview.SpecAfter), specMode, preview.SpecAfterHash); err != nil {
			return rollback(err)
		}
		if err := callReviewDecisionApplyHook("spec_renamed"); err != nil {
			return rollback(err)
		}
		if err := atomicReplaceWithHash(planPath, []byte(preview.PlanAfter), planMode, preview.PlanAfterHash); err != nil {
			return rollback(err)
		}
		if err := callReviewDecisionApplyHook("plan_renamed"); err != nil {
			return rollback(err)
		}
		if sha256HexString(readFileOrEmpty(specPath)) != preview.SpecAfterHash || sha256HexString(readFileOrEmpty(planPath)) != preview.PlanAfterHash {
			return rollback(errors.New("hash gravado diverge do preview"))
		}
		if err := os.Rename(historyTemp, historyFinal); err != nil {
			return rollback(err)
		}
		if err := callReviewDecisionApplyHook("history_published"); err != nil {
			return rollback(err)
		}

		state := p.externalState(run)
		removePendingDecisionIDs(state, decidedIDs)
		state.Decisions = append(state.Decisions, decisions...)
		markProcessedIDs(run, nonAcceptedDecisionIDs(decisions))
		state.Amendments = append(state.Amendments, amendment)
		state.DecisionResume = &ExternalReviewDecisionResume{
			AmendmentID:     amendmentID,
			AcceptedItemIDs: append([]string(nil), acceptedIDs...),
			Phase:           DecisionResumePhasePendingCorrection,
			StartedAt:       now,
			BaselineHead:    baselineHead,
		}
		if err := callReviewDecisionApplyHook("before_save"); err != nil {
			return rollback(err)
		}
		if err := p.persistRun(run, runDir); err != nil {
			return rollback(err)
		}
		if err := callReviewDecisionApplyHook("after_save"); err != nil {
			return rollback(err)
		}

		appendDecisionRecordedEvent(runDir, previewID, amendmentID, decisions)
		appendAmendmentAppliedEvent(runDir, &amendment)
		removePreview()
		p.publishReviewDecisionReplies(ctx, run, previewID, reviewer, pr)

		return &ReviewDecisionApplyResult{
			Applied:         true,
			PreviewID:       previewID,
			RunID:           run.ID,
			Decisions:       decisions,
			AmendmentID:     amendmentID,
			Scope:           preview.Scope,
			ScopeReason:     preview.ScopeReason,
			PendingDecision: append([]string(nil), run.ExternalReview.PendingDecision...),
			NeedsResume:     true,
		}, nil
	}

	// Lote sem ACCEPT: sem emenda, sem histórico, sem decision_resume.
	state := p.externalState(run)
	removePendingDecisionIDs(state, decidedIDs)
	state.Decisions = append(state.Decisions, decisions...)
	markProcessedIDs(run, decisionIDs(decisions))
	if err := callReviewDecisionApplyHook("before_save"); err != nil {
		_ = restoreRunBytes(runDir, originalRunBytes)
		appendAmendmentRefusedEvent(runDir, "apply_failed", previewID, &preview, map[string]any{"detail": err.Error()})
		appendAmendmentRollbackEvent(runDir, previewID, "", err.Error())
		return nil, fmt.Errorf("apply de review-decision falhou: %w", err)
	}
	if err := p.persistRun(run, runDir); err != nil {
		_ = restoreRunBytes(runDir, originalRunBytes)
		appendAmendmentRefusedEvent(runDir, "apply_failed", previewID, &preview, map[string]any{"detail": err.Error()})
		appendAmendmentRollbackEvent(runDir, previewID, "", err.Error())
		return nil, fmt.Errorf("apply de review-decision falhou: %w", err)
	}
	if err := callReviewDecisionApplyHook("after_save"); err != nil {
		_ = restoreRunBytes(runDir, originalRunBytes)
		appendAmendmentRefusedEvent(runDir, "apply_failed", previewID, &preview, map[string]any{"detail": err.Error()})
		appendAmendmentRollbackEvent(runDir, previewID, "", err.Error())
		return nil, fmt.Errorf("apply de review-decision falhou: %w", err)
	}
	appendDecisionRecordedEvent(runDir, previewID, "", decisions)
	removePreview()
	p.publishReviewDecisionReplies(ctx, run, previewID, reviewer, pr)

	return &ReviewDecisionApplyResult{
		Applied:         true,
		PreviewID:       previewID,
		RunID:           run.ID,
		Decisions:       decisions,
		Scope:           preview.Scope,
		ScopeReason:     preview.ScopeReason,
		PendingDecision: append([]string(nil), run.ExternalReview.PendingDecision...),
		NeedsResume:     len(run.ExternalReview.PendingDecision) == 0,
	}, nil
}

func (p *Pipeline) validateApplyRunAndPreview(run *RunState, preview *ReviewDecisionPreview) error {
	if run.Status != "paused" {
		return fmt.Errorf("review-decision exige run pausada (status atual: %s)", run.Status)
	}
	if run.Stage != "deliver" {
		return fmt.Errorf("review-decision exige run no estágio deliver (estágio atual: %s)", run.Stage)
	}
	mode := p.externalReviewMode()
	if mode != "consume" && mode != "require" {
		return fmt.Errorf("review-decision exige delivery.external_review consume|require (atual: %s)", mode)
	}
	if err := activeDecisionResumeError(run); err != nil {
		return err
	}
	if run.ExternalReview == nil || len(run.ExternalReview.PendingDecision) == 0 {
		return errors.New("run sem itens em external_review.pending_decision")
	}
	pendingSet := make(map[string]bool, len(run.ExternalReview.PendingDecision))
	for _, id := range run.ExternalReview.PendingDecision {
		pendingSet[id] = true
	}
	snapshotSet := make(map[string]bool, len(preview.ItemsSnapshot))
	for _, item := range preview.ItemsSnapshot {
		snapshotSet[item.ID] = true
	}
	if len(preview.Decisions) == 0 {
		return errors.New("preview sem decisões")
	}
	seen := map[string]bool{}
	for _, decision := range preview.Decisions {
		if strings.TrimSpace(decision.ItemID) == "" || strings.TrimSpace(decision.Reason) == "" || strings.TrimSpace(decision.DecidedBy) == "" {
			return errors.New("preview com decisão inválida")
		}
		switch decision.Decision {
		case ReviewDecisionAccept, ReviewDecisionReject, ReviewDecisionDefer:
		default:
			return errors.New("preview com ação inválida")
		}
		if seen[decision.ItemID] {
			return errors.New("preview com item repetido")
		}
		seen[decision.ItemID] = true
		if decisionRecordIndex(run.ExternalReview, decision.ItemID) >= 0 {
			return fmt.Errorf("item %s já possui decisão registrada", decision.ItemID)
		}
		if !pendingSet[decision.ItemID] {
			return fmt.Errorf("item %s não está em pending_decision", decision.ItemID)
		}
		if !snapshotSet[decision.ItemID] {
			return fmt.Errorf("item %s ausente do snapshot do preview", decision.ItemID)
		}
	}
	if len(preview.PendingDecision) == 0 {
		return errors.New("preview sem pending_decision")
	}
	specBytes, err := readWorkArtifactBytes(run, "spec.md")
	if err != nil {
		return err
	}
	planBytes, err := readWorkArtifactBytes(run, "plan.md")
	if err != nil {
		return err
	}
	if sha256HexBytes(specBytes) != preview.SpecBeforeHash || sha256HexBytes(planBytes) != preview.PlanBeforeHash {
		return errors.New("spec.md/plan.md mudaram desde o preview")
	}
	if DecisionStateFingerprint(run, preview.SpecBeforeHash, preview.PlanBeforeHash) != preview.StateFingerprint {
		return errors.New("estado da run mudou desde o preview")
	}
	return nil
}

func alreadyApplied(run *RunState, previewID string) bool {
	if run == nil || run.ExternalReview == nil {
		return false
	}
	for _, decision := range run.ExternalReview.Decisions {
		if decision.PreviewID == previewID {
			return true
		}
	}
	for _, amendment := range run.ExternalReview.Amendments {
		if amendment.PreviewID == previewID {
			return true
		}
	}
	return false
}

func alreadyAppliedResult(run *RunState, previewID string) *ReviewDecisionApplyResult {
	result := &ReviewDecisionApplyResult{
		Applied:        true,
		AlreadyApplied: true,
		PreviewID:      previewID,
		RunID:          run.ID,
	}
	if run.ExternalReview == nil {
		return result
	}
	for _, decision := range run.ExternalReview.Decisions {
		if decision.PreviewID == previewID {
			result.Decisions = append(result.Decisions, decision)
		}
	}
	for _, amendment := range run.ExternalReview.Amendments {
		if amendment.PreviewID == previewID {
			result.AmendmentID = amendment.AmendmentID
			result.Scope = amendment.Scope
			result.ScopeReason = amendment.ScopeReason
		}
	}
	result.PendingDecision = append([]string(nil), run.ExternalReview.PendingDecision...)
	result.NeedsResume = false
	return result
}

func decisionIDs(decisions []ExternalReviewDecision) []string {
	ids := make([]string, 0, len(decisions))
	for _, decision := range decisions {
		ids = append(ids, decision.ItemID)
	}
	return ids
}

func nonAcceptedDecisionIDs(decisions []ExternalReviewDecision) []string {
	ids := make([]string, 0, len(decisions))
	for _, decision := range decisions {
		if decision.Action != ReviewDecisionAccept {
			ids = append(ids, decision.ItemID)
		}
	}
	return ids
}

func joinDecidedBy(decisions []ExternalReviewDecision) string {
	seen := map[string]bool{}
	values := make([]string, 0, len(decisions))
	for _, decision := range decisions {
		if decision.DecidedBy == "" || seen[decision.DecidedBy] {
			continue
		}
		seen[decision.DecidedBy] = true
		values = append(values, decision.DecidedBy)
	}
	return strings.Join(values, ",")
}

func fileModeOrDefault(path string, fallback os.FileMode) os.FileMode {
	if info, err := os.Stat(path); err == nil {
		return info.Mode().Perm()
	}
	return fallback
}

func readFileOrEmpty(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func restoreRunBytes(runDir string, original []byte) error {
	if len(original) == 0 {
		return nil
	}
	return writeFileAtomic(filepath.Join(runDir, "run.json"), original, 0o644)
}

func atomicReplaceWithHash(path string, data []byte, mode os.FileMode, expectedHash string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".review-decision-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if sha256HexBytes(data) != expectedHash {
		return errors.New("conteúdo proposto diverge do hash do preview")
	}
	written, err := os.ReadFile(tmpName)
	if err != nil {
		return err
	}
	if sha256HexBytes(written) != expectedHash {
		return errors.New("arquivo temporário diverge do hash do preview")
	}
	return os.Rename(tmpName, path)
}

type amendmentHistoryRecord struct {
	AmendmentID    string                   `json:"amendment_id"`
	PreviewID      string                   `json:"preview_id"`
	RunID          string                   `json:"run_id"`
	AppliedAt      time.Time                `json:"applied_at"`
	DecidedBy      string                   `json:"decided_by"`
	Scope          string                   `json:"scope"`
	ScopeReason    string                   `json:"scope_reason,omitempty"`
	SpecBeforeHash string                   `json:"spec_before_hash"`
	SpecAfterHash  string                   `json:"spec_after_hash"`
	PlanBeforeHash string                   `json:"plan_before_hash"`
	PlanAfterHash  string                   `json:"plan_after_hash"`
	Decisions      []ExternalReviewDecision `json:"decisions"`
}

func writeAmendmentHistory(
	dir string,
	run *RunState,
	amendment *ExternalReviewAmendment,
	decisions []ExternalReviewDecision,
	specBefore, planBefore, specAfter, planAfter []byte,
	specDiff, planDiff string,
) error {
	files := map[string][]byte{
		"spec.before.md": specBefore,
		"plan.before.md": planBefore,
		"spec.after.md":  specAfter,
		"plan.after.md":  planAfter,
		"spec.diff":      []byte(specDiff),
		"plan.diff":      []byte(planDiff),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return err
		}
	}
	record := amendmentHistoryRecord{
		AmendmentID:    amendment.AmendmentID,
		PreviewID:      amendment.PreviewID,
		RunID:          run.ID,
		AppliedAt:      amendment.AppliedAt,
		DecidedBy:      amendment.DecidedBy,
		Scope:          amendment.Scope,
		ScopeReason:    amendment.ScopeReason,
		SpecBeforeHash: amendment.SpecBeforeHash,
		SpecAfterHash:  amendment.SpecAfterHash,
		PlanBeforeHash: amendment.PlanBeforeHash,
		PlanAfterHash:  amendment.PlanAfterHash,
		Decisions:      decisions,
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "amendment.json"), append(data, '\n'), 0o644); err != nil {
		return err
	}
	var builder strings.Builder
	builder.WriteString("# Emenda de spec/plano\n\n")
	fmt.Fprintf(&builder, "- amendment_id: %s\n- preview_id: %s\n- run_id: %s\n- aplicada em: %s\n- decidido por: %s\n- escopo: %s\n",
		amendment.AmendmentID, amendment.PreviewID, run.ID, amendment.AppliedAt.Format(time.RFC3339), amendment.DecidedBy, amendment.Scope)
	if amendment.ScopeReason != "" {
		fmt.Fprintf(&builder, "- motivo do escopo: %s\n", amendment.ScopeReason)
	}
	fmt.Fprintf(&builder, "- spec: %s → %s\n- plan: %s → %s\n\n", amendment.SpecBeforeHash, amendment.SpecAfterHash, amendment.PlanBeforeHash, amendment.PlanAfterHash)
	builder.WriteString("## Decisões do lote\n\n")
	for _, decision := range decisions {
		fmt.Fprintf(&builder, "- %s — %s: %s (por %s em %s)\n", decision.ItemID, decision.Action, decision.Reason, decision.DecidedBy, decision.DecidedAt.UTC().Format(time.RFC3339))
	}
	if err := os.WriteFile(filepath.Join(dir, "amendment.md"), []byte(builder.String()), 0o644); err != nil {
		return err
	}
	return nil
}

func decisionReplyBody(decision ExternalReviewDecision) string {
	return fmt.Sprintf("aiw: decisão humana %s: %s", decision.Action, decision.Reason)
}

// publishReviewDecisionReplies publica respostas de decisão REJECT/DEFER
// conforme delivery.external_reply. Falhas são apenas avisadas/eventadas.
func (p *Pipeline) publishReviewDecisionReplies(ctx context.Context, run *RunState, previewID string, reviewer source.PullRequestReviewer, pr source.PullRequest) {
	if run == nil || run.ExternalReview == nil {
		return
	}
	state := run.ExternalReview
	targets := make([]int, 0)
	for i := range state.Decisions {
		decision := &state.Decisions[i]
		if decision.PreviewID != previewID || decision.ReplyPublishedAt.IsZero() == false {
			continue
		}
		if decision.Action != ReviewDecisionReject && decision.Action != ReviewDecisionDefer {
			continue
		}
		targets = append(targets, i)
	}
	if len(targets) == 0 {
		return
	}
	if !p.externalReplyAllowed(false) || reviewer == nil {
		return
	}
	changed := false
	threadless := make([]int, 0)
	for _, index := range targets {
		decision := &state.Decisions[index]
		feedback := decision.Feedback
		if feedback == nil {
			feedback = &source.PullRequestFeedback{ID: decision.ItemID, Kind: "comment"}
			decision.Feedback = feedback
		}
		body := decisionReplyBody(*decision)
		if strings.TrimSpace(feedback.ThreadID) != "" {
			if err := reviewer.ReplyPullRequestFeedback(ctx, pr, *feedback, body); err != nil {
				p.Log.Warn("falha ao responder decisão de review externo", "feedback", decision.ItemID, "error", err)
				appendEvent(p.runDir(run), "external_review.reply_failed", map[string]any{
					"item_id": decision.ItemID,
					"action":  decision.Action,
					"phase":   "decision",
					"error":   err.Error(),
				})
				continue
			}
			decision.ReplyPublishedAt = time.Now().UTC()
			changed = true
			continue
		}
		threadless = append(threadless, index)
	}
	if len(threadless) > 0 {
		var builder strings.Builder
		builder.WriteString("Itens de feedback sem thread decididos nesta rodada:")
		for _, index := range threadless {
			decision := &state.Decisions[index]
			feedback := decision.Feedback
			builder.WriteString("\n- " + decision.ItemID)
			if feedback != nil {
				if author := strings.TrimSpace(feedback.Author); author != "" {
					builder.WriteString(" (" + author + ")")
				}
				if url := strings.TrimSpace(feedback.URL); url != "" {
					builder.WriteString(" " + url)
				}
			}
			builder.WriteString(" — " + decisionReplyBody(*decision))
		}
		aggregate := source.PullRequestFeedback{ID: externalAggregateFeedbackID, Kind: "comment"}
		if err := reviewer.ReplyPullRequestFeedback(ctx, pr, aggregate, builder.String()); err != nil {
			p.Log.Warn("falha ao responder decisões sem thread de review externo", "error", err)
			for _, index := range threadless {
				decision := &state.Decisions[index]
				appendEvent(p.runDir(run), "external_review.reply_failed", map[string]any{
					"item_id": decision.ItemID,
					"action":  decision.Action,
					"phase":   "decision",
					"error":   err.Error(),
				})
			}
		} else {
			now := time.Now().UTC()
			for _, index := range threadless {
				state.Decisions[index].ReplyPublishedAt = now
			}
			changed = true
		}
	}
	if changed {
		p.save(run, p.runDir(run))
	}
}
