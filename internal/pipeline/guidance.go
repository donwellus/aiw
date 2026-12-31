package pipeline

import (
	"fmt"
	"strings"
	"time"
)

const (
	GuidanceOriginInformed = "informado"
	GuidanceOriginConfig   = "config"

	GuidanceChannelCLI = "cli"
	GuidanceChannelMCP = "mcp"

	GuidanceEventRecorded = "guidance.recorded"
)

// GuidanceEntry é uma orientação humana append-only persistida em run.json.
// A última entrada do histórico é a orientação vigente; cada entrada congela o
// número resolvido, a origem, o ator/canal/timestamp, o custo-base e as bases e
// saldos independentes de review externo e conflito.
type GuidanceEntry struct {
	Text                   string    `json:"text"`
	Rounds                 int       `json:"rounds"`
	Origin                 string    `json:"origin"`
	Actor                  string    `json:"actor,omitempty"`
	Channel                string    `json:"channel,omitempty"`
	At                     time.Time `json:"at"`
	BaseCostUSD            float64   `json:"base_cost_usd"`
	ExternalReviewBase     int       `json:"external_review_base"`
	ExternalReviewReleased int       `json:"external_review_released"`
	ConflictBase           int       `json:"conflict_base"`
	ConflictReleased       int       `json:"conflict_released"`
}

type GuidanceState struct {
	History []GuidanceEntry `json:"history,omitempty"`
}

type GuidanceMechanismSummary struct {
	Released     int      `json:"released"`
	Used         int      `json:"used"`
	Remaining    int      `json:"remaining"`
	PendingItems []string `json:"pending_items,omitempty"`
}

type GuidanceSummary struct {
	Text                 string                    `json:"text"`
	Rounds               int                       `json:"rounds"`
	Origin               string                    `json:"origin"`
	Actor                string                    `json:"actor,omitempty"`
	Channel              string                    `json:"channel,omitempty"`
	At                   time.Time                 `json:"at"`
	BaseCostUSD          float64                   `json:"base_cost_usd"`
	CostSinceGuidanceUSD float64                   `json:"cost_since_guidance_usd"`
	ExternalReview       *GuidanceMechanismSummary `json:"external_review,omitempty"`
	Conflict             *GuidanceMechanismSummary `json:"conflict,omitempty"`
}

// latestGuidance devolve a entrada vigente (a última do histórico) ou nil.
func latestGuidance(run *RunState) *GuidanceEntry {
	if run == nil || run.Guidance == nil || len(run.Guidance.History) == 0 {
		return nil
	}
	return &run.Guidance.History[len(run.Guidance.History)-1]
}

// currentGuidanceText devolve somente o texto da orientação vigente.
func currentGuidanceText(run *RunState) string {
	if entry := latestGuidance(run); entry != nil {
		return strings.TrimSpace(entry.Text)
	}
	return ""
}

func clampUsed(counter, base int) int {
	if counter-base < 0 {
		return 0
	}
	return counter - base
}

func guidanceRemaining(counter, base, released int) int {
	remaining := released - clampUsed(counter, base)
	if remaining < 0 {
		return 0
	}
	return remaining
}

// externalReviewLimitReached informa se o limite efetivo de correções do review
// externo foi atingido: config antes da primeira orientação; base+saldo depois.
func externalReviewLimitReached(run *RunState, state *ExternalReviewState, configured int) bool {
	if entry := latestGuidance(run); entry != nil {
		return clampUsed(state.Rounds, entry.ExternalReviewBase) >= entry.ExternalReviewReleased
	}
	return state.Rounds >= configured
}

// externalGuidanceHasBalance informa se há orientação vigente com saldo de
// review externo disponível.
func externalGuidanceHasBalance(run *RunState, state *ExternalReviewState) bool {
	entry := latestGuidance(run)
	if entry == nil {
		return false
	}
	return clampUsed(state.Rounds, entry.ExternalReviewBase) < entry.ExternalReviewReleased
}

// externalNoProgressCeiling devolve o teto do freio NoProgress: limite de config
// antes da orientação; saldo liberado depois.
func externalNoProgressCeiling(run *RunState, configured int) int {
	if entry := latestGuidance(run); entry != nil && entry.ExternalReviewReleased > 0 {
		return entry.ExternalReviewReleased
	}
	return configured
}

// conflictLimitReached informa se o limite efetivo de conflito foi atingido.
func conflictLimitReached(run *RunState, state *ConflictState, configured int) bool {
	if entry := latestGuidance(run); entry != nil {
		return clampUsed(state.CumulativeAttempts(), entry.ConflictBase) >= entry.ConflictReleased
	}
	return state.Attempts >= configured
}

// guidanceConflictPendingBlocked informa se o veredito pendente de conflito
// ainda deve bloquear o corretor (mesma evidência de head/base e sem nova
// orientação). Só se aplica quando há orientação vigente.
func guidanceConflictPendingBlocked(run *RunState, state *ConflictState, currentHead, currentBase string) bool {
	if latestGuidance(run) == nil || !state.PendingDecision {
		return false
	}
	return strings.TrimSpace(state.PendingHead) == strings.TrimSpace(currentHead) &&
		strings.TrimSpace(state.PendingBase) == strings.TrimSpace(currentBase)
}

func copyStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return append([]string(nil), values...)
}

// BuildGuidanceSummary calcula o resumo derivado da última orientação, ou nil
// se a run nunca recebeu orientação. Não persiste o resumo no run.json.
func BuildGuidanceSummary(run *RunState) *GuidanceSummary {
	entry := latestGuidance(run)
	if entry == nil {
		return nil
	}
	summary := &GuidanceSummary{
		Text:        entry.Text,
		Rounds:      entry.Rounds,
		Origin:      entry.Origin,
		Actor:       entry.Actor,
		Channel:     entry.Channel,
		At:          entry.At,
		BaseCostUSD: entry.BaseCostUSD,
	}
	if cost := run.Usage.CostUSD - entry.BaseCostUSD; cost > 0 {
		summary.CostSinceGuidanceUSD = cost
	}
	if run.ExternalReview != nil {
		summary.ExternalReview = &GuidanceMechanismSummary{
			Released:     entry.ExternalReviewReleased,
			Used:         clampUsed(run.ExternalReview.Rounds, entry.ExternalReviewBase),
			Remaining:    guidanceRemaining(run.ExternalReview.Rounds, entry.ExternalReviewBase, entry.ExternalReviewReleased),
			PendingItems: copyStrings(run.ExternalReview.PendingDecision),
		}
	}
	if run.Conflict != nil {
		counter := run.Conflict.CumulativeAttempts()
		summary.Conflict = &GuidanceMechanismSummary{
			Released:     entry.ConflictReleased,
			Used:         clampUsed(counter, entry.ConflictBase),
			Remaining:    guidanceRemaining(counter, entry.ConflictBase, entry.ConflictReleased),
			PendingItems: copyStrings(run.Conflict.Files),
		}
	}
	return summary
}

// guidancePauseDetails formata o resumo legível anexado a mensagens/artefatos
// de pausa por limite quando existe orientação vigente.
func guidancePauseDetails(run *RunState) string {
	summary := BuildGuidanceSummary(run)
	if summary == nil {
		return ""
	}
	var builder strings.Builder
	fmt.Fprintf(&builder, "Orientação vigente (%s, %d rodada(s)): %s\n", summary.Origin, summary.Rounds, summary.Text)
	if summary.ExternalReview != nil {
		fmt.Fprintf(&builder, "Review externo: liberadas=%d usadas=%d restantes=%d pendentes=%s\n",
			summary.ExternalReview.Released,
			summary.ExternalReview.Used,
			summary.ExternalReview.Remaining,
			strings.Join(summary.ExternalReview.PendingItems, ", "),
		)
	}
	if summary.Conflict != nil {
		fmt.Fprintf(&builder, "Conflito: liberadas=%d usadas=%d restantes=%d pendentes=%s\n",
			summary.Conflict.Released,
			summary.Conflict.Used,
			summary.Conflict.Remaining,
			strings.Join(summary.Conflict.PendingItems, ", "),
		)
	}
	fmt.Fprintf(&builder, "Custo desde a orientação: US$ %.4f", summary.CostSinceGuidanceUSD)
	return builder.String()
}
