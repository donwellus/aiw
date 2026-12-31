package control

import (
	"errors"
	"fmt"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

// GuideResult descreve a orientação persistida na run.
type GuideResult struct {
	RunID                  string                 `json:"run_id"`
	Text                   string                 `json:"text"`
	Rounds                 int                    `json:"rounds"`
	Origin                 string                 `json:"origin"`
	Actor                  string                 `json:"actor"`
	Channel                string                 `json:"channel"`
	At                     time.Time              `json:"at"`
	Entry                  pipeline.GuidanceEntry `json:"entry"`
	ReviewDecisionRequired []string               `json:"review_decision_required,omitempty"`
	Warning                string                 `json:"warning,omitempty"`
}

// Seams de processo para testes de ator/timestamp.
var (
	guideActor = defaultGuideActor
	guideNow   = func() time.Time { return time.Now().UTC() }
)

func defaultGuideActor() string {
	current, err := user.Current()
	if err == nil {
		if username := strings.TrimSpace(current.Username); username != "" {
			return username
		}
	}
	return "humano"
}

// Guide registra uma orientação humana append-only na run pausada em deliver.
// Todo input é validado antes de qualquer mutação: entrada inválida não altera
// run.json, histórico, eventos nem operação. O texto não é gravado em
// feedback/delivery.md e CIFix/Processed não são tocados.
func Guide(cfg *config.Config, runID, feedback string, rounds *int, channel string) (GuideResult, error) {
	if cfg == nil {
		return GuideResult{}, errors.New("config ausente")
	}
	if err := ValidateRunID(runID); err != nil {
		return GuideResult{}, err
	}
	text := strings.TrimSpace(feedback)
	if text == "" {
		return GuideResult{}, errors.New("orientação vazia: informe um texto não vazio")
	}
	if rounds != nil && *rounds <= 0 {
		return GuideResult{}, fmt.Errorf("rounds deve ser um inteiro maior que zero (recebido %d)", *rounds)
	}
	channel = strings.ToLower(strings.TrimSpace(channel))
	switch channel {
	case pipeline.GuidanceChannelCLI, pipeline.GuidanceChannelMCP:
	default:
		return GuideResult{}, fmt.Errorf("canal de orientação inválido %q (use cli ou mcp)", channel)
	}

	run, err := pipeline.LoadRun(cfg, runID)
	if err != nil {
		return GuideResult{}, fmt.Errorf("carregando run %s: %w", runID, err)
	}
	if run.Status != "paused" {
		return GuideResult{}, fmt.Errorf("run %s está %s; orientação exige run pausada em delivery (deliver)", runID, run.Status)
	}
	if run.Stage != "deliver" {
		return GuideResult{}, fmt.Errorf("run %s está no estágio %s; orientação exige run pausada em delivery (deliver)", runID, run.Stage)
	}

	resolved := cfg.Delivery.GuidedRoundsValue()
	origin := pipeline.GuidanceOriginConfig
	if rounds != nil {
		resolved = *rounds
		origin = pipeline.GuidanceOriginInformed
	}
	if resolved <= 0 {
		if origin == pipeline.GuidanceOriginConfig {
			return GuideResult{}, errors.New("delivery.guided_rounds deve ser maior que zero")
		}
		return GuideResult{}, errors.New("número de rodadas resolvido deve ser maior que zero")
	}

	actor := strings.TrimSpace(guideActor())
	if actor == "" {
		actor = "humano"
	}
	at := guideNow().UTC()
	externalBase := 0
	if run.ExternalReview != nil {
		externalBase = run.ExternalReview.Rounds
	}
	conflictBase := 0
	if run.Conflict != nil {
		conflictBase = run.Conflict.CumulativeAttempts()
	}
	var reviewDecisionRequired []string
	warning := ""
	if run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0 {
		runDir := filepath.Join(cfg.RunsDir(), runID)
		maxFix := pipeline.ExternalMaxFixRoundsForConfig(cfg)
		decisionIDs, _ := pipeline.NormalizeExternalPendingDecisionReasons(run, runDir, maxFix)
		reviewDecisionRequired = decisionIDs
		if len(decisionIDs) > 0 {
			warning = fmt.Sprintf("atenção: a orientação não destrava itens que exigem aiw_review_decision: %s", strings.Join(decisionIDs, ", "))
		}
	}
	entry := pipeline.GuidanceEntry{
		Text:                   text,
		Rounds:                 resolved,
		Origin:                 origin,
		Actor:                  actor,
		Channel:                channel,
		At:                     at,
		BaseCostUSD:            run.Usage.CostUSD,
		ExternalReviewBase:     externalBase,
		ExternalReviewReleased: resolved,
		ConflictBase:           conflictBase,
		ConflictReleased:       resolved,
	}
	if run.Guidance == nil {
		run.Guidance = &pipeline.GuidanceState{}
	}
	run.Guidance.History = append(run.Guidance.History, entry)
	if run.ExternalReview != nil {
		run.ExternalReview.NoProgress = nil
		run.ExternalReview.PendingRetry = true
	}
	if run.Conflict != nil {
		run.Conflict.PendingDecision = false
		run.Conflict.PendingHead = ""
		run.Conflict.PendingBase = ""
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		return GuideResult{}, err
	}
	pipeline.AppendRunEvent(cfg, runID, pipeline.GuidanceEventRecorded, map[string]any{
		"text":                     entry.Text,
		"feedback":                 entry.Text,
		"rounds":                   entry.Rounds,
		"origin":                   entry.Origin,
		"actor":                    entry.Actor,
		"channel":                  entry.Channel,
		"at":                       entry.At.UTC().Format(time.RFC3339Nano),
		"timestamp":                entry.At.UTC().Format(time.RFC3339Nano),
		"base_cost_usd":            entry.BaseCostUSD,
		"external_review_base":     entry.ExternalReviewBase,
		"external_review_released": entry.ExternalReviewReleased,
		"conflict_base":            entry.ConflictBase,
		"conflict_released":        entry.ConflictReleased,
	})
	return GuideResult{
		RunID:                  runID,
		Text:                   entry.Text,
		Rounds:                 entry.Rounds,
		Origin:                 entry.Origin,
		Actor:                  entry.Actor,
		Channel:                entry.Channel,
		At:                     entry.At,
		Entry:                  entry,
		ReviewDecisionRequired: reviewDecisionRequired,
		Warning:                warning,
	}, nil
}
