package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/pipeline"
)

func newRunShowCommand(opts *rootOptions) *cobra.Command {
	var asJSON bool
	var eventsLimit int
	cmd := &cobra.Command{
		Use:   "run-show <run-id>",
		Short: "Mostra run.json, decisões de review externo, emendas e eventos recentes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			run, err := pipeline.LoadRun(cfg, args[0])
			if err != nil {
				return err
			}
			events := readRunEventsForShow(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"), eventsLimit)
			out := cmd.OutOrStdout()
			if asJSON {
				data, err := json.MarshalIndent(map[string]any{"run": run, "events": events}, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(out, string(data))
				return nil
			}
			fmt.Fprintf(out, "run_id: %s\n", run.ID)
			fmt.Fprintf(out, "status: %s stage: %s\n", run.Status, run.Stage)
			fmt.Fprintf(out, "branch: %s\n", run.Branch)
			if run.PRURL != "" {
				fmt.Fprintf(out, "pr_url: %s\n", run.PRURL)
			}
			if run.ExternalReview != nil {
				fmt.Fprintf(out, "pending_decision: %s\n", strings.Join(run.ExternalReview.PendingDecision, ", "))
				if len(run.ExternalReview.Decisions) > 0 {
					fmt.Fprintln(out, "decisions:")
					for _, decision := range run.ExternalReview.Decisions {
						fmt.Fprintf(out, "  - item_id=%s action=%s status=%s decided_by=%s decided_at=%s reason=%s",
							decision.ItemID, decision.Action, decision.Status, decision.DecidedBy,
							decision.DecidedAt.Format("2006-01-02T15:04:05Z07:00"), decision.Reason)
						if decision.FixedSHA != "" {
							fmt.Fprintf(out, " fixed_sha=%s", decision.FixedSHA)
						}
						if decision.AmendmentID != "" {
							fmt.Fprintf(out, " amendment_id=%s", decision.AmendmentID)
						}
						fmt.Fprintln(out)
					}
				}
				if len(run.ExternalReview.Amendments) > 0 {
					fmt.Fprintln(out, "amendments:")
					for _, amendment := range run.ExternalReview.Amendments {
						fmt.Fprintf(out, "  - amendment_id=%s preview_id=%s decided_by=%s applied_at=%s scope=%s items=%s history_path=%s\n",
							amendment.AmendmentID, amendment.PreviewID, amendment.DecidedBy,
							amendment.AppliedAt.Format("2006-01-02T15:04:05Z07:00"), amendment.Scope,
							strings.Join(amendment.ItemIDs, ","), amendment.HistoryPath)
						if amendment.ScopeReason != "" {
							fmt.Fprintf(out, "    scope_reason: %s\n", amendment.ScopeReason)
						}
					}
				}
				if dr := run.ExternalReview.DecisionResume; dr != nil {
					fmt.Fprintf(out, "decision_resume: phase=%s amendment_id=%s accepted_items=%s proportional_attempts=%d correction_attempts=%d last_error=%s",
						dr.Phase, dr.AmendmentID, strings.Join(dr.AcceptedItemIDs, ","), dr.ProportionalAttempts, dr.CorrectionAttempts, dr.LastError)
					if dr.ArtifactPath != "" {
						fmt.Fprintf(out, " artifact_path=%s", dr.ArtifactPath)
					}
					fmt.Fprintln(out)
				}
			}
			for _, event := range events {
				data, _ := json.Marshal(event)
				fmt.Fprintf(out, "event: %s\n", string(data))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "saída JSON")
	cmd.Flags().IntVar(&eventsLimit, "events", 0, "quantidade de eventos recentes (0 = todos)")
	return cmd
}

func readRunEventsForShow(path string, limit int) []map[string]any {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	events := make([]map[string]any, 0)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		events = append(events, event)
	}
	if limit > 0 && len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events
}
