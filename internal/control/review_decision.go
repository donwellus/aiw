package control

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/prompts"
)

// ReviewDecisionInput espelha a decisão humana recebida pela CLI/MCP.
type ReviewDecisionInput struct {
	ItemID    string `json:"item_id"`
	Decision  string `json:"decision"`
	Reason    string `json:"reason"`
	DecidedBy string `json:"decided_by,omitempty"`
}

func PreviewReviewDecision(ctx context.Context, cfg *config.Config, set *prompts.Set, runID string, decisions []ReviewDecisionInput, origin string) (*pipeline.ReviewDecisionPreview, error) {
	p := pipeline.NewWithPrompts(cfg, set)
	converted := make([]pipeline.ReviewDecisionInput, 0, len(decisions))
	for _, decision := range decisions {
		converted = append(converted, pipeline.ReviewDecisionInput{
			ItemID:    decision.ItemID,
			Decision:  decision.Decision,
			Reason:    decision.Reason,
			DecidedBy: decision.DecidedBy,
		})
	}
	return p.PreviewReviewDecision(ctx, runID, pipeline.ReviewDecisionPreviewInput{
		Decisions: converted,
		Origin:    origin,
	})
}

func ValidateReviewDecisionPreview(ctx context.Context, cfg *config.Config, set *prompts.Set, runID, previewID string) (*pipeline.ReviewDecisionPreview, error) {
	p := pipeline.NewWithPrompts(cfg, set)
	return p.ValidateReviewDecisionPreview(ctx, runID, previewID)
}

// EnqueueReviewDecision revalida o preview, exige confirmação, exige daemon
// ativo e enfileira a operação de controle dedicada.
func EnqueueReviewDecision(ctx context.Context, cfg *config.Config, set *prompts.Set, runID, previewID string, confirm, auto bool, budgetUSD float64) (*Operation, error) {
	if !confirm {
		return nil, errors.New("review-decision exige confirmação explícita (confirm=true / --confirm)")
	}
	if err := ValidateRunID(runID); err != nil {
		return nil, err
	}
	previewID = strings.TrimSpace(previewID)
	if previewID == "" {
		return nil, errors.New("preview_id obrigatório; chame aiw_review_decision_preview antes")
	}
	if _, err := ValidateReviewDecisionPreview(ctx, cfg, set, runID, previewID); err != nil {
		return nil, err
	}
	if _, active := DaemonActive(cfg, 15*time.Second); !active {
		return nil, errors.New("daemon não está ativo; inicie aiw daemon para processar decisões de review")
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		return nil, err
	}
	operation, ok, err := ops.EnqueueIfIdle(ActionReviewDecision, runID, map[string]any{
		"preview_id": previewID,
		"auto":       auto,
		"budget_usd": budgetUSD,
	}, nil)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New(busyRunReason(runID))
	}
	return operation, nil
}
