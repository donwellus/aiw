package pipeline

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	ReviewBlockerStatusPending              = "pending"
	ReviewBlockerStatusEvidenceRecorded     = "evidence_recorded"
	ReviewBlockerStatusEvidenceInsufficient = "evidence_insufficient"
)

type ReviewPendingState struct {
	Blockers  []ReviewPendingBlocker `json:"blockers,omitempty"`
	Evidence  []ReviewEvidenceRecord `json:"evidence,omitempty"`
	UpdatedAt time.Time              `json:"updated_at,omitempty"`
}

type ReviewPendingBlocker struct {
	ID               string `json:"id"`
	Text             string `json:"text"`
	Missing          string `json:"missing,omitempty"`
	SuggestedCommand string `json:"suggested_command,omitempty"`
	Parts            []int  `json:"parts,omitempty"`
	FromRound        int    `json:"from_round,omitempty"`
	Status           string `json:"status"`
}

type ReviewEvidenceRecord struct {
	ID         string    `json:"id"`
	BlockerIDs []string  `json:"blocker_ids"`
	Author     string    `json:"author"`
	RecordedAt time.Time `json:"recorded_at"`
	DiffHash   string    `json:"diff_hash"`
	Content    string    `json:"content"`
	SourcePath string    `json:"source_path,omitempty"`
	Bytes      int       `json:"bytes"`
	Applied    bool      `json:"applied,omitempty"`
}

type blockerRef struct {
	Index int
	Text  string
}

// normalizeBlockerText gera a chave de comparação estável de um bloqueio:
// remove bullet/prefixo BLOCKING:, colapsa espaços e ignora caixa.
func normalizeBlockerText(text string) string {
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

func cloneReviewPendingBlocker(blocker ReviewPendingBlocker) ReviewPendingBlocker {
	out := blocker
	out.Parts = append([]int(nil), blocker.Parts...)
	return out
}

func cloneReviewEvidenceRecord(record ReviewEvidenceRecord) ReviewEvidenceRecord {
	out := record
	out.BlockerIDs = append([]string(nil), record.BlockerIDs...)
	return out
}

func cloneReviewPending(state *ReviewPendingState) *ReviewPendingState {
	if state == nil {
		return nil
	}
	out := &ReviewPendingState{UpdatedAt: state.UpdatedAt}
	for _, blocker := range state.Blockers {
		cloned := cloneReviewPendingBlocker(blocker)
		if cloned.Status == "" {
			cloned.Status = ReviewBlockerStatusPending
		}
		out.Blockers = append(out.Blockers, cloned)
	}
	for _, record := range state.Evidence {
		out.Evidence = append(out.Evidence, cloneReviewEvidenceRecord(record))
	}
	if len(out.Blockers) == 0 {
		out.Blockers = nil
	}
	if len(out.Evidence) == 0 {
		out.Evidence = nil
	}
	return out
}

// normalizedReviewPending devolve uma cópia defensiva com defaults seguros para
// runs legadas (status vazio vira pending).
func normalizedReviewPending(run *RunState) *ReviewPendingState {
	if run == nil {
		return nil
	}
	return cloneReviewPending(run.ReviewPending)
}

func hasReviewPendingBlockers(run *RunState) bool {
	pending := normalizedReviewPending(run)
	return pending != nil && len(pending.Blockers) > 0
}

func hasRecordedEvidence(run *RunState) bool {
	pending := normalizedReviewPending(run)
	if pending == nil {
		return false
	}
	for _, blocker := range pending.Blockers {
		if blocker.Status == ReviewBlockerStatusEvidenceRecorded {
			return true
		}
	}
	return false
}

func reviewBlockerStatusLabel(status string) string {
	switch status {
	case ReviewBlockerStatusEvidenceRecorded:
		return "evidência registrada"
	case ReviewBlockerStatusEvidenceInsufficient:
		return "evidência insuficiente"
	default:
		return "pendente"
	}
}

func evidenceNeededBlockers(pending *ReviewPendingState) []ReviewPendingBlocker {
	if pending == nil {
		return nil
	}
	var out []ReviewPendingBlocker
	for _, blocker := range pending.Blockers {
		if blocker.Status == ReviewBlockerStatusEvidenceRecorded {
			continue
		}
		out = append(out, blocker)
	}
	return out
}

// ReviewPendingSummary descreve de forma determinística o que falta para cada
// pendência humana, o comando sugerido e como registrar evidência. É usado em
// mensagens de pausa, situation e review-blockers.md.
func ReviewPendingSummary(run *RunState) string {
	pending := normalizedReviewPending(run)
	if pending == nil || len(pending.Blockers) == 0 {
		return ""
	}
	runID := ""
	if run != nil {
		runID = run.ID
	}
	var b strings.Builder
	fmt.Fprintf(&b, "pendência humana na revisão da run %s:", runID)
	for _, blocker := range pending.Blockers {
		fmt.Fprintf(&b, "\n- %s [%s] %s", blocker.ID, reviewBlockerStatusLabel(blocker.Status), blocker.Text)
		if strings.TrimSpace(blocker.Missing) != "" {
			fmt.Fprintf(&b, "\n  falta: %s", strings.TrimSpace(blocker.Missing))
		}
		if strings.TrimSpace(blocker.SuggestedCommand) != "" {
			fmt.Fprintf(&b, "\n  comando sugerido: %s", strings.TrimSpace(blocker.SuggestedCommand))
		}
		if len(blocker.Parts) > 0 {
			parts := append([]int(nil), blocker.Parts...)
			sort.Ints(parts)
			partsText := make([]string, 0, len(parts))
			for _, part := range parts {
				partsText = append(partsText, fmt.Sprintf("%d", part))
			}
			fmt.Fprintf(&b, "\n  partes: %s", strings.Join(partsText, ", "))
		}
		fmt.Fprintf(&b, "\n  registre a evidência com: aiw evidence %s --blocker %s --text \"<resposta ou dado que falta>\"", runID, blocker.ID)
	}
	if len(pending.Evidence) > 0 {
		b.WriteString("\nevidências registradas:")
		for _, record := range pending.Evidence {
			status := "não aplicada"
			if record.Applied {
				status = "aplicada"
			}
			fmt.Fprintf(&b, "\n- %s [%s] autor=%s registrada_em=%s bytes=%d diff_hash=%s",
				record.ID, status, record.Author, record.RecordedAt.UTC().Format(time.RFC3339Nano), record.Bytes, record.DiffHash)
		}
	}
	return b.String()
}

// formatCorrectionFeedback numera os bloqueios corríveis fornecidos ao corretor.
func formatCorrectionFeedback(blocking []string) string {
	lines := make([]string, 0, len(blocking))
	for i, item := range blocking {
		lines = append(lines, fmt.Sprintf("- [B%d] %s", i+1, item))
	}
	return strings.Join(lines, "\n")
}

func blockerLocationOf(text string) (reviewBlockerLocation, bool) {
	value := strings.TrimSpace(text)
	for {
		switch {
		case strings.HasPrefix(value, "- "):
			value = strings.TrimSpace(strings.TrimPrefix(value, "- "))
		case strings.HasPrefix(value, "* "):
			value = strings.TrimSpace(strings.TrimPrefix(value, "* "))
		default:
			goto done
		}
	}
done:
	if len(value) >= len("BLOCKING:") && strings.EqualFold(value[:len("BLOCKING:")], "BLOCKING:") {
		value = strings.TrimSpace(value[len("BLOCKING:"):])
	}
	return parseReviewBlockerLocation(value)
}

func locationsOverlap(a, b reviewBlockerLocation) bool {
	return a.Path == b.Path && a.Start <= b.End && b.Start <= a.End
}

func findPersistedBlocker(prev *ReviewPendingState, text string) *ReviewPendingBlocker {
	if prev == nil || len(prev.Blockers) == 0 {
		return nil
	}
	normalized := normalizeBlockerText(text)
	if normalized != "" {
		var matches []*ReviewPendingBlocker
		for i := range prev.Blockers {
			if normalizeBlockerText(prev.Blockers[i].Text) == normalized {
				matches = append(matches, &prev.Blockers[i])
			}
		}
		if len(matches) == 1 {
			return matches[0]
		}
		if len(matches) > 1 {
			return nil
		}
	}
	location, ok := blockerLocationOf(text)
	if !ok {
		return nil
	}
	var matches []*ReviewPendingBlocker
	for i := range prev.Blockers {
		other, ok := blockerLocationOf(prev.Blockers[i].Text)
		if ok && locationsOverlap(location, other) {
			matches = append(matches, &prev.Blockers[i])
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return nil
}

func nextFreeBlockerID(used map[string]bool) string {
	for n := 1; ; n++ {
		id := fmt.Sprintf("b%d", n)
		if !used[id] {
			used[id] = true
			return id
		}
	}
}

func blockerHasAppliedEvidence(prev *ReviewPendingState, blockerID string, appliedEvidenceIDs []string) bool {
	if prev == nil || blockerID == "" || len(appliedEvidenceIDs) == 0 {
		return false
	}
	applied := make(map[string]bool, len(appliedEvidenceIDs))
	for _, id := range appliedEvidenceIDs {
		applied[id] = true
	}
	for _, record := range prev.Evidence {
		if !applied[record.ID] {
			continue
		}
		for _, id := range record.BlockerIDs {
			if id == blockerID {
				return true
			}
		}
	}
	return false
}

func pendingBlockerTexts(run *RunState) []string {
	pending := normalizedReviewPending(run)
	if pending == nil {
		return nil
	}
	out := make([]string, 0, len(pending.Blockers))
	for _, blocker := range pending.Blockers {
		out = append(out, blocker.Text)
	}
	return out
}

func sortedUniqueInts(values []int) []int {
	if len(values) == 0 {
		return nil
	}
	out := append([]int(nil), values...)
	sort.Ints(out)
	unique := out[:0]
	for _, value := range out {
		if len(unique) == 0 || unique[len(unique)-1] != value {
			unique = append(unique, value)
		}
	}
	return unique
}

func reviewPendingBlockersChanged(prev, next []ReviewPendingBlocker) bool {
	if len(prev) != len(next) {
		return true
	}
	for i := range prev {
		a, b := prev[i], next[i]
		if a.ID != b.ID || a.Text != b.Text || a.Missing != b.Missing ||
			a.SuggestedCommand != b.SuggestedCommand || a.Status != b.Status ||
			a.FromRound != b.FromRound || len(a.Parts) != len(b.Parts) {
			return true
		}
		for j := range a.Parts {
			if a.Parts[j] != b.Parts[j] {
				return true
			}
		}
	}
	return false
}

// updateReviewPending reconstrói a pendência humana a partir da revisão atual
// (fonte de verdade), classifica cada bloqueio em humano ou corrigível, marca
// evidências aplicadas e preserva IDs estáveis.
func updateReviewPending(
	run *RunState,
	prev *ReviewPendingState,
	blocking []string,
	partsByBlocker map[string][]int,
	outcomes []*CorrectionOutcome,
	round int,
	appliedEvidenceIDs []string,
) (next *ReviewPendingState, human []blockerRef, fixable []blockerRef, changed bool) {
	if prev == nil && len(blocking) == 0 {
		return nil, nil, nil, false
	}
	evidence := make([]ReviewEvidenceRecord, 0)
	if prev != nil {
		for _, record := range prev.Evidence {
			evidence = append(evidence, cloneReviewEvidenceRecord(record))
		}
	}
	appliedSet := make(map[string]bool, len(appliedEvidenceIDs))
	for _, id := range appliedEvidenceIDs {
		appliedSet[id] = true
	}
	for i := range evidence {
		if appliedSet[evidence[i].ID] {
			evidence[i].Applied = true
		}
	}

	usedIDs := map[string]bool{}
	if prev != nil {
		for _, blocker := range prev.Blockers {
			if blocker.ID != "" {
				usedIDs[blocker.ID] = true
			}
		}
	}
	for _, record := range evidence {
		for _, id := range record.BlockerIDs {
			if id != "" {
				usedIDs[id] = true
			}
		}
	}

	var nextBlockers []ReviewPendingBlocker
	for i, text := range blocking {
		var matched *ReviewPendingBlocker
		if prev != nil {
			matched = findPersistedBlocker(prev, text)
		}
		var outcome *CorrectionOutcome
		if i < len(outcomes) {
			outcome = outcomes[i]
		}
		newClarification := outcome != nil && outcome.Kind == OutcomeNeedsClarification
		isHuman := newClarification || matched != nil
		if !isHuman {
			fixable = append(fixable, blockerRef{Index: i, Text: text})
			continue
		}
		blocker := ReviewPendingBlocker{
			Text:   text,
			Parts:  sortedUniqueInts(partsByBlocker[text]),
			Status: ReviewBlockerStatusPending,
		}
		if matched != nil {
			blocker.ID = matched.ID
			blocker.Missing = matched.Missing
			blocker.SuggestedCommand = matched.SuggestedCommand
			blocker.FromRound = matched.FromRound
			blocker.Status = matched.Status
			if blocker.Status == "" {
				blocker.Status = ReviewBlockerStatusPending
			}
		} else {
			blocker.ID = nextFreeBlockerID(usedIDs)
			blocker.FromRound = round
		}
		if newClarification {
			blocker.Missing = strings.TrimSpace(outcome.Response)
			blocker.SuggestedCommand = strings.TrimSpace(outcome.SuggestedCommand)
			blocker.Status = ReviewBlockerStatusPending
		}
		if blockerHasAppliedEvidence(prev, blocker.ID, appliedEvidenceIDs) {
			blocker.Status = ReviewBlockerStatusEvidenceInsufficient
		}
		nextBlockers = append(nextBlockers, blocker)
		human = append(human, blockerRef{Index: i, Text: text})
	}

	var prevBlockers []ReviewPendingBlocker
	if prev != nil {
		prevBlockers = prev.Blockers
	}
	changed = reviewPendingBlockersChanged(prevBlockers, nextBlockers)
	if len(nextBlockers) == 0 && len(evidence) == 0 {
		return nil, human, fixable, changed
	}
	next = &ReviewPendingState{
		Blockers:  nextBlockers,
		Evidence:  evidence,
		UpdatedAt: time.Now().UTC(),
	}
	return next, human, fixable, changed
}
