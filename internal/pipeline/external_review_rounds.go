package pipeline

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/donwellus/aiw/internal/source"
)

// externalMaxFixRounds devolve o teto efetivo de rodadas de correção do review
// externo (e do freio de repetição de NO_ACTION). O default continua 3.
func (p *Pipeline) externalMaxFixRounds() int {
	return ExternalMaxFixRoundsForConfig(p.Cfg)
}

var externalReviewArtifactRe = regexp.MustCompile(`^external-review(?:-feedback)?-round-([0-9]+)\.md$`)

// externalMaxAnalysisSuffix encontra o maior sufixo N dos artefatos
// external-review-round-N.md e external-review-feedback-round-N.md no worktree
// (.aiw-run) e no diretório da run.
func (p *Pipeline) externalMaxAnalysisSuffix(run *RunState) int {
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
			match := externalReviewArtifactRe.FindStringSubmatch(entry.Name())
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

// externalNextAnalysisSeq devolve o próximo número sequencial de análise. Runs
// antigas sem analysis_seq derivam o número de max(Rounds, maior sufixo de
// artefato) para não sobrescrever artefatos existentes.
func (p *Pipeline) externalNextAnalysisSeq(run *RunState, state *ExternalReviewState) int {
	if state.AnalysisSeq > 0 {
		return state.AnalysisSeq + 1
	}
	base := state.Rounds
	if suffix := p.externalMaxAnalysisSuffix(run); suffix > base {
		base = suffix
	}
	return base + 1
}

type externalPendingEvent struct {
	name string
	meta map[string]any
}

// externalEventBuffer acumula eventos external_review.* de uma análise para só
// gravá-los em events.jsonl quando a análise não for desfeita por pausa.
type externalEventBuffer struct {
	p      *Pipeline
	run    *RunState
	events []externalPendingEvent
}

func newExternalEventBuffer(p *Pipeline, run *RunState) *externalEventBuffer {
	return &externalEventBuffer{p: p, run: run}
}

func (b *externalEventBuffer) emit(name string, meta map[string]any, counted bool) {
	if b == nil {
		return
	}
	copied := make(map[string]any, len(meta)+1)
	for k, v := range meta {
		copied[k] = v
	}
	copied["counted"] = counted
	b.events = append(b.events, externalPendingEvent{name: name, meta: copied})
}

func (b *externalEventBuffer) flush() {
	if b == nil {
		return
	}
	dir := b.p.runDir(b.run)
	for _, event := range b.events {
		appendEvent(dir, event.name, event.meta)
	}
}

// appendExternalEvent grava um evento external_review.* direto no events.jsonl,
// injetando o campo counted. Usado no caminho de limite sem análise.
func appendExternalEvent(dir, name string, meta map[string]any, counted bool) {
	copied := make(map[string]any, len(meta)+1)
	for k, v := range meta {
		copied[k] = v
	}
	copied["counted"] = counted
	appendEvent(dir, name, copied)
}

func externalValidFeedbackID(id string) bool {
	trimmed := strings.TrimSpace(id)
	return trimmed != "" && trimmed != externalAggregateFeedbackID
}

// externalNoProgressCopy cria um mapa novo (copy-on-write) para que o rollback
// por pausa não observe mutações no mapa compartilhado com keepState.
func externalNoProgressCopy(current map[string]int) map[string]int {
	if len(current) == 0 {
		return nil
	}
	copied := make(map[string]int, len(current))
	for id, count := range current {
		if count > 0 {
			copied[id] = count
		}
	}
	if len(copied) == 0 {
		return nil
	}
	return copied
}

// clearExternalNoProgress remove IDs reconhecidos do mapa, sempre trocando o
// mapa (copy-on-write).
func clearExternalNoProgress(state *ExternalReviewState, recognized []source.PullRequestFeedback) {
	if len(state.NoProgress) == 0 || len(recognized) == 0 {
		return
	}
	next := externalNoProgressCopy(state.NoProgress)
	if next == nil {
		state.NoProgress = nil
		return
	}
	for _, item := range recognized {
		delete(next, item.ID)
	}
	if len(next) == 0 {
		next = nil
	}
	state.NoProgress = next
}

// applyExternalNoActionProgress atualiza NoProgress e PendingDecision após uma
// análise NO_ACTION. Itens com ITEM_REPLY reconhecido saem do freio; os demais
// incrementam o contador, e entram em PendingDecision se já aguardavam decisão
// ou se atingiram o teto efetivo de rodadas. priorReasons preserva o motivo
// dos itens que já aguardavam decisão; os que entram pelo teto recebem "limit".
func applyExternalNoActionProgress(state *ExternalReviewState, queue externalQueue, outcomes map[string]externalItemOutcome, maxRounds int, priorReasons map[string]string) {
	next := externalNoProgressCopy(state.NoProgress)
	if next == nil {
		next = map[string]int{}
	}
	for _, item := range queue.Items {
		if !externalValidFeedbackID(item.ID) {
			continue
		}
		if _, ok := outcomes[item.ID]; ok {
			delete(next, item.ID)
			continue
		}
		next[item.ID]++
	}
	if len(next) == 0 {
		next = nil
	}
	state.NoProgress = next

	ids := make([]string, 0, len(queue.Items))
	reasons := make(map[string]string, len(queue.Items))
	seen := make(map[string]bool, len(queue.Items))
	for _, item := range queue.Items {
		if !externalValidFeedbackID(item.ID) || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		if _, ok := outcomes[item.ID]; ok {
			continue
		}
		reason := ""
		if queue.awaiting[item.ID] {
			reason = priorReasons[item.ID]
			if reason != PendingDecisionReasonLimit && reason != PendingDecisionReasonDecision {
				reason = PendingDecisionReasonDecision
			}
		} else if maxRounds > 0 && next[item.ID] >= maxRounds {
			reason = PendingDecisionReasonLimit
		}
		if reason == "" {
			continue
		}
		ids = append(ids, item.ID)
		reasons[item.ID] = reason
	}
	if len(ids) == 0 {
		state.PendingDecision = nil
		state.PendingDecisionReasons = nil
		return
	}
	state.PendingDecision = ids
	state.PendingDecisionReasons = reasons
}
