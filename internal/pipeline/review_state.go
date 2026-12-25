package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/jsonfile"
	"github.com/donwellus/aiw/internal/worktree"
)

const (
	ReviewStateFile            = "review-state.json"
	ReviewStateInvalidatedFile = "review-state-invalidated.json"
	ReviewDiffFile             = "review-diff.patch"
)

const reviewStateVersion = 1

const (
	ReviewModeComplete   = "completa"
	ReviewModeDifference = "diferenca"
	ReviewModeVerify     = "verificacao"
)

const (
	reviewReasonNoState      = "sem_estado_anterior"
	reviewReasonInvalidState = "estado_invalido"
	reviewReasonRefine       = "refine"
	reviewReasonScopeAmend   = "scope_amend"
	reviewReasonBaseChanged  = "base_alterada"
	reviewReasonSpecChanged  = "spec_alterada"
	reviewReasonPlanChanged  = "plano_alterado"
	reviewReasonValidState   = "estado_valido_base_spec_plano_inalterados"
)

// reviewReasonOrder fixa a ordem determinística dos motivos de decisão.
var reviewReasonOrder = []string{
	reviewReasonNoState,
	reviewReasonInvalidState,
	reviewReasonRefine,
	reviewReasonScopeAmend,
	reviewReasonBaseChanged,
	reviewReasonSpecChanged,
	reviewReasonPlanChanged,
}

type reviewState struct {
	Version       int      `json:"version"`
	Round         int      `json:"round"`
	Tree          string   `json:"tree"`
	BaseCommit    string   `json:"base_commit"`
	SpecSHA256    string   `json:"spec_sha256"`
	PlanSHA256    string   `json:"plan_sha256"`
	ReviewedFiles []string `json:"reviewed_files"`
}

type reviewModeDecision struct {
	Mode        string
	Reasons     []string
	State       *reviewState
	CurrentTree string
	SpecSHA256  string
	PlanSHA256  string
}

func reviewStateWorkPath(run *RunState) string {
	return filepath.Join(run.Worktree, ".aiw-run", ReviewStateFile)
}

func reviewStateInvalidatedWorkPath(run *RunState) string {
	return filepath.Join(run.Worktree, ".aiw-run", ReviewStateInvalidatedFile)
}

func reviewStateParkedPath(run *RunState, runDir string) string {
	return parkedArtifactPath(runDir, ReviewStateFile)
}

func reviewStateInvalidatedParkedPath(run *RunState, runDir string) string {
	return parkedArtifactPath(runDir, ReviewStateInvalidatedFile)
}

func reviewStateMirrorPath(run *RunState, runDir string) string {
	return filepath.Join(runDir, ReviewStateFile)
}

func reviewStateInvalidatedMirrorPath(run *RunState, runDir string) string {
	return filepath.Join(runDir, ReviewStateInvalidatedFile)
}

func (p *Pipeline) reviewRunDir(run *RunState) string {
	if p != nil {
		return p.runDir(run)
	}
	return ""
}

func readFirstExisting(paths []string) ([]byte, bool, error) {
	var firstErr error
	for _, path := range paths {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		if err == nil {
			return data, true, nil
		}
		if !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	return nil, false, firstErr
}

// loadReviewState lê e valida o estado da última revisão concluída. Ausência,
// erro de leitura, JSON inválido ou árvore inexistente nunca falham a revisão:
// viram ausência de estado confiável com motivo distinguível.
func (p *Pipeline) loadReviewState(ctx context.Context, run *RunState) (*reviewState, string) {
	paths := []string{reviewStateWorkPath(run)}
	if runDir := p.reviewRunDir(run); runDir != "" {
		paths = append(paths,
			reviewStateParkedPath(run, runDir),
			reviewStateMirrorPath(run, runDir),
		)
	}
	data, found, readErr := readFirstExisting(paths)
	if !found {
		if readErr != nil {
			if p != nil && p.Log != nil {
				p.Log.Warn("falha ao ler estado de revisão; tratando como estado inválido", "error", readErr)
			}
			return nil, reviewReasonInvalidState
		}
		return nil, reviewReasonNoState
	}
	var state reviewState
	if err := json.Unmarshal(data, &state); err != nil {
		if p != nil && p.Log != nil {
			p.Log.Warn("estado de revisão inválido; tratando como ausência de estado confiável", "error", err)
		}
		return nil, reviewReasonInvalidState
	}
	if state.Version != reviewStateVersion ||
		state.Round < 0 ||
		strings.TrimSpace(state.Tree) == "" ||
		strings.TrimSpace(state.BaseCommit) == "" ||
		strings.TrimSpace(state.SpecSHA256) == "" ||
		strings.TrimSpace(state.PlanSHA256) == "" {
		if p != nil && p.Log != nil {
			p.Log.Warn("estado de revisão incompleto ou versão desconhecida; tratando como inválido")
		}
		return nil, reviewReasonInvalidState
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	if !wt.HasTree(ctx, state.Tree) {
		if p != nil && p.Log != nil {
			p.Log.Warn("árvore do estado de revisão não existe mais; tratando como inválido", "tree", state.Tree)
		}
		return nil, reviewReasonInvalidState
	}
	return &state, ""
}

func reviewContentHash(found bool, data []byte) string {
	if !found {
		sum := sha256.Sum256([]byte("aiw-absent\x00"))
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (p *Pipeline) reviewArtifactBytes(run *RunState, name string) ([]byte, bool) {
	paths := []string{filepath.Join(run.Worktree, ".aiw-run", name)}
	if runDir := p.reviewRunDir(run); runDir != "" {
		paths = append(paths,
			parkedArtifactPath(runDir, name),
			filepath.Join(runDir, name),
		)
	}
	data, found, _ := readFirstExisting(paths)
	return data, found
}

func (p *Pipeline) specPlanHashes(run *RunState) (string, string) {
	specData, specFound := p.reviewArtifactBytes(run, "spec.md")
	planData, planFound := p.reviewArtifactBytes(run, "plan.md")
	return reviewContentHash(specFound, specData), reviewContentHash(planFound, planData)
}

// reviewStateInvalidatedReason lê o primeiro marcador existente e devolve o
// motivo correspondente. Marcadores ausentes/ilegíveis preservam o fallback
// histórico de refine; scope_amend é distinguido pelo campo reason.
func (p *Pipeline) reviewStateInvalidatedReason(run *RunState) string {
	paths := []string{reviewStateInvalidatedWorkPath(run)}
	if runDir := p.reviewRunDir(run); runDir != "" {
		paths = append(paths,
			reviewStateInvalidatedParkedPath(run, runDir),
			reviewStateInvalidatedMirrorPath(run, runDir),
		)
	}
	for _, path := range paths {
		if _, err := os.Stat(path); err != nil {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return reviewReasonRefine
		}
		var marker struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(data, &marker); err == nil && marker.Reason == reviewReasonScopeAmend {
			return reviewReasonScopeAmend
		}
		return reviewReasonRefine
	}
	return ""
}

func orderedReviewReasons(reasons []string) []string {
	present := map[string]bool{}
	for _, reason := range reasons {
		present[reason] = true
	}
	out := make([]string, 0, len(present))
	for _, reason := range reviewReasonOrder {
		if present[reason] {
			out = append(out, reason)
		}
	}
	return out
}

func (p *Pipeline) decideReviewMode(ctx context.Context, run *RunState, round int, currentTree string) reviewModeDecision {
	decision := reviewModeDecision{
		Mode:        ReviewModeComplete,
		CurrentTree: currentTree,
	}
	decision.SpecSHA256, decision.PlanSHA256 = p.specPlanHashes(run)
	var reasons []string
	if round == 0 {
		reasons = append(reasons, reviewReasonNoState)
	} else {
		state, loadReason := p.loadReviewState(ctx, run)
		if state == nil {
			reasons = append(reasons, loadReason)
		} else {
			decision.State = state
			if state.Round != round-1 {
				reasons = append(reasons, reviewReasonInvalidState)
			}
			if state.BaseCommit != run.BaseCommit {
				reasons = append(reasons, reviewReasonBaseChanged)
			}
			if state.SpecSHA256 != decision.SpecSHA256 {
				reasons = append(reasons, reviewReasonSpecChanged)
			}
			if state.PlanSHA256 != decision.PlanSHA256 {
				reasons = append(reasons, reviewReasonPlanChanged)
			}
		}
	}
	if reason := p.reviewStateInvalidatedReason(run); reason != "" {
		reasons = append(reasons, reason)
	}
	if len(reasons) == 0 {
		decision.Mode = ReviewModeDifference
		decision.Reasons = []string{reviewReasonValidState}
		return decision
	}
	decision.Reasons = orderedReviewReasons(reasons)
	return decision
}

func uniqueSorted(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := append([]string(nil), values...)
	sort.Strings(out)
	out = slices.Compact(out)
	return out
}

// saveReviewState persiste o estado revisado atomicamente em .aiw-run, espelha
// para o diretório da run e remove o marcador de invalidação por refine.
func (p *Pipeline) saveReviewState(run *RunState, state reviewState) error {
	state.Version = reviewStateVersion
	state.ReviewedFiles = uniqueSorted(state.ReviewedFiles)
	data, err := jsonfile.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	path := reviewStateWorkPath(run)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(path, data, 0o644); err != nil {
		return err
	}
	p.mirror(run)
	for _, markerPath := range []string{
		reviewStateInvalidatedWorkPath(run),
		reviewStateInvalidatedMirrorPath(run, p.runDir(run)),
	} {
		if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// persistReviewState grava o estado ao final bem-sucedido de runReview; falha
// de persistência vira warning e nunca desfaz uma revisão concluída.
func (p *Pipeline) persistReviewState(run *RunState, state reviewState) {
	if err := p.saveReviewState(run, state); err != nil && p.Log != nil {
		p.Log.Warn("falha ao persistir estado de revisão", "error", err)
	}
}

func (p *Pipeline) previousReviewPath(run *RunState, round int) string {
	if round <= 0 {
		return ""
	}
	name := fmt.Sprintf("review-round-%d.md", round-1)
	workPath := p.workArtifact(run, name)
	if _, err := os.Stat(workPath); err == nil {
		return workPath
	}
	if runDir := p.reviewRunDir(run); runDir != "" {
		parkedPath := parkedArtifactPath(runDir, name)
		if _, err := os.Stat(parkedPath); err == nil {
			return parkedPath
		}
		mirrorPath := filepath.Join(runDir, name)
		if _, err := os.Stat(mirrorPath); err == nil {
			return mirrorPath
		}
	}
	return ""
}

func reviewBlockerPath(item string) (string, bool) {
	text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(item), "BLOCKING:"))
	text = strings.TrimSpace(text)
	location, ok := parseReviewBlockerLocation(text)
	if !ok {
		return "", false
	}
	return location.Path, true
}

// classifyPreviousBlockers separa bloqueios anteriores cobertos por arquivos da
// diferença dos que precisam de verificação dedicada (fora da diferença ou sem
// localização reconhecível).
func classifyPreviousBlockers(blockers []string, deltaPaths map[string]bool) (covered, pending []string) {
	for _, item := range blockers {
		path, ok := reviewBlockerPath(item)
		if ok && deltaPaths[path] {
			covered = append(covered, item)
			continue
		}
		pending = append(pending, item)
	}
	return covered, pending
}

func reviewSupportFiles(blockers []string, reviewedFiles []string, deltaPaths map[string]bool) []string {
	seen := map[string]bool{}
	var files []string
	add := func(path string) {
		if path == "" || deltaPaths[path] || seen[path] {
			return
		}
		seen[path] = true
		files = append(files, path)
	}
	for _, item := range blockers {
		if path, ok := reviewBlockerPath(item); ok {
			add(path)
		}
	}
	for _, path := range reviewedFiles {
		add(path)
	}
	sort.Strings(files)
	return files
}

func diffFilePaths(files []diffFile) []string {
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	return uniqueSorted(paths)
}

func diffPathSet(files []diffFile) map[string]bool {
	set := make(map[string]bool, len(files))
	for _, f := range files {
		set[f.Path] = true
	}
	return set
}
