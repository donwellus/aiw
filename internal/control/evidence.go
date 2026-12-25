package control

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

type EvidenceInput struct {
	RunID    string
	Blockers []string
	Text     string
	FilePath string
	Author   string
}

type EvidenceResult struct {
	RunID         string                        `json:"run_id"`
	Evidence      pipeline.ReviewEvidenceRecord `json:"evidence"`
	ReviewPending *pipeline.ReviewPendingState  `json:"review_pending,omitempty"`
	Message       string                        `json:"message"`
}

func normalizeEvidenceBlockerText(text string) string {
	value := strings.TrimSpace(text)
	for {
		switch {
		case strings.HasPrefix(value, "- "):
			value = strings.TrimSpace(strings.TrimPrefix(value, "- "))
		case strings.HasPrefix(value, "* "):
			value = strings.TrimSpace(strings.TrimPrefix(value, "* "))
		default:
			goto doneBullet
		}
	}
doneBullet:
	if len(value) >= len("BLOCKING:") && strings.EqualFold(value[:len("BLOCKING:")], "BLOCKING:") {
		value = strings.TrimSpace(value[len("BLOCKING:"):])
	}
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func resolveEvidenceBlockers(blockers []pipeline.ReviewPendingBlocker, identifiers []string) ([]int, error) {
	if len(identifiers) == 0 {
		return nil, errors.New("informe pelo menos um --blocker")
	}
	selected := map[int]bool{}
	for _, raw := range identifiers {
		ident := strings.TrimSpace(raw)
		if ident == "" {
			return nil, errors.New("identificador de bloqueio vazio")
		}
		matches := map[int]bool{}
		for i, blocker := range blockers {
			if blocker.ID != "" && strings.EqualFold(blocker.ID, ident) {
				matches[i] = true
			}
		}
		if len(matches) == 0 {
			if index, err := strconv.Atoi(ident); err == nil && index >= 1 && index <= len(blockers) {
				matches[index-1] = true
			}
		}
		if len(matches) == 0 {
			normalized := normalizeEvidenceBlockerText(ident)
			for i, blocker := range blockers {
				if normalized != "" && normalizeEvidenceBlockerText(blocker.Text) == normalized {
					matches[i] = true
				}
			}
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("bloqueio %q não encontrado", ident)
		}
		if len(matches) > 1 {
			return nil, fmt.Errorf("bloqueio %q ambíguo; use o ID estável (ex.: b1) ou o índice", ident)
		}
		for index := range matches {
			selected[index] = true
		}
	}
	ordered := make([]int, 0, len(selected))
	for i := range blockers {
		if selected[i] {
			ordered = append(ordered, i)
		}
	}
	if len(ordered) == 0 {
		return nil, errors.New("nenhum bloqueio selecionado")
	}
	return ordered, nil
}

func nextEvidenceID(records []pipeline.ReviewEvidenceRecord) string {
	used := map[string]bool{}
	maxN := 0
	for _, record := range records {
		used[record.ID] = true
		if strings.HasPrefix(record.ID, "ev-") {
			if n, err := strconv.Atoi(strings.TrimPrefix(record.ID, "ev-")); err == nil && n > maxN {
				maxN = n
			}
		}
	}
	for n := maxN + 1; ; n++ {
		id := fmt.Sprintf("ev-%d", n)
		if !used[id] {
			return id
		}
	}
}

func RecordEvidence(cfg *config.Config, in EvidenceInput) (EvidenceResult, error) {
	runID := strings.TrimSpace(in.RunID)
	if err := ValidateRunID(runID); err != nil {
		return EvidenceResult{}, err
	}
	author := strings.TrimSpace(in.Author)
	if author == "" {
		return EvidenceResult{}, errors.New("author obrigatório")
	}
	if len(in.Blockers) == 0 {
		return EvidenceResult{}, errors.New("blockers não vazio é obrigatório")
	}
	blockerInputs := make([]string, 0, len(in.Blockers))
	for _, blocker := range in.Blockers {
		trimmed := strings.TrimSpace(blocker)
		if trimmed == "" {
			continue
		}
		blockerInputs = append(blockerInputs, trimmed)
	}
	if len(blockerInputs) == 0 {
		return EvidenceResult{}, errors.New("blockers não vazio é obrigatório")
	}

	textProvided := in.Text != ""
	fileProvided := in.FilePath != ""
	if textProvided && fileProvided {
		return EvidenceResult{}, errors.New("use apenas --text ou --file, não ambos")
	}
	if !textProvided && !fileProvided {
		return EvidenceResult{}, errors.New("informe exatamente uma fonte: --text ou --file")
	}
	if textProvided && strings.TrimSpace(in.Text) == "" {
		return EvidenceResult{}, errors.New("conteúdo de evidência vazio")
	}
	if fileProvided && strings.TrimSpace(in.FilePath) == "" {
		return EvidenceResult{}, errors.New("caminho de arquivo vazio")
	}

	run, err := pipeline.LoadRun(cfg, runID)
	if err != nil {
		return EvidenceResult{}, err
	}
	switch run.Status {
	case "succeeded", "failed", "canceled":
		return EvidenceResult{}, fmt.Errorf("run %s já foi encerrada com status %s", run.ID, run.Status)
	}
	if run.Status != "paused" {
		return EvidenceResult{}, fmt.Errorf("run precisa estar pausada para registrar evidência (status atual: %s)", run.Status)
	}
	if run.ReviewPending == nil || len(run.ReviewPending.Blockers) == 0 {
		return EvidenceResult{}, fmt.Errorf("run %s não tem pendência humana em review", run.ID)
	}
	selected, err := resolveEvidenceBlockers(run.ReviewPending.Blockers, blockerInputs)
	if err != nil {
		return EvidenceResult{}, err
	}

	var content string
	source := "text"
	sourcePath := ""
	if fileProvided {
		source = "file"
		info, statErr := os.Stat(in.FilePath)
		if statErr != nil {
			return EvidenceResult{}, fmt.Errorf("arquivo de evidência inacessível: %w", statErr)
		}
		if !info.Mode().IsRegular() {
			return EvidenceResult{}, fmt.Errorf("arquivo de evidência não é regular: %s", in.FilePath)
		}
		data, readErr := os.ReadFile(in.FilePath)
		if readErr != nil {
			return EvidenceResult{}, fmt.Errorf("falha ao ler arquivo de evidência: %w", readErr)
		}
		content = string(data)
		clean := filepath.Clean(in.FilePath)
		if abs, absErr := filepath.Abs(clean); absErr == nil {
			clean = abs
		}
		sourcePath = clean
	} else {
		content = in.Text
	}
	if len(content) == 0 || strings.TrimSpace(content) == "" {
		return EvidenceResult{}, errors.New("conteúdo de evidência vazio")
	}
	if len(content) > pipeline.EvidenceMaxBytes {
		return EvidenceResult{}, fmt.Errorf("conteúdo de evidência excede o limite de %d bytes (%d bytes recebidos)", pipeline.EvidenceMaxBytes, len(content))
	}

	diffHash, err := pipeline.ReviewDiffHashForRun(run)
	if err != nil {
		return EvidenceResult{}, fmt.Errorf("não foi possível calcular o hash do diff do worktree: %w", err)
	}

	now := time.Now().UTC()
	record := pipeline.ReviewEvidenceRecord{
		ID:         nextEvidenceID(run.ReviewPending.Evidence),
		BlockerIDs: make([]string, 0, len(selected)),
		Author:     author,
		RecordedAt: now,
		DiffHash:   diffHash,
		Content:    content,
		SourcePath: sourcePath,
		Bytes:      len(content),
		Applied:    false,
	}
	selectedSet := map[int]bool{}
	for _, index := range selected {
		selectedSet[index] = true
		record.BlockerIDs = append(record.BlockerIDs, run.ReviewPending.Blockers[index].ID)
	}
	for i := range run.ReviewPending.Blockers {
		if selectedSet[i] {
			run.ReviewPending.Blockers[i].Status = pipeline.ReviewBlockerStatusEvidenceRecorded
		}
	}
	run.ReviewPending.Evidence = append(run.ReviewPending.Evidence, record)
	run.ReviewPending.UpdatedAt = now

	if err := pipeline.SaveRun(cfg, run); err != nil {
		return EvidenceResult{}, err
	}
	meta := map[string]any{
		"run_id":      run.ID,
		"evidence_id": record.ID,
		"blocker_ids": append([]string(nil), record.BlockerIDs...),
		"author":      record.Author,
		"diff_hash":   record.DiffHash,
		"bytes":       record.Bytes,
		"source":      source,
	}
	if record.SourcePath != "" {
		meta["source_path"] = record.SourcePath
	}
	pipeline.AppendRunEvent(cfg, run.ID, "review.evidence.recorded", meta)

	message := fmt.Sprintf("evidência %s registrada para %s; continue com: aiw resume %s",
		record.ID, strings.Join(record.BlockerIDs, ", "), run.ID)
	return EvidenceResult{
		RunID:         run.ID,
		Evidence:      record,
		ReviewPending: run.ReviewPending,
		Message:       message,
	}, nil
}
