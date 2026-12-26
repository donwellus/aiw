package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/worktree"
	"github.com/donwellus/aiw/prompts"
)

const (
	EvidenceMaxBytes           = 64 * 1024
	reviewEvidencePerItemLimit = 16 * 1024
	reviewEvidenceTotalLimit   = 32 * 1024
	reviewEvidenceHashVersion  = "aiw-review-evidence-v1\x00"
	reviewDiffHashVersion      = "aiw-review-diff-v1\x00"
)

func ReviewDiffHash(diff string) string {
	sum := sha256.Sum256([]byte(reviewDiffHashVersion + diff))
	return hex.EncodeToString(sum[:])
}

// ReviewDiffHashForRun calcula o hash estável do diff atual do worktree usando
// o mesmo algoritmo/hash da revisão, sem escrever artefatos.
func ReviewDiffHashForRun(run *RunState) (string, error) {
	if run == nil {
		return "", fmt.Errorf("run ausente para calcular hash do diff")
	}
	wt := &worktree.Worktree{
		Repo:       run.Repo,
		Path:       run.Worktree,
		Branch:     run.Branch,
		BaseCommit: run.BaseCommit,
		Remote:     remoteEfetivo(run),
	}
	diff, err := wt.Diff(context.Background())
	if err != nil {
		return "", err
	}
	return ReviewDiffHash(diff), nil
}

func pendingBlockersByID(run *RunState) map[string]ReviewPendingBlocker {
	out := map[string]ReviewPendingBlocker{}
	pending := normalizedReviewPending(run)
	if pending == nil {
		return out
	}
	for _, blocker := range pending.Blockers {
		out[blocker.ID] = blocker
	}
	return out
}

// pendingEvidenceCandidates devolve as evidências ainda não aplicadas ligadas a
// bloqueios com status evidence_recorded.
func pendingEvidenceCandidates(run *RunState) []ReviewEvidenceRecord {
	pending := normalizedReviewPending(run)
	if pending == nil || len(pending.Evidence) == 0 {
		return nil
	}
	blockers := map[string]ReviewPendingBlocker{}
	for _, blocker := range pending.Blockers {
		blockers[blocker.ID] = blocker
	}
	var out []ReviewEvidenceRecord
	for _, record := range pending.Evidence {
		if record.Applied {
			continue
		}
		applicable := false
		for _, blockerID := range record.BlockerIDs {
			blocker, ok := blockers[blockerID]
			if ok && blocker.Status == ReviewBlockerStatusEvidenceRecorded {
				applicable = true
				break
			}
		}
		if applicable {
			out = append(out, cloneReviewEvidenceRecord(record))
		}
	}
	return out
}

func reviewEvidenceForPart(records []ReviewEvidenceRecord, blockersByID map[string]ReviewPendingBlocker, part, totalParts int) []ReviewEvidenceRecord {
	if len(records) == 0 {
		return nil
	}
	var out []ReviewEvidenceRecord
	for _, record := range records {
		applicable := false
		for _, blockerID := range record.BlockerIDs {
			blocker, ok := blockersByID[blockerID]
			if !ok {
				continue
			}
			if len(blocker.Parts) == 0 {
				applicable = true
				break
			}
			for _, persistedPart := range blocker.Parts {
				if persistedPart == part || persistedPart < 1 || persistedPart > totalParts {
					applicable = true
					break
				}
			}
			if applicable {
				break
			}
		}
		if applicable {
			out = append(out, record)
		}
	}
	return out
}

// reviewEvidenceDigest calcula a chave canônica das evidências aplicáveis a uma
// parte (ou passada). Digest vazio significa "sem evidência aplicável".
func reviewEvidenceDigest(records []ReviewEvidenceRecord, currentDiffHash string) string {
	if len(records) == 0 {
		return ""
	}
	sorted := append([]ReviewEvidenceRecord(nil), records...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].ID != sorted[j].ID {
			return sorted[i].ID < sorted[j].ID
		}
		return sorted[i].RecordedAt.Before(sorted[j].RecordedAt)
	})
	h := sha256.New()
	h.Write([]byte(reviewEvidenceHashVersion))
	stale := false
	for _, record := range sorted {
		fmt.Fprintf(h, "id:%d:%s", len(record.ID), record.ID)
		blockerIDs := sortedCopy(record.BlockerIDs)
		fmt.Fprintf(h, "blockers:%d", len(blockerIDs))
		for _, blockerID := range blockerIDs {
			fmt.Fprintf(h, ":%d:%s", len(blockerID), blockerID)
		}
		contentHash := sha256.Sum256([]byte(record.Content))
		fmt.Fprintf(h, "content:%s", hex.EncodeToString(contentHash[:]))
		fmt.Fprintf(h, "recorded:%s", record.RecordedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"))
		fmt.Fprintf(h, "diff:%d:%s", len(record.DiffHash), record.DiffHash)
		if record.DiffHash != currentDiffHash {
			stale = true
		}
	}
	if stale {
		fmt.Fprintf(h, "stale=1;current=%d:%s", len(currentDiffHash), currentDiffHash)
	} else {
		h.Write([]byte("stale=0"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

type reviewEvidenceBlockTotals struct {
	ShownBytes   int
	TotalBytes   int
	Truncated    bool
	OmittedBytes int
}

func evidenceBlockerLabels(record ReviewEvidenceRecord, blockersByID map[string]ReviewPendingBlocker) (string, string) {
	ids := append([]string(nil), record.BlockerIDs...)
	if len(ids) == 0 {
		return "", ""
	}
	texts := make([]string, 0, len(ids))
	for _, id := range ids {
		if blocker, ok := blockersByID[id]; ok && strings.TrimSpace(blocker.Text) != "" {
			texts = append(texts, blocker.Text)
		}
	}
	return strings.Join(ids, ", "), strings.Join(texts, "; ")
}

// buildReviewEvidenceItems aplica os limites por evidência (16 KiB) e total do
// bloco (32 KiB), marcando explicitamente truncamento/bytes omitidos.
func buildReviewEvidenceItems(records []ReviewEvidenceRecord, blockersByID map[string]ReviewPendingBlocker, currentDiffHash string) ([]prompts.EvidenceItem, reviewEvidenceBlockTotals) {
	totals := reviewEvidenceBlockTotals{}
	if len(records) == 0 {
		return nil, totals
	}
	sorted := append([]ReviewEvidenceRecord(nil), records...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].RecordedAt.Equal(sorted[j].RecordedAt) {
			return sorted[i].RecordedAt.Before(sorted[j].RecordedAt)
		}
		return sorted[i].ID < sorted[j].ID
	})
	for _, record := range sorted {
		totals.TotalBytes += len(record.Content)
	}
	items := make([]prompts.EvidenceItem, 0, len(sorted))
	remaining := reviewEvidenceTotalLimit
	for _, record := range sorted {
		blockerID, blockerText := evidenceBlockerLabels(record, blockersByID)
		content := record.Content
		total := len(content)
		shown := total
		truncated := false
		if len(content) > reviewEvidencePerItemLimit {
			content = content[:reviewEvidencePerItemLimit]
			shown = reviewEvidencePerItemLimit
			truncated = true
		}
		if len(content) > remaining {
			if remaining < 0 {
				remaining = 0
			}
			content = content[:remaining]
			shown = remaining
			truncated = true
		}
		remaining -= shown
		totals.ShownBytes += shown
		if truncated || shown < total {
			totals.Truncated = true
		}
		item := prompts.EvidenceItem{
			EvidenceID:      record.ID,
			BlockerID:       blockerID,
			BlockerText:     blockerText,
			Author:          record.Author,
			RecordedAt:      record.RecordedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
			DiffHash:        record.DiffHash,
			CurrentDiffHash: currentDiffHash,
			SourcePath:      record.SourcePath,
			Content:         content,
			ShownBytes:      shown,
			TotalBytes:      total,
			Truncated:       truncated,
			Stale:           record.DiffHash != currentDiffHash,
			OmittedBytes:    total - shown,
		}
		items = append(items, item)
	}
	totals.OmittedBytes = totals.TotalBytes - totals.ShownBytes
	if totals.OmittedBytes < 0 {
		totals.OmittedBytes = 0
	}
	if totals.OmittedBytes > 0 {
		totals.Truncated = true
	}
	return items, totals
}

// applyReviewEvidenceToData preenche o bloco de evidências do prompt e devolve
// os IDs efetivamente incluídos.
func applyReviewEvidenceToData(data *prompts.Data, records []ReviewEvidenceRecord, blockersByID map[string]ReviewPendingBlocker, currentDiffHash string) []string {
	if data == nil || len(records) == 0 {
		return nil
	}
	items, totals := buildReviewEvidenceItems(records, blockersByID, currentDiffHash)
	data.ReviewEvidence = items
	data.ReviewEvidenceShownBytes = totals.ShownBytes
	data.ReviewEvidenceTotalBytes = totals.TotalBytes
	data.ReviewEvidenceTruncated = totals.Truncated
	data.ReviewEvidenceOmittedBytes = totals.OmittedBytes
	ids := make([]string, 0, len(records))
	seen := map[string]bool{}
	for _, record := range records {
		if record.ID == "" || seen[record.ID] {
			continue
		}
		seen[record.ID] = true
		ids = append(ids, record.ID)
	}
	return ids
}

func reviewEvidenceIDs(records []ReviewEvidenceRecord) []string {
	var ids []string
	seen := map[string]bool{}
	for _, record := range records {
		if record.ID == "" || seen[record.ID] {
			continue
		}
		seen[record.ID] = true
		ids = append(ids, record.ID)
	}
	return ids
}

func reviewEvidenceBlockerIDs(records []ReviewEvidenceRecord, blockersByID map[string]ReviewPendingBlocker) []string {
	var ids []string
	seen := map[string]bool{}
	for _, record := range records {
		for _, blockerID := range record.BlockerIDs {
			blocker, ok := blockersByID[blockerID]
			if !ok || blocker.Status != ReviewBlockerStatusEvidenceRecorded {
				continue
			}
			if seen[blockerID] {
				continue
			}
			seen[blockerID] = true
			ids = append(ids, blockerID)
		}
	}
	return ids
}

func reviewEvidenceAffectedParts(records []ReviewEvidenceRecord, blockersByID map[string]ReviewPendingBlocker) []int {
	if len(records) == 0 {
		return []int{}
	}
	var parts []int
	all := false
	for _, record := range records {
		for _, blockerID := range record.BlockerIDs {
			blocker, ok := blockersByID[blockerID]
			if !ok || blocker.Status != ReviewBlockerStatusEvidenceRecorded {
				continue
			}
			if len(blocker.Parts) == 0 {
				all = true
				continue
			}
			parts = append(parts, blocker.Parts...)
		}
	}
	if all {
		return []int{}
	}
	if parts == nil {
		return []int{}
	}
	return sortedUniqueInts(parts)
}

func reviewEvidenceStaleIDs(records []ReviewEvidenceRecord, currentDiffHash string) []string {
	var ids []string
	for _, record := range records {
		if record.DiffHash != currentDiffHash {
			ids = append(ids, record.ID)
		}
	}
	return ids
}
