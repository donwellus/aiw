package pipeline

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/donwellus/aiw/internal/config"
)

// Motivos estáveis gravados em ExternalReviewState.PendingDecisionReasons.
const (
	PendingDecisionReasonLimit    = "limit"
	PendingDecisionReasonDecision = "decision"
)

// externalReviewEvidence resume os eventos relevantes do histórico da run
// (events.jsonl) para a inferência legada de motivo de pending_decision.
type externalReviewEvidence struct {
	lastEvent   string // "" | "limit" | "conflict"
	hasConflict bool
	eventsOK    bool
}

// readExternalReviewEvidence lê events.jsonl e devolve o último evento relevante
// entre external_review.limit e external_review.conflict. Arquivo ausente, erro
// de leitura ou linha inválida devolvem evidência inválida (eventsOK=false).
func readExternalReviewEvidence(runDir string) externalReviewEvidence {
	if strings.TrimSpace(runDir) == "" {
		return externalReviewEvidence{}
	}
	file, err := os.Open(filepath.Join(runDir, "events.jsonl"))
	if err != nil {
		return externalReviewEvidence{}
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	evidence := externalReviewEvidence{}
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return externalReviewEvidence{}
		}
		switch strings.TrimSpace(record.Name) {
		case "external_review.limit":
			evidence.lastEvent = "limit"
		case "external_review.conflict":
			evidence.lastEvent = "conflict"
			evidence.hasConflict = true
		}
	}
	if err := scanner.Err(); err != nil {
		return externalReviewEvidence{}
	}
	evidence.eventsOK = true
	return evidence
}

func storedPendingDecisionReason(state *ExternalReviewState, id string) string {
	if state == nil || len(state.PendingDecisionReasons) == 0 {
		return ""
	}
	reason := strings.TrimSpace(state.PendingDecisionReasons[id])
	if reason == PendingDecisionReasonLimit || reason == PendingDecisionReasonDecision {
		return reason
	}
	return ""
}

// inferExternalPendingReason resolve o motivo efetivo de um ID sem motivo
// armazenado válido, de forma conservadora e determinística.
func inferExternalPendingReason(run *RunState, id string, evidence externalReviewEvidence, maxFixRounds int) string {
	if run == nil {
		return PendingDecisionReasonDecision
	}
	state := run.ExternalReview
	lastDecision := ""
	if state != nil {
		lastDecision = strings.ToUpper(strings.TrimSpace(state.LastDecision))
	}
	if lastDecision == "CONFLICT" || lastDecision == "NEEDS_CLARIFICATION" {
		return PendingDecisionReasonDecision
	}
	if evidence.eventsOK {
		switch evidence.lastEvent {
		case "conflict":
			return PendingDecisionReasonDecision
		case "limit":
			return PendingDecisionReasonLimit
		}
	}
	if delivery := run.Delivery; delivery != nil &&
		delivery.Status == DeliveryStatusNeedsDecision &&
		delivery.DecisionBlocker == DecisionBlockerExternal {
		reason := strings.TrimSpace(delivery.Reason)
		if reason == "limite de rodadas do review externo" ||
			strings.HasPrefix(reason, "limite de rodadas do review externo") {
			return PendingDecisionReasonLimit
		}
		if strings.HasPrefix(reason, "review externo retornou ") {
			return PendingDecisionReasonDecision
		}
	}
	// Freio NoProgress: só é inferido quando o último veredito foi NO_ACTION,
	// o item está no teto efetivo, o histórico de eventos foi lido com sucesso
	// (eventsOK) e não há conflito conhecido no histórico. Sem evidência
	// verificável, mantém fail-closed em decision.
	if state != nil && lastDecision == "NO_ACTION" && evidence.eventsOK && !evidence.hasConflict {
		ceiling := externalNoProgressCeiling(run, maxFixRounds)
		if ceiling > 0 && state.NoProgress[id] >= ceiling {
			return PendingDecisionReasonLimit
		}
	}
	return PendingDecisionReasonDecision
}

// pendingDecisionEffectiveReasons resolve o motivo efetivo de cada ID em
// PendingDecision, preservando a ordem e usando o motivo armazenado válido ou a
// inferência legada. Não muta a run.
func pendingDecisionEffectiveReasons(run *RunState, runDir string, maxFixRounds int) map[string]string {
	if run == nil || run.ExternalReview == nil || len(run.ExternalReview.PendingDecision) == 0 {
		return nil
	}
	evidence := readExternalReviewEvidence(runDir)
	reasons := make(map[string]string, len(run.ExternalReview.PendingDecision))
	for _, id := range run.ExternalReview.PendingDecision {
		if strings.TrimSpace(id) == "" {
			continue
		}
		if _, exists := reasons[id]; exists {
			continue
		}
		if reason := storedPendingDecisionReason(run.ExternalReview, id); reason != "" {
			reasons[id] = reason
			continue
		}
		reasons[id] = inferExternalPendingReason(run, id, evidence, maxFixRounds)
	}
	if len(reasons) == 0 {
		return nil
	}
	return reasons
}

// pendingDecisionReasonsForIDs resolve o motivo efetivo também de IDs que não
// estão em PendingDecision (ex.: réplica nova de thread em queue.awaiting).
func pendingDecisionReasonsForIDs(run *RunState, ids []string, runDir string, maxFixRounds int) map[string]string {
	if run == nil || len(ids) == 0 {
		return nil
	}
	evidence := readExternalReviewEvidence(runDir)
	reasons := make(map[string]string, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			continue
		}
		if _, exists := reasons[id]; exists {
			continue
		}
		if reason := storedPendingDecisionReason(run.ExternalReview, id); reason != "" {
			reasons[id] = reason
			continue
		}
		reasons[id] = inferExternalPendingReason(run, id, evidence, maxFixRounds)
	}
	if len(reasons) == 0 {
		return nil
	}
	return reasons
}

func (p *Pipeline) pendingDecisionEffectiveReasons(run *RunState) map[string]string {
	return pendingDecisionEffectiveReasons(run, p.runDir(run), p.externalMaxFixRounds())
}

func (p *Pipeline) pendingDecisionReasonsForIDs(run *RunState, ids []string) map[string]string {
	return pendingDecisionReasonsForIDs(run, ids, p.runDir(run), p.externalMaxFixRounds())
}

// externalPendingDecisionIDs separa os IDs de PendingDecision por motivo
// efetivo, na ordem da lista persistida.
func (p *Pipeline) externalPendingDecisionIDs(run *RunState) (decisionIDs, limitIDs []string) {
	if run == nil || run.ExternalReview == nil || len(run.ExternalReview.PendingDecision) == 0 {
		return nil, nil
	}
	reasons := p.pendingDecisionEffectiveReasons(run)
	if len(reasons) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(run.ExternalReview.PendingDecision))
	for _, id := range run.ExternalReview.PendingDecision {
		if strings.TrimSpace(id) == "" || seen[id] {
			continue
		}
		seen[id] = true
		if reasons[id] == PendingDecisionReasonLimit {
			limitIDs = append(limitIDs, id)
		} else {
			decisionIDs = append(decisionIDs, id)
		}
	}
	return decisionIDs, limitIDs
}

// externalPendingGuidanceRelease informa se a orientação vigente com
// PendingRetry e saldo libera uma nova passagem no limite.
func (p *Pipeline) externalPendingGuidanceRelease(run *RunState) bool {
	if run == nil || run.ExternalReview == nil {
		return false
	}
	state := run.ExternalReview
	return state.PendingRetry &&
		externalGuidanceHasBalance(run, state) &&
		!externalReviewLimitReached(run, state, p.externalMaxFixRounds())
}

// externalPendingBlocksDelivery aplica a regra única: itens de decisão sempre
// bloqueiam; itens de limite só bloqueiam sem orientação liberada.
func (p *Pipeline) externalPendingBlocksDelivery(run *RunState) bool {
	decisionIDs, limitIDs := p.externalPendingDecisionIDs(run)
	if len(decisionIDs) > 0 {
		return true
	}
	if len(limitIDs) == 0 {
		return false
	}
	return !p.externalPendingGuidanceRelease(run)
}

// ExternalMaxFixRoundsForConfig devolve o teto efetivo de rodadas de correção
// do review externo (default 3), compartilhado com o control plane.
func ExternalMaxFixRoundsForConfig(cfg *config.Config) int {
	if cfg == nil || cfg.Delivery.MaxFixRounds <= 0 {
		return 3
	}
	return cfg.Delivery.MaxFixRounds
}

// NormalizeExternalPendingDecisionReasons grava em run os motivos efetivos dos
// IDs atualmente em PendingDecision (preserva motivos válidos, infere ausentes
// e remove órfãos). Deve ser chamado pelo Guide antes de zerar
// NoProgress/PendingRetry e de anexar nova orientação ao histórico. Não altera
// PendingDecision. Retorna decisionIDs/limitIDs na ordem atual.
func NormalizeExternalPendingDecisionReasons(run *RunState, runDir string, maxFixRounds int) (decisionIDs, limitIDs []string) {
	if run == nil || run.ExternalReview == nil {
		return nil, nil
	}
	effective := pendingDecisionEffectiveReasons(run, runDir, maxFixRounds)
	if len(effective) == 0 {
		run.ExternalReview.PendingDecisionReasons = nil
		return nil, nil
	}
	normalized := make(map[string]string, len(effective))
	seen := make(map[string]bool, len(run.ExternalReview.PendingDecision))
	for _, id := range run.ExternalReview.PendingDecision {
		if strings.TrimSpace(id) == "" || seen[id] {
			continue
		}
		seen[id] = true
		reason := effective[id]
		if reason != PendingDecisionReasonLimit {
			reason = PendingDecisionReasonDecision
		}
		normalized[id] = reason
		if reason == PendingDecisionReasonLimit {
			limitIDs = append(limitIDs, id)
		} else {
			decisionIDs = append(decisionIDs, id)
		}
	}
	if len(normalized) == 0 {
		run.ExternalReview.PendingDecisionReasons = nil
	} else {
		run.ExternalReview.PendingDecisionReasons = normalized
	}
	return decisionIDs, limitIDs
}
