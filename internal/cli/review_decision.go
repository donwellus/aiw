package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/control"
)

func parseReviewDecisionFlag(raw string) (control.ReviewDecisionInput, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return control.ReviewDecisionInput{}, errors.New("decisão vazia (use '<item_id>=<ACCEPT|REJECT|DEFER>:<motivo>')")
	}
	itemID, rest, ok := strings.Cut(raw, "=")
	if !ok {
		return control.ReviewDecisionInput{}, fmt.Errorf("decisão inválida %q: use '<item_id>=<ACCEPT|REJECT|DEFER>:<motivo>'", raw)
	}
	decision, reason, ok := strings.Cut(rest, ":")
	if !ok {
		return control.ReviewDecisionInput{}, fmt.Errorf("decisão inválida %q: use '<item_id>=<ACCEPT|REJECT|DEFER>:<motivo>'", raw)
	}
	itemID = strings.TrimSpace(itemID)
	decision = strings.ToUpper(strings.TrimSpace(decision))
	reason = strings.TrimSpace(reason)
	if itemID == "" {
		return control.ReviewDecisionInput{}, errors.New("item_id vazio na decisão")
	}
	switch decision {
	case "ACCEPT", "REJECT", "DEFER":
	case "":
		return control.ReviewDecisionInput{}, errors.New("ação vazia na decisão (use ACCEPT, REJECT ou DEFER)")
	default:
		return control.ReviewDecisionInput{}, fmt.Errorf("ação inválida %q (use ACCEPT, REJECT ou DEFER)", decision)
	}
	if reason == "" {
		return control.ReviewDecisionInput{}, fmt.Errorf("justificativa obrigatória para %s", itemID)
	}
	return control.ReviewDecisionInput{ItemID: itemID, Decision: decision, Reason: reason}, nil
}

func newReviewDecisionPreviewCommand(opts *rootOptions) *cobra.Command {
	var rawDecisions []string
	var decidedBy string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "review-decision-preview <run-id>",
		Short: "Gera preview persistido de decisão por item de review externo sem aplicar",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			if len(rawDecisions) == 0 {
				return errors.New("informe ao menos uma --decision '<item_id>=<ACCEPT|REJECT|DEFER>:<motivo>'")
			}
			decisions := make([]control.ReviewDecisionInput, 0, len(rawDecisions))
			for _, raw := range rawDecisions {
				decision, err := parseReviewDecisionFlag(raw)
				if err != nil {
					return err
				}
				if strings.TrimSpace(decidedBy) != "" {
					decision.DecidedBy = strings.TrimSpace(decidedBy)
				}
				decisions = append(decisions, decision)
			}
			set, err := loadPromptSet(cmd, cfg, "")
			if err != nil {
				return err
			}
			preview, err := control.PreviewReviewDecision(context.Background(), cfg, set, args[0], decisions, "cli")
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				data, err := json.MarshalIndent(preview, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(out, string(data))
				return nil
			}
			fmt.Fprintf(out, "preview_id: %s\n", preview.PreviewID)
			fmt.Fprintf(out, "run_id: %s\n", preview.RunID)
			fmt.Fprintf(out, "status: %s stage: %s\n", preview.Status, preview.Stage)
			fmt.Fprintf(out, "scope: %s\n", preview.Scope)
			if preview.ScopeReason != "" {
				fmt.Fprintf(out, "scope_reason: %s\n", preview.ScopeReason)
			}
			fmt.Fprintf(out, "feedback_fingerprint: %s\n", preview.FeedbackFingerprint)
			fmt.Fprintf(out, "expires_at: %s\n", preview.ExpiresAt.Format("2006-01-02T15:04:05Z07:00"))
			fmt.Fprintf(out, "pending_decision: %s\n", strings.Join(preview.PendingDecision, ", "))
			if preview.Usage != nil {
				fmt.Fprintf(out, "usage: input_tokens=%d output_tokens=%d cost_usd=%.6f\n", preview.Usage.InputTokens, preview.Usage.OutputTokens, preview.Usage.CostUSD)
			}
			for _, warning := range preview.Warnings {
				fmt.Fprintf(out, "aviso: %s\n", warning)
			}
			if preview.SpecDiff != "" {
				fmt.Fprintf(out, "\n## Diff spec.md\n\n%s\n", preview.SpecDiff)
			}
			if preview.PlanDiff != "" {
				fmt.Fprintf(out, "\n## Diff plan.md\n\n%s\n", preview.PlanDiff)
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&rawDecisions, "decision", nil, "decisão no formato '<item_id>=<ACCEPT|REJECT|DEFER>:<motivo>' (repetível)")
	cmd.Flags().StringVar(&decidedBy, "decided-by", "", "ator efetivo registrado (default: cli)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "saída JSON")
	return cmd
}

func newReviewDecisionCommand(opts *rootOptions) *cobra.Command {
	var previewID string
	var confirm bool
	var auto bool
	var budget float64
	cmd := &cobra.Command{
		Use:   "review-decision <run-id>",
		Short: "Aplica preview confirmado de decisão de review externo e retoma a run",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			if strings.TrimSpace(previewID) == "" {
				return errors.New("informe --preview-id retornado por review-decision-preview")
			}
			if !confirm {
				return errors.New("review-decision exige --confirm")
			}
			set, err := loadPromptSet(cmd, cfg, "")
			if err != nil {
				return err
			}
			operation, err := control.EnqueueReviewDecision(context.Background(), cfg, set, args[0], previewID, confirm, auto, budget)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "operation_id: %s\n", operation.ID)
			return nil
		},
	}
	cmd.Flags().StringVar(&previewID, "preview-id", "", "ID retornado por review-decision-preview")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirma a aplicação do preview")
	cmd.Flags().BoolVar(&auto, "auto", false, "aprova gates automáticos na retomada")
	cmd.Flags().Float64Var(&budget, "budget", 0, "orçamento máximo em USD")
	return cmd
}
