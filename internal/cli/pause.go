package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/control"
)

func newPauseCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "pause <run-id>",
		Short: "Pausa uma run (a pausa global agora é aiw daemon pause)",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return errors.New("pausa global agora é 'aiw daemon pause'; informe um run-id para pausar uma run")
			}
			if len(args) > 1 {
				return fmt.Errorf("informe um único run-id (recebido %d)", len(args))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			runID := args[0]
			result, err := control.Pause(cfg, runID, "manual")
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if result.Status == "paused" {
				fmt.Fprintf(out, "run %s: %s\n", result.RunID, result.Message)
				return nil
			}
			if result.AlreadyActive {
				fmt.Fprintf(out, "run %s já está pausada; use aiw resume %s\n", result.RunID, result.RunID)
				return nil
			}
			fmt.Fprintf(out, "pausa solicitada para %s; o pipeline para antes da próxima chamada de engine\n", result.RunID)
			fmt.Fprintln(out, "para forçar agora, envie SIGINT ao processo dono da run")
			return nil
		},
	}
}
