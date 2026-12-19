package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
)

func newMergeCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "merge <run-id>",
		Short: "Reconcilia o merge do PR (manual/delegated) ou faz o merge direto (auto)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			set, err := loadPromptSet(cmd, cfg, "")
			if err != nil {
				return err
			}
			store, err := state.Open(cfg.StateDir())
			if err != nil {
				return err
			}
			run, err := pipeline.LoadRun(cfg, args[0])
			if err != nil {
				return err
			}
			p := pipeline.NewWithPrompts(cfg, set)
			defer closeTelemetry(p)
			unlock, ok, lockErr := pipeline.LockRunMutation(cfg, run)
			if lockErr != nil {
				return lockErr
			}
			if !ok {
				return fmt.Errorf("run %s ocupada por outra operação; tente novamente", run.ID)
			}
			_, mergeErr := p.MergeRun(context.Background(), run.ID)
			recErr := pipeline.ReconcileStackTaskRecords(cfg, store, run.ID)
			unlock()
			if recErr != nil && mergeErr == nil {
				mergeErr = recErr
			}
			if mergeErr != nil {
				return mergeErr
			}
			run, err = pipeline.LoadRun(cfg, run.ID)
			if err != nil {
				return err
			}
			completed := run.Status == "succeeded" || run.PRMerged ||
				(run.Delivery != nil && run.Delivery.Status == pipeline.DeliveryStatusMerged)
			record, found := store.FindByRunID(run.ID)
			if !found {
				record, found = store.FindByID(run.Task.ExternalID)
			}
			if found && completed {
				record.Status = "succeeded"
				record.RunID = run.ID
				record.ContentHash = run.Task.ContentHash
				if err := store.Put(record); err != nil {
					return err
				}
			}
			cleanupAfterSuccess(context.Background(), cfg, store, run.ID)
			out := cmd.OutOrStdout()
			switch {
			case completed && run.PRURL != "":
				fmt.Fprintf(out, "PR mergeado: %s\n", run.PRURL)
			case run.Delivery != nil && run.Delivery.Status == pipeline.DeliveryStatusAutoMergeEnabled:
				fmt.Fprintf(out, "auto-merge habilitado para %s; a task conclui quando o host mergear\n", run.PRURL)
			case run.PRURL != "":
				fmt.Fprintf(out, "PR em review: %s\n", run.PRURL)
			default:
				fmt.Fprintf(out, "entrega local integrada na branch principal\n")
			}
			if found && completed {
				fmt.Fprintf(out, "estado reconciliado: %s:%s status=succeeded run=%s\n", record.Source, record.ID, run.ID)
			}
			return nil
		},
	}
}
