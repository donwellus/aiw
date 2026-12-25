package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/template"
	"time"

	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/source"
)

var reviewDecisionPreviewIDPattern = regexp.MustCompile(`^rd-[0-9a-f]{16}$`)

func reviewDecisionPreviewDir(cfgRunDir string) string {
	return filepath.Join(cfgRunDir, "previews", "review-decision")
}

func reviewDecisionPreviewPath(runDir, previewID string) string {
	return filepath.Join(reviewDecisionPreviewDir(runDir), previewID+".json")
}

func reviewDecisionApplyLockPath(runDir string) string {
	return filepath.Join(reviewDecisionPreviewDir(runDir), ".apply.lock")
}

func validateReviewDecisionRunForPreview(p *Pipeline, run *RunState) error {
	if run == nil {
		return errors.New("run ausente")
	}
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
	if strings.TrimSpace(run.Worktree) == "" {
		return errors.New("run sem worktree")
	}
	if info, err := os.Stat(run.Worktree); err != nil || !info.IsDir() {
		if err == nil {
			err = errors.New("não é diretório")
		}
		return fmt.Errorf("worktree %s inacessível: %w", run.Worktree, err)
	}
	return nil
}

func readWorkArtifactBytes(run *RunState, name string) ([]byte, error) {
	path := filepath.Join(run.Worktree, ".aiw-run", name)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lendo %s: %w", path, err)
	}
	return data, nil
}

// resolvePendingDecisionItems resolve os IDs de pending_decision contra a
// leitura viva do review usando a mesma filtragem de buildExternalQueue e
// heldThreadItem, sem mutar Processed, pending_decision ou a run.
func (p *Pipeline) resolvePendingDecisionItems(run *RunState, review *source.PullRequestReview, ids []string) ([]source.PullRequestFeedback, error) {
	if review == nil {
		return nil, errors.New("review externo vazio")
	}
	pendingSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) != "" {
			pendingSet[id] = true
		}
	}
	allowedFeedback := p.pendingExternalFeedback(run, review.Feedback)
	byID := make(map[string]source.PullRequestFeedback, len(allowedFeedback))
	for _, item := range allowedFeedback {
		byID[item.ID] = item
	}
	// Threads: reproduz a mesma montagem de heldThreadItem para cada comentário
	// registrado em pending_decision, não só o último da thread.
	for _, thread := range review.Threads {
		for i := len(thread.Comments) - 1; i >= 0; i-- {
			comment := thread.Comments[i]
			if !pendingSet[comment.ID] {
				continue
			}
			if _, exists := byID[comment.ID]; exists {
				continue
			}
			item := source.PullRequestFeedback{
				ID:       comment.ID,
				ThreadID: thread.ID,
				Kind:     "review_thread",
				Author:   comment.Author,
				IsBot:    comment.IsBot,
				Body:     thread.Conversation,
				Path:     thread.Path,
				Line:     thread.Line,
			}
			if len(p.pendingExternalFeedback(run, []source.PullRequestFeedback{item})) == 1 {
				byID[comment.ID] = item
			}
		}
	}
	resolved := make([]source.PullRequestFeedback, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		item, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("item em pending_decision não resolvido no host: %s", id)
		}
		resolved = append(resolved, item)
	}
	sort.SliceStable(resolved, func(i, j int) bool { return resolved[i].ID < resolved[j].ID })
	return resolved, nil
}

// resolveAllPendingDecisionItems resolve todos os IDs persistidos.
func (p *Pipeline) resolveAllPendingDecisionItems(run *RunState, review *source.PullRequestReview) ([]source.PullRequestFeedback, error) {
	if run.ExternalReview == nil {
		return nil, nil
	}
	return p.resolvePendingDecisionItems(run, review, run.ExternalReview.PendingDecision)
}

func (p *Pipeline) readExternalReviewForDecision(ctx context.Context, run *RunState) (source.PullRequestReviewer, source.PullRequest, *source.PullRequestReview, error) {
	reviewer, err := p.externalReviewer(ctx, run)
	if err != nil {
		return nil, source.PullRequest{}, nil, err
	}
	if reviewer == nil {
		return nil, source.PullRequest{}, nil, errors.New("reviewer externo indisponível para delivery.external_review consume|require")
	}
	pr := source.PullRequest{
		ExternalID: prNumberFromURL(run.PRURL),
		URL:        run.PRURL,
		Branch:     run.Branch,
		TaskID:     run.Task.ExternalID,
	}
	review, err := reviewer.ReadPullRequestReview(ctx, pr)
	if err != nil {
		return reviewer, pr, nil, fmt.Errorf("lendo review externo: %w", err)
	}
	if review == nil {
		return reviewer, pr, nil, errors.New("review externo retornou vazio")
	}
	return reviewer, pr, review, nil
}

func renderPromptNoAudit(p *Pipeline, name string, data any) (string, error) {
	sel, ok := p.Prompts().Selected(name)
	if !ok {
		return "", fmt.Errorf("prompt %s não encontrado", name)
	}
	tmpl, err := template.New(name).Option("missingkey=zero").Parse(sel.Body)
	if err != nil {
		return "", fmt.Errorf("prompt %s inválido: %w", name, err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func reviewDecisionHumanDecisions(decisions []ExternalReviewDecision) string {
	if len(decisions) == 0 {
		return ""
	}
	var builder strings.Builder
	for _, decision := range decisions {
		fmt.Fprintf(&builder, "### %s — %s\n", decision.ItemID, decision.Action)
		fmt.Fprintf(&builder, "- item_id: %s\n", decision.ItemID)
		fmt.Fprintf(&builder, "- acao: %s\n", decision.Action)
		fmt.Fprintf(&builder, "- justificativa: %s\n", decision.Reason)
		fmt.Fprintf(&builder, "- decided_by: %s\n", decision.DecidedBy)
		decidedAt := "pendente"
		if !decision.DecidedAt.IsZero() {
			decidedAt = decision.DecidedAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(&builder, "- decided_at: %s\n", decidedAt)
		switch decision.Action {
		case ReviewDecisionAccept:
			builder.WriteString("- instrucao: emenda de spec/plano autorizada por decisão humana e já aplicada (ou proposta no preview); corrija código/testes conforme a spec emendada e não altere spec/plano.\n")
		case ReviewDecisionReject, ReviewDecisionDefer:
			builder.WriteString("- instrucao: item já decidido e respondido; não corrija nem responda de novo.\n")
		}
		builder.WriteString("\n")
	}
	return strings.TrimSpace(builder.String())
}

func normalizedToRecordedDecisions(normalized []ReviewDecisionNormalized) []ExternalReviewDecision {
	out := make([]ExternalReviewDecision, 0, len(normalized))
	for _, item := range normalized {
		out = append(out, ExternalReviewDecision{
			ItemID:    item.ItemID,
			Action:    item.Decision,
			Reason:    item.Reason,
			DecidedBy: item.DecidedBy,
		})
	}
	return out
}

type reviewDecisionModelOutput struct {
	Scope       string `json:"scope"`
	ScopeReason string `json:"scope_reason"`
	Spec        string `json:"spec"`
	Plan        string `json:"plan"`
}

func extractJSONPayload(text string) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "```") {
		rest := strings.TrimPrefix(trimmed, "```")
		if idx := strings.IndexByte(rest, '\n'); idx >= 0 {
			rest = rest[idx+1:]
		} else {
			rest = ""
		}
		rest = strings.TrimSpace(rest)
		if strings.HasSuffix(rest, "```") {
			rest = strings.TrimSpace(strings.TrimSuffix(rest, "```"))
		}
		return rest
	}
	return trimmed
}

func parseReviewDecisionModelOutput(text string) (reviewDecisionModelOutput, error) {
	payload := extractJSONPayload(text)
	decoder := json.NewDecoder(strings.NewReader(payload))
	decoder.DisallowUnknownFields()
	var out reviewDecisionModelOutput
	if err := decoder.Decode(&out); err != nil {
		return out, fmt.Errorf("saída do modelo inválida no preview: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		return out, errors.New("saída do modelo inválida no preview: conteúdo extra após o JSON")
	}
	out.Scope = strings.ToUpper(strings.TrimSpace(out.Scope))
	out.ScopeReason = strings.TrimSpace(out.ScopeReason)
	if out.Scope != ReviewDecisionScopeOK && out.Scope != ReviewDecisionScopeChange {
		return out, fmt.Errorf("scope inválido no preview: %q", out.Scope)
	}
	if out.Scope == ReviewDecisionScopeChange && out.ScopeReason == "" {
		return out, errors.New("scope_reason obrigatório quando scope=SCOPE_CHANGE")
	}
	return out, nil
}

// PreviewReviewDecision gera e persiste um preview isolado, sem alterar o
// worktree, run.json ou events.jsonl.
func (p *Pipeline) PreviewReviewDecision(ctx context.Context, runID string, in ReviewDecisionPreviewInput) (*ReviewDecisionPreview, error) {
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return nil, fmt.Errorf("carregando run %s: %w", runID, err)
	}
	if err := validateReviewDecisionRunForPreview(p, run); err != nil {
		return nil, err
	}
	normalized, err := decisionEditsFromInput(in.Decisions, in.Origin)
	if err != nil {
		return nil, err
	}
	pendingSet := make(map[string]bool, len(run.ExternalReview.PendingDecision))
	for _, id := range run.ExternalReview.PendingDecision {
		pendingSet[id] = true
	}
	for _, item := range normalized {
		if decisionRecordIndex(run.ExternalReview, item.ItemID) >= 0 {
			return nil, fmt.Errorf("item %s já possui decisão registrada", item.ItemID)
		}
		if !pendingSet[item.ItemID] {
			return nil, fmt.Errorf("item %s não está em pending_decision", item.ItemID)
		}
	}

	specBytes, err := readWorkArtifactBytes(run, "spec.md")
	if err != nil {
		return nil, err
	}
	planBytes, err := readWorkArtifactBytes(run, "plan.md")
	if err != nil {
		return nil, err
	}
	intakeBytes, _ := readWorkArtifactBytes(run, "intake.md")

	_, pr, review, err := p.readExternalReviewForDecision(ctx, run)
	if err != nil {
		return nil, err
	}
	_ = pr
	allResolved, err := p.resolveAllPendingDecisionItems(run, review)
	if err != nil {
		return nil, err
	}
	snapshotByID := make(map[string]source.PullRequestFeedback, len(allResolved))
	for _, item := range allResolved {
		snapshotByID[item.ID] = item
	}
	batchSnapshot := make([]source.PullRequestFeedback, 0, len(normalized))
	for _, item := range normalized {
		snapshot, ok := snapshotByID[item.ItemID]
		if !ok {
			return nil, fmt.Errorf("item %s não resolvido no snapshot do preview", item.ItemID)
		}
		batchSnapshot = append(batchSnapshot, snapshot)
	}
	sort.SliceStable(batchSnapshot, func(i, j int) bool { return batchSnapshot[i].ID < batchSnapshot[j].ID })

	feedbackFingerprint := FeedbackFingerprint(review)
	specBeforeHash := sha256HexBytes(specBytes)
	planBeforeHash := sha256HexBytes(planBytes)
	stateFingerprint := DecisionStateFingerprint(run, specBeforeHash, planBeforeHash)

	hasAccept := false
	acceptedSnapshots := make([]source.PullRequestFeedback, 0)
	for _, item := range normalized {
		if item.Decision == ReviewDecisionAccept {
			hasAccept = true
			acceptedSnapshots = append(acceptedSnapshots, snapshotByID[item.ItemID])
		}
	}

	scope := ReviewDecisionScopeOK
	scopeReason := ""
	specAfter := string(specBytes)
	planAfter := string(planBytes)
	specDiff := ""
	planDiff := ""
	var previewUsage *engine.Usage
	warnings := []string{"o preview não aplica a emenda; use review-decision com preview_id e confirmação"}

	if hasAccept {
		output, usage, err := p.generateReviewDecisionPreview(ctx, run, intakeBytes, specBytes, planBytes, normalized, acceptedSnapshots, in.BudgetUSD)
		if err != nil {
			return nil, err
		}
		previewUsage = usage
		scope = output.Scope
		scopeReason = output.ScopeReason
		if strings.TrimSpace(output.Spec) == "" || strings.TrimSpace(output.Plan) == "" {
			return nil, errors.New("modelo devolveu spec/plan vazios no preview")
		}
		if output.Spec == string(specBytes) && output.Plan == string(planBytes) {
			return nil, errors.New("modelo não alterou spec.md nem plan.md no preview")
		}
		specAfter = output.Spec
		planAfter = output.Plan
		specDiff = unifiedDiffBytes("spec.md", specBytes, []byte(specAfter))
		planDiff = unifiedDiffBytes("plan.md", planBytes, []byte(planAfter))
		if scope == ReviewDecisionScopeChange {
			warnings = append(warnings, "SCOPE_CHANGE: o apply será recusado; abra uma nova run para mudar o objetivo")
		}
	}

	// Reconfere os hashes do worktree antes de persistir: o preview não pode
	// capturar uma base que já mudou durante a geração.
	currentSpec, err := readWorkArtifactBytes(run, "spec.md")
	if err != nil {
		return nil, err
	}
	currentPlan, err := readWorkArtifactBytes(run, "plan.md")
	if err != nil {
		return nil, err
	}
	if sha256HexBytes(currentSpec) != specBeforeHash || sha256HexBytes(currentPlan) != planBeforeHash {
		return nil, errors.New("spec.md/plan.md mudaram durante a geração do preview")
	}

	createdAt := time.Now().UTC()
	preview := &ReviewDecisionPreview{
		RunID:               run.ID,
		Status:              run.Status,
		Stage:               run.Stage,
		PendingDecision:     append([]string(nil), run.ExternalReview.PendingDecision...),
		FeedbackFingerprint: feedbackFingerprint,
		ItemsSnapshot:       batchSnapshot,
		Decisions:           normalized,
		Scope:               scope,
		ScopeReason:         scopeReason,
		SpecBeforeHash:      specBeforeHash,
		SpecAfterHash:       sha256HexBytes([]byte(specAfter)),
		PlanBeforeHash:      planBeforeHash,
		PlanAfterHash:       sha256HexBytes([]byte(planAfter)),
		SpecAfter:           specAfter,
		PlanAfter:           planAfter,
		SpecDiff:            specDiff,
		PlanDiff:            planDiff,
		StateFingerprint:    stateFingerprint,
		Usage:               previewUsage,
		CreatedAt:           createdAt,
		ExpiresAt:           createdAt.Add(reviewDecisionPreviewTTL),
		Warnings:            warnings,
	}
	preview.PreviewID = reviewDecisionPreviewID(preview)
	dir := reviewDecisionPreviewDir(p.runDir(run))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(preview, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(reviewDecisionPreviewPath(p.runDir(run), preview.PreviewID), append(data, '\n'), 0o644); err != nil {
		return nil, err
	}
	return preview, nil
}

func (p *Pipeline) generateReviewDecisionPreview(
	ctx context.Context,
	run *RunState,
	intakeBytes, specBytes, planBytes []byte,
	normalized []ReviewDecisionNormalized,
	acceptedSnapshots []source.PullRequestFeedback,
	budget float64,
) (reviewDecisionModelOutput, *engine.Usage, error) {
	tmpDir, err := os.MkdirTemp("", "aiw-review-decision-preview-*")
	if err != nil {
		return reviewDecisionModelOutput{}, nil, err
	}
	defer os.RemoveAll(tmpDir)
	intakePath := filepath.Join(tmpDir, ".aiw-run", "intake.md")
	specPath := filepath.Join(tmpDir, "spec.md")
	planPath := filepath.Join(tmpDir, "plan.md")
	if err := os.MkdirAll(filepath.Dir(intakePath), 0o755); err != nil {
		return reviewDecisionModelOutput{}, nil, err
	}
	if err := os.WriteFile(intakePath, intakeBytes, 0o644); err != nil {
		return reviewDecisionModelOutput{}, nil, err
	}
	if err := os.WriteFile(specPath, specBytes, 0o644); err != nil {
		return reviewDecisionModelOutput{}, nil, err
	}
	if err := os.WriteFile(planPath, planBytes, 0o644); err != nil {
		return reviewDecisionModelOutput{}, nil, err
	}
	data := p.promptData(run)
	data.Worktree = tmpDir
	data.IntakePath = intakePath
	data.SpecPath = specPath
	data.PlanPath = planPath
	data.ReviewDecisionSpec = string(specBytes)
	data.ReviewDecisionPlan = string(planBytes)
	data.ReviewDecisionFeedback = externalFeedbackText(acceptedSnapshots)
	data.HumanDecisions = reviewDecisionHumanDecisions(normalizedToRecordedDecisions(normalized))
	prompt, err := renderPromptNoAudit(p, "review-decision-preview", data)
	if err != nil {
		return reviewDecisionModelOutput{}, nil, err
	}
	engineName, model := p.engineFor(run, "correct")
	eng, err := p.Engines.Get(engineName)
	if err != nil {
		return reviewDecisionModelOutput{}, nil, err
	}
	res, err := eng.Run(ctx, engine.Request{
		Stage:   "review-decision-preview",
		Prompt:  prompt,
		Workdir: tmpDir,
		Model:   model,
		Timeout: p.Cfg.Defaults.Timeout.Std(),
	})
	if err != nil {
		return reviewDecisionModelOutput{}, nil, err
	}
	out, err := parseReviewDecisionModelOutput(res.Output)
	if err != nil {
		return out, nil, err
	}
	usage := res.Usage
	return out, &usage, nil
}

// ValidateReviewDecisionPreview faz a pré-validação somente leitura do preview
// persistido, sem eventos, sem remover o preview e sem chamar o modelo.
func (p *Pipeline) ValidateReviewDecisionPreview(ctx context.Context, runID, previewID string) (*ReviewDecisionPreview, error) {
	previewID = strings.TrimSpace(previewID)
	if !reviewDecisionPreviewIDPattern.MatchString(previewID) {
		return nil, fmt.Errorf("preview_id inválido: %q", previewID)
	}
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return nil, fmt.Errorf("carregando run %s: %w", runID, err)
	}
	path := reviewDecisionPreviewPath(p.runDir(run), previewID)
	preview, err := readReviewDecisionPreview(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("preview %s não encontrado ou já consumido", previewID)
		}
		return nil, err
	}
	if err := p.validateReviewDecisionPreviewState(ctx, run, preview, previewID, time.Now().UTC()); err != nil {
		return nil, err
	}
	return preview, nil
}

func readReviewDecisionPreview(path string) (*ReviewDecisionPreview, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var preview ReviewDecisionPreview
	if err := json.Unmarshal(data, &preview); err != nil {
		return nil, fmt.Errorf("preview inválido: %w", err)
	}
	return &preview, nil
}

func (p *Pipeline) validateReviewDecisionPreviewState(ctx context.Context, run *RunState, preview *ReviewDecisionPreview, previewID string, now time.Time) error {
	if preview.PreviewID != previewID {
		return errors.New("preview expirado ou inválido")
	}
	if preview.RunID != run.ID {
		return fmt.Errorf("preview pertence a outra run (preview_run_id=%s, run_id=%s)", preview.RunID, run.ID)
	}
	if preview.CreatedAt.IsZero() || preview.ExpiresAt.IsZero() ||
		!preview.ExpiresAt.Equal(preview.CreatedAt.Add(reviewDecisionPreviewTTL)) {
		return errors.New("preview expirado ou inválido")
	}
	if now.After(preview.ExpiresAt) {
		return errors.New("preview expirado ou inválido")
	}
	if recalculated := reviewDecisionPreviewID(preview); recalculated != previewID {
		return errors.New("preview expirado ou inválido")
	}
	if preview.Scope != ReviewDecisionScopeOK && preview.Scope != ReviewDecisionScopeChange {
		return errors.New("preview expirado ou inválido")
	}
	if sha256HexString(preview.SpecAfter) != preview.SpecAfterHash || sha256HexString(preview.PlanAfter) != preview.PlanAfterHash {
		return errors.New("preview expirado ou inválido")
	}
	if err := validateReviewDecisionRunForPreview(p, run); err != nil {
		return err
	}
	if len(preview.Decisions) == 0 {
		return errors.New("preview expirado ou inválido")
	}
	pendingSet := make(map[string]bool, len(run.ExternalReview.PendingDecision))
	for _, id := range run.ExternalReview.PendingDecision {
		pendingSet[id] = true
	}
	snapshotSet := make(map[string]bool, len(preview.ItemsSnapshot))
	for _, item := range preview.ItemsSnapshot {
		snapshotSet[item.ID] = true
	}
	for _, decision := range preview.Decisions {
		if strings.TrimSpace(decision.ItemID) == "" || strings.TrimSpace(decision.Reason) == "" {
			return errors.New("preview expirado ou inválido")
		}
		switch decision.Decision {
		case ReviewDecisionAccept, ReviewDecisionReject, ReviewDecisionDefer:
		default:
			return errors.New("preview expirado ou inválido")
		}
		if decisionRecordIndex(run.ExternalReview, decision.ItemID) >= 0 || !pendingSet[decision.ItemID] {
			return errors.New("preview expirado ou inválido")
		}
		if !snapshotSet[decision.ItemID] {
			return errors.New("preview expirado ou inválido")
		}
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
		return errors.New("preview expirado ou inválido")
	}
	if DecisionStateFingerprint(run, preview.SpecBeforeHash, preview.PlanBeforeHash) != preview.StateFingerprint {
		return errors.New("preview expirado ou inválido")
	}
	_, _, review, err := p.readExternalReviewForDecision(ctx, run)
	if err != nil {
		return err
	}
	if FeedbackFingerprint(review) != preview.FeedbackFingerprint {
		return errors.New("preview expirado ou inválido")
	}
	return nil
}

const reviewDiffContext = 3
const reviewDiffMaxLines = 5000
const reviewDiffMaxCells = 4_000_000

type reviewDiffOp struct {
	kind      byte
	text      string
	oldBefore int
	newBefore int
}

func unifiedDiffBytes(relPath string, oldBytes, newBytes []byte) string {
	oldLines := reviewSplitLines(oldBytes)
	newLines := reviewSplitLines(newBytes)
	ops := reviewBuildDiffOps(oldLines, newLines)
	changed := make([]int, 0)
	for index, op := range ops {
		if op.kind != ' ' {
			changed = append(changed, index)
		}
	}
	if len(changed) == 0 {
		return ""
	}
	relPath = strings.ReplaceAll(relPath, "\\", "/")
	var builder strings.Builder
	fmt.Fprintf(&builder, "--- a/%s\n", relPath)
	fmt.Fprintf(&builder, "+++ b/%s\n", relPath)
	for i := 0; i < len(changed); {
		start := changed[i] - reviewDiffContext
		if start < 0 {
			start = 0
		}
		end := changed[i] + reviewDiffContext
		j := i
		for j+1 < len(changed) && changed[j+1]-reviewDiffContext <= end {
			end = changed[j+1] + reviewDiffContext
			j++
		}
		if end >= len(ops) {
			end = len(ops) - 1
		}
		reviewWriteHunk(&builder, ops, start, end)
		i = j + 1
	}
	return builder.String()
}

func reviewSplitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func reviewBuildDiffOps(oldLines, newLines []string) []reviewDiffOp {
	if len(oldLines) > reviewDiffMaxLines || len(newLines) > reviewDiffMaxLines ||
		len(oldLines)*len(newLines) > reviewDiffMaxCells {
		return reviewReplacementOps(oldLines, newLines)
	}
	n, m := len(oldLines), len(newLines)
	dp := make([][]int32, n+1)
	for i := range dp {
		dp[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	ops := make([]reviewDiffOp, 0, n+m)
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && oldLines[i] == newLines[j]:
			ops = append(ops, reviewDiffOp{kind: ' ', text: oldLines[i], oldBefore: i, newBefore: j})
			i++
			j++
		case j < m && (i == n || dp[i][j+1] > dp[i+1][j]):
			ops = append(ops, reviewDiffOp{kind: '+', text: newLines[j], oldBefore: i, newBefore: j})
			j++
		default:
			ops = append(ops, reviewDiffOp{kind: '-', text: oldLines[i], oldBefore: i, newBefore: j})
			i++
		}
	}
	return ops
}

func reviewReplacementOps(oldLines, newLines []string) []reviewDiffOp {
	ops := make([]reviewDiffOp, 0, len(oldLines)+len(newLines))
	for i, line := range oldLines {
		ops = append(ops, reviewDiffOp{kind: '-', text: line, oldBefore: i, newBefore: 0})
	}
	for j, line := range newLines {
		ops = append(ops, reviewDiffOp{kind: '+', text: line, oldBefore: len(oldLines), newBefore: j})
	}
	return ops
}

func reviewWriteHunk(builder *strings.Builder, ops []reviewDiffOp, start, end int) {
	oldStart := ops[start].oldBefore + 1
	newStart := ops[start].newBefore + 1
	oldCount, newCount := 0, 0
	for _, op := range ops[start : end+1] {
		if op.kind != '+' {
			oldCount++
		}
		if op.kind != '-' {
			newCount++
		}
	}
	if oldCount == 0 {
		oldStart = ops[start].oldBefore
	}
	if newCount == 0 {
		newStart = ops[start].newBefore
	}
	fmt.Fprintf(builder, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
	for _, op := range ops[start : end+1] {
		fmt.Fprintf(builder, "%c%s\n", op.kind, op.text)
	}
}
