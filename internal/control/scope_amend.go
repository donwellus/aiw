package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/worktree"
)

const (
	scopeAmendMarkerReason  = "scope_amend"
	scopeAmendPreviewPrefix = "sp-"
)

// Deny-list mínima de caminhos de estado/internos e segredos/credenciais que
// nunca podem ser autorizados por emenda de escopo. Pode ser estendida em
// constante documentada, sem alterar a política de arquivos protegidos
// (spec/plan/requirements) do review.
var scopeAmendDeniedSegments = map[string]bool{
	".aiw-run": true, ".aiw": true, ".git": true,
	".ssh": true, ".aws": true, ".gnupg": true,
}

var scopeAmendDeniedPatterns = []string{
	".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx",
	"id_rsa*", "id_ed25519*", ".netrc", ".npmrc", ".pypirc",
}

var windowsVolumePattern = regexp.MustCompile(`^[A-Za-z]:`)

type ScopeAmendPreview struct {
	PreviewID           string                        `json:"preview_id"`
	RunID               string                        `json:"run_id"`
	Status              string                        `json:"status"`
	Stage               string                        `json:"stage"`
	Feedback            string                        `json:"feedback"`
	Paths               []string                      `json:"paths"`
	CurrentBlockers     []string                      `json:"current_blockers"`
	DiffFiles           []string                      `json:"diff_files"`
	OutOfScopePaths     []string                      `json:"out_of_scope_paths"`
	UncoveredPaths      []string                      `json:"uncovered_paths,omitempty"`
	ReviewProgress      *pipeline.ReviewProgressState `json:"review_progress,omitempty"`
	ReviewCheckpoints   []ScopeReviewCheckpoint       `json:"review_checkpoints,omitempty"`
	AffectedReviewParts []int                         `json:"affected_review_parts,omitempty"`
	StagesReset         []string                      `json:"stages_reset"`
	ArtifactsRemoved    []string                      `json:"artifacts_removed,omitempty"`
	Warnings            []string                      `json:"warnings,omitempty"`
}

type ScopeReviewCheckpoint struct {
	Round int      `json:"round"`
	Files []string `json:"files,omitempty"`
}

type ScopeAmendResult struct {
	RunID     string                  `json:"run_id"`
	PreviewID string                  `json:"preview_id"`
	Stage     string                  `json:"stage"`
	Paths     []string                `json:"paths"`
	Round     int                     `json:"round"`
	Amendment pipeline.ScopeAmendment `json:"amendment"`
}

// NormalizeScopeAmendPaths valida e normaliza paths/globs para caminho relativo
// POSIX dentro do worktree, deduplicando preservando a primeira ocorrência.
func NormalizeScopeAmendPaths(worktreeRoot string, raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("paths vazio")
	}
	realRoot, err := filepath.EvalSymlinks(worktreeRoot)
	if err != nil {
		return nil, fmt.Errorf("worktree %s inacessível: %w", worktreeRoot, err)
	}
	realRoot, err = filepath.Abs(realRoot)
	if err != nil {
		return nil, fmt.Errorf("resolvendo worktree %s: %w", worktreeRoot, err)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			return nil, errors.New("path vazio")
		}
		normalized, err := normalizeScopeAmendPath(realRoot, trimmed)
		if err != nil {
			return nil, err
		}
		if seen[normalized] {
			continue
		}
		seen[normalized] = true
		out = append(out, normalized)
	}
	return out, nil
}

func normalizeScopeAmendPath(realRoot, raw string) (string, error) {
	if strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", fmt.Errorf("path %q contém caractere de controle", raw)
	}
	slash := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(slash, "/") {
		return "", fmt.Errorf("path %q deve ser relativo", raw)
	}
	if windowsVolumePattern.MatchString(slash) {
		return "", fmt.Errorf("path %q deve ser relativo", raw)
	}
	for _, segment := range strings.Split(slash, "/") {
		if segment == ".." {
			return "", fmt.Errorf("path %q não pode conter '..'", raw)
		}
	}
	cleaned := path.Clean(slash)
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("path %q inválido", raw)
	}
	if scopePathDenied(cleaned) {
		return "", fmt.Errorf("path %q não pode ser autorizado (estado/interno ou segredo)", raw)
	}
	if err := ensureScopePathWithinWorktree(realRoot, cleaned); err != nil {
		return "", err
	}
	return cleaned, nil
}

func scopePathDenied(cleaned string) bool {
	for _, segment := range strings.Split(cleaned, "/") {
		if segment == "" {
			continue
		}
		if scopeAmendDeniedSegments[segment] {
			return true
		}
		for _, pattern := range scopeAmendDeniedPatterns {
			if matched, err := path.Match(pattern, segment); err == nil && matched {
				return true
			}
		}
		if strings.ContainsAny(segment, "*?[") {
			if scopeDeniedGlobPrefix(staticMetaPrefix(segment)) {
				return true
			}
		}
	}
	base := path.Base(cleaned)
	for _, pattern := range scopeAmendDeniedPatterns {
		if matched, err := path.Match(pattern, base); err == nil && matched {
			return true
		}
	}
	return false
}

func scopeDeniedGlobPrefix(prefix string) bool {
	if prefix == "" {
		return false
	}
	for denied := range scopeAmendDeniedSegments {
		if strings.HasPrefix(denied, prefix) || strings.HasPrefix(prefix, denied) {
			return true
		}
	}
	for _, pattern := range scopeAmendDeniedPatterns {
		patternPrefix := staticMetaPrefix(pattern)
		if patternPrefix == "" {
			continue
		}
		if strings.HasPrefix(patternPrefix, prefix) || strings.HasPrefix(prefix, patternPrefix) {
			return true
		}
	}
	return false
}

func staticMetaPrefix(value string) string {
	index := strings.IndexAny(value, "*?[")
	if index < 0 {
		return value
	}
	return value[:index]
}

func staticScopePathPrefix(cleaned string) string {
	var kept []string
	for _, segment := range strings.Split(cleaned, "/") {
		if strings.ContainsAny(segment, "*?[") {
			break
		}
		kept = append(kept, segment)
	}
	return strings.Join(kept, "/")
}

func ensureScopePathWithinWorktree(realRoot, cleaned string) error {
	prefix := staticScopePathPrefix(cleaned)
	candidate := realRoot
	if prefix != "" {
		candidate = filepath.Join(realRoot, filepath.FromSlash(prefix))
	}
	current := candidate
	for {
		if _, err := os.Lstat(current); err == nil {
			resolved, evalErr := filepath.EvalSymlinks(current)
			if evalErr != nil {
				return fmt.Errorf("path %q: symlink inválido: %w", cleaned, evalErr)
			}
			resolved, absErr := filepath.Abs(resolved)
			if absErr != nil {
				return fmt.Errorf("path %q: resolvendo symlink: %w", cleaned, absErr)
			}
			rel, relErr := filepath.Rel(realRoot, resolved)
			if relErr != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				return fmt.Errorf("path %q escapa do worktree", cleaned)
			}
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("path %q inacessível: %w", cleaned, err)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return fmt.Errorf("path %q escapa do worktree", cleaned)
		}
		current = parent
	}
}

// extractScopePaths extrai tokens parecidos com caminho de spec/plan (tokens
// relativos, com diretório, sem URL/absoluto/..), normalizados.
func extractScopePaths(content string) []string {
	seen := map[string]bool{}
	var out []string
	for _, field := range strings.Fields(content) {
		token := field
		for _, part := range strings.Split(token, ",") {
			normalized, ok := normalizeScopeToken(part)
			if !ok || seen[normalized] {
				continue
			}
			seen[normalized] = true
			out = append(out, normalized)
		}
	}
	return out
}

func normalizeScopeToken(token string) (string, bool) {
	for {
		before := token
		token = strings.TrimSpace(token)
		token = strings.TrimLeft(token, "`\"'([{<")
		token = strings.TrimRight(token, "`\"'.,;:)]}>")
		token = strings.TrimSpace(token)
		if token == before {
			break
		}
	}
	if token == "" {
		return "", false
	}
	if strings.ContainsFunc(token, func(r rune) bool {
		return r < 0x20 || r == 0x7f || unicode.IsControl(r)
	}) {
		return "", false
	}
	lower := strings.ToLower(token)
	if strings.Contains(token, "://") || strings.HasPrefix(lower, "mailto:") {
		return "", false
	}
	slash := strings.ReplaceAll(token, "\\", "/")
	if strings.HasPrefix(slash, "/") || windowsVolumePattern.MatchString(slash) {
		return "", false
	}
	for _, segment := range strings.Split(slash, "/") {
		if segment == ".." {
			return "", false
		}
	}
	cleaned := path.Clean(slash)
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	if !strings.Contains(cleaned, "/") {
		return "", false
	}
	return cleaned, true
}

func scopePathCovered(file string, patterns []string) bool {
	for _, pattern := range patterns {
		if matchScopePattern(pattern, file) {
			return true
		}
	}
	return false
}

func matchScopePattern(pattern, file string) bool {
	pattern = strings.TrimSuffix(pattern, "/")
	if pattern == "" {
		return false
	}
	if file == pattern {
		return true
	}
	if !strings.ContainsAny(pattern, "*?[") {
		return strings.HasPrefix(file, pattern+"/")
	}
	return matchScopeSegments(strings.Split(pattern, "/"), strings.Split(file, "/"))
}

func matchScopeSegments(pattern, file []string) bool {
	if len(pattern) == 0 {
		return len(file) == 0
	}
	if pattern[0] == "**" {
		if matchScopeSegments(pattern[1:], file) {
			return true
		}
		if len(file) == 0 {
			return false
		}
		return matchScopeSegments(pattern, file[1:])
	}
	if len(file) == 0 {
		return false
	}
	matched, err := path.Match(pattern[0], file[0])
	if err != nil || !matched {
		return false
	}
	return matchScopeSegments(pattern[1:], file[1:])
}

func readRunArtifact(cfg *config.Config, run *pipeline.RunState, name string) ([]byte, bool) {
	paths := []string{
		filepath.Join(run.Worktree, pipeline.ArtifactsDirName, name),
		filepath.Join(cfg.RunsDir(), run.ID, pipeline.ParkedArtifactsDirName, name),
		filepath.Join(cfg.RunsDir(), run.ID, name),
	}
	for _, candidate := range paths {
		data, err := os.ReadFile(candidate)
		if err == nil {
			return data, true
		}
	}
	return nil, false
}

func scopeContentHash(found bool, data []byte) string {
	if !found {
		sum := sha256.Sum256([]byte("aiw-absent\x00"))
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type scopePreviewProgress struct {
	Round    int      `json:"round"`
	Step     string   `json:"step"`
	Part     int      `json:"part,omitempty"`
	Total    int      `json:"total,omitempty"`
	Blockers []string `json:"blockers,omitempty"`
}

func normalizedScopePreviewProgress(progress *pipeline.ReviewProgressState) scopePreviewProgress {
	if progress == nil {
		return scopePreviewProgress{Round: 0, Step: pipeline.ReviewStepReview}
	}
	normalized := scopePreviewProgress{
		Round:    progress.Round,
		Step:     progress.Step,
		Part:     progress.Part,
		Total:    progress.Total,
		Blockers: append([]string(nil), progress.Blockers...),
	}
	if normalized.Round < 0 {
		normalized.Round = 0
	}
	switch normalized.Step {
	case pipeline.ReviewStepReview, pipeline.ReviewStepCorrect, pipeline.ReviewStepTests:
	default:
		normalized.Step = pipeline.ReviewStepReview
	}
	if normalized.Step != pipeline.ReviewStepReview {
		normalized.Part = 0
		normalized.Total = 0
	}
	if normalized.Part < 1 || normalized.Total < 1 {
		normalized.Part = 0
		normalized.Total = 0
	}
	if len(normalized.Blockers) == 0 {
		normalized.Blockers = nil
	}
	return normalized
}

func scopeAmendPreviewID(run *pipeline.RunState, paths []string, feedback, diff string, specData []byte, specFound bool, planData []byte, planFound bool) string {
	type stageState struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	stages := make([]stageState, 0, len(run.Stages))
	for _, stage := range run.Stages {
		stages = append(stages, stageState{Name: stage.Name, Status: stage.Status})
	}
	payload := struct {
		RunID           string                    `json:"run_id"`
		Status          string                    `json:"status"`
		Stage           string                    `json:"stage"`
		Stages          []stageState              `json:"stages"`
		Gates           map[string]string         `json:"gates,omitempty"`
		ReviewProgress  scopePreviewProgress      `json:"review_progress"`
		ScopeAmendments []pipeline.ScopeAmendment `json:"scope_amendments,omitempty"`
		Paths           []string                  `json:"paths"`
		Feedback        string                    `json:"feedback"`
		DiffSHA256      string                    `json:"diff_sha256"`
		SpecSHA256      string                    `json:"spec_sha256"`
		PlanSHA256      string                    `json:"plan_sha256"`
	}{
		RunID:           run.ID,
		Status:          run.Status,
		Stage:           run.Stage,
		Stages:          stages,
		Gates:           run.Gates,
		ReviewProgress:  normalizedScopePreviewProgress(run.ReviewProgress),
		ScopeAmendments: run.ScopeAmendments,
		Paths:           paths,
		Feedback:        strings.TrimSpace(feedback),
		DiffSHA256:      scopeContentHash(true, []byte(diff)),
		SpecSHA256:      scopeContentHash(specFound, specData),
		PlanSHA256:      scopeContentHash(planFound, planData),
	}
	data, _ := json.Marshal(payload)
	sum := sha256.Sum256(data)
	return scopeAmendPreviewPrefix + hex.EncodeToString(sum[:])[:16]
}

// PreviewScopeAmend valida elegibilidade/entrada e monta o preview read-only.
func PreviewScopeAmend(cfg *config.Config, runID, feedback string, paths []string) (*ScopeAmendPreview, error) {
	if cfg == nil {
		return nil, errors.New("config ausente")
	}
	if err := ValidateRunID(runID); err != nil {
		return nil, err
	}
	feedback = strings.TrimSpace(feedback)
	if feedback == "" {
		return nil, errors.New("feedback vazio")
	}
	if len(paths) == 0 {
		return nil, errors.New("paths vazio")
	}
	run, err := pipeline.LoadRun(cfg, runID)
	if err != nil {
		return nil, err
	}
	if run.Status != "paused" {
		if run.Status == "needs_input" {
			return nil, errors.New("run está needs_input; use aiw_answer")
		}
		return nil, fmt.Errorf("emenda de escopo só é permitida em run pausada em review (status atual: %s)", run.Status)
	}
	if run.Stage != "review" {
		return nil, fmt.Errorf("emenda de escopo só é permitida em run pausada em review (estágio atual: %s)", run.Stage)
	}
	info, err := os.Stat(run.Worktree)
	if err != nil {
		return nil, fmt.Errorf("worktree %s inacessível: %w", run.Worktree, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("worktree %s inacessível: não é diretório", run.Worktree)
	}
	normalizedPaths, err := NormalizeScopeAmendPaths(run.Worktree, paths)
	if err != nil {
		return nil, err
	}

	ctx := context.Background()
	baseCommit := strings.TrimSpace(run.BaseCommit)
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: baseCommit}
	if baseCommit == "" {
		resolved, revErr := wt.RevParse(ctx, "HEAD")
		if revErr != nil {
			return nil, fmt.Errorf("resolvendo commit base do worktree: %w", revErr)
		}
		baseCommit = resolved
		wt.BaseCommit = baseCommit
	}
	tree, err := wt.ContentTree(ctx)
	if err != nil {
		return nil, fmt.Errorf("lendo conteúdo do worktree para diff: %w", err)
	}
	diff, err := wt.DiffTrees(ctx, baseCommit, tree)
	if err != nil {
		return nil, fmt.Errorf("calculando diff do worktree: %w", err)
	}

	diffFiles := pipeline.DiffFilePaths(diff)
	if diffFiles == nil {
		diffFiles = []string{}
	}
	specData, specFound := readRunArtifact(cfg, run, "spec.md")
	planData, planFound := readRunArtifact(cfg, run, "plan.md")
	scopePatterns := append(extractScopePaths(string(specData)), extractScopePaths(string(planData))...)
	for _, amendment := range run.ScopeAmendments {
		scopePatterns = append(scopePatterns, amendment.Paths...)
	}

	outOfScope := make([]string, 0)
	for _, file := range diffFiles {
		if !scopePathCovered(file, scopePatterns) {
			outOfScope = append(outOfScope, file)
		}
	}
	outOfScope = sortedUniqueStrings(outOfScope)
	uncovered := make([]string, 0)
	for _, file := range outOfScope {
		if !scopePathCovered(file, normalizedPaths) {
			uncovered = append(uncovered, file)
		}
	}
	if len(uncovered) == 0 {
		uncovered = nil
	}

	blockers := []string{}
	if run.ReviewProgress != nil && len(run.ReviewProgress.Blockers) > 0 {
		blockers = append(blockers, run.ReviewProgress.Blockers...)
	} else if data, found := readRunArtifact(cfg, run, "review-blockers.md"); found {
		if parsed := pipeline.ParseReviewBlocking(string(data)); len(parsed) > 0 {
			blockers = append(blockers, parsed...)
		}
	}

	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	summaries := pipeline.LoadReviewCheckpointSummaries(run, runDir)
	checkpoints := make([]ScopeReviewCheckpoint, 0, len(summaries))
	partSet := map[int]bool{}
	if run.ReviewProgress != nil && run.ReviewProgress.Part > 0 {
		partSet[run.ReviewProgress.Part] = true
	}
	limit := cfg.Defaults.ReviewMaxDiffBytesValue()
	for _, summary := range summaries {
		checkpoints = append(checkpoints, ScopeReviewCheckpoint{
			Round: summary.Round,
			Files: append([]string(nil), summary.Files...),
		})
		for _, part := range pipeline.ReviewPartsForFiles(diff, summary.Files, limit) {
			partSet[part] = true
		}
	}
	affectedParts := make([]int, 0, len(partSet))
	for part := range partSet {
		affectedParts = append(affectedParts, part)
	}
	sort.Ints(affectedParts)
	if len(affectedParts) == 0 {
		affectedParts = nil
	}
	if len(checkpoints) == 0 {
		checkpoints = nil
	}

	artifacts := make([]string, 0, 3)
	if hasReviewCheckpoints(cfg, run) {
		artifacts = append(artifacts, pipeline.ReviewCheckpointsFile)
	}
	if hasAnyReviewArtifact(reviewStatePaths(cfg, run)) {
		artifacts = append(artifacts, pipeline.ReviewStateFile)
	}
	if hasAnyReviewArtifact(reviewStateInvalidatedPaths(cfg, run)) {
		artifacts = append(artifacts, pipeline.ReviewStateInvalidatedFile)
	}

	warnings := []string{
		"Este preview não aprova a emenda; a confirmação final é humana.",
	}
	if len(uncovered) > 0 {
		warnings = append(warnings, fmt.Sprintf("Os paths propostos não cobrem todos os arquivos fora de escopo atuais: %s", strings.Join(uncovered, ", ")))
	}
	warnings = append(warnings, "Arquivos autorizados continuam sujeitos a corretude, cobertura de testes, segurança e demais critérios.")

	progressCopy := (*pipeline.ReviewProgressState)(nil)
	if run.ReviewProgress != nil {
		copied := *run.ReviewProgress
		copied.Blockers = append([]string(nil), run.ReviewProgress.Blockers...)
		progressCopy = &copied
	}

	preview := &ScopeAmendPreview{
		RunID:               run.ID,
		Status:              run.Status,
		Stage:               run.Stage,
		Feedback:            feedback,
		Paths:               append([]string(nil), normalizedPaths...),
		CurrentBlockers:     blockers,
		DiffFiles:           diffFiles,
		OutOfScopePaths:     outOfScope,
		UncoveredPaths:      uncovered,
		ReviewProgress:      progressCopy,
		ReviewCheckpoints:   checkpoints,
		AffectedReviewParts: affectedParts,
		StagesReset:         []string{"review"},
		ArtifactsRemoved:    artifacts,
		Warnings:            warnings,
	}
	preview.PreviewID = scopeAmendPreviewID(run, normalizedPaths, feedback, diff, specData, specFound, planData, planFound)
	return preview, nil
}

func sortedUniqueStrings(values []string) []string {
	if len(values) == 0 {
		return []string{}
	}
	out := append([]string(nil), values...)
	sort.Strings(out)
	dedup := out[:0]
	for i, item := range out {
		if i == 0 || item != out[i-1] {
			dedup = append(dedup, item)
		}
	}
	return dedup
}

func ValidateScopeAmendPreview(cfg *config.Config, runID, feedback string, paths []string, previewID string) (*ScopeAmendPreview, error) {
	previewID = strings.TrimSpace(previewID)
	if previewID == "" {
		return nil, errors.New("preview_id obrigatório; chame aiw_scope_preview antes de aplicar a emenda")
	}
	preview, err := PreviewScopeAmend(cfg, runID, feedback, paths)
	if err != nil {
		return nil, err
	}
	if preview.PreviewID != previewID {
		return nil, errors.New("preview expirado ou inválido; gere um novo preview")
	}
	return preview, nil
}

func ApplyScopeAmend(cfg *config.Config, runID, feedback string, paths []string, previewID string) (*pipeline.RunState, ScopeAmendResult, error) {
	preview, err := ValidateScopeAmendPreview(cfg, runID, feedback, paths, previewID)
	if err != nil {
		return nil, ScopeAmendResult{}, err
	}
	run, err := pipeline.LoadRun(cfg, runID)
	if err != nil {
		return nil, ScopeAmendResult{}, err
	}
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	if err := pipeline.RestoreParkedArtifacts(runDir, run.Worktree); err != nil {
		return nil, ScopeAmendResult{}, fmt.Errorf("restaurando artefatos estacionados da run %s: %w", runID, err)
	}

	round := 0
	if run.ReviewProgress != nil && run.ReviewProgress.Round > 0 {
		round = run.ReviewProgress.Round
	}
	amendment := pipeline.ScopeAmendment{
		Paths:     append([]string(nil), preview.Paths...),
		Feedback:  preview.Feedback,
		Round:     round,
		Origin:    pipeline.ScopeAmendmentOriginHuman,
		CreatedAt: time.Now().UTC(),
	}
	run.ScopeAmendments = append(run.ScopeAmendments, amendment)

	var reviewStage *pipeline.StageState
	for i := range run.Stages {
		if run.Stages[i].Name == "review" {
			reviewStage = &run.Stages[i]
			break
		}
	}
	if reviewStage == nil {
		return nil, ScopeAmendResult{}, errors.New("estágio review ausente na run")
	}
	reviewStage.Status = "pending"
	reviewStage.Error = ""
	reviewStage.Rounds = 0
	reviewStage.CostUSD = 0
	reviewStage.StartedAt = time.Time{}
	reviewStage.EndedAt = time.Time{}
	run.ReviewProgress = nil

	for _, artifactPath := range reviewCheckpointPaths(cfg, run) {
		if err := os.Remove(artifactPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, ScopeAmendResult{}, err
		}
	}
	for _, artifactPath := range reviewStatePaths(cfg, run) {
		if err := os.Remove(artifactPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, ScopeAmendResult{}, err
		}
	}
	parkedMarker := filepath.Join(cfg.RunsDir(), run.ID, pipeline.ParkedArtifactsDirName, pipeline.ReviewStateInvalidatedFile)
	for _, markerPath := range reviewStateInvalidatedPaths(cfg, run) {
		if markerPath == parkedMarker {
			continue
		}
		if err := writeReviewStateInvalidatedMarker(markerPath, scopeAmendMarkerReason); err != nil {
			return nil, ScopeAmendResult{}, err
		}
	}

	run.Status = "paused"
	run.Stage = "review"
	run.Error = ""
	if err := pipeline.SaveRun(cfg, run); err != nil {
		return nil, ScopeAmendResult{}, err
	}
	pipeline.AppendRunEvent(cfg, run.ID, "scope.amended", map[string]any{
		"paths":      append([]string(nil), preview.Paths...),
		"feedback":   preview.Feedback,
		"round":      round,
		"origin":     pipeline.ScopeAmendmentOriginHuman,
		"preview_id": preview.PreviewID,
		"stage":      "review",
	})
	return run, ScopeAmendResult{
		RunID:     run.ID,
		PreviewID: preview.PreviewID,
		Stage:     "review",
		Paths:     append([]string(nil), preview.Paths...),
		Round:     round,
		Amendment: amendment,
	}, nil
}
