package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/state"
)

func newGuideCommand(opts *rootOptions) *cobra.Command {
	var rounds int
	cmd := &cobra.Command{
		Use:   "guide <run-id> <orientação>",
		Short: "Registra orientação humana e libera rodadas em run pausada em delivery",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			runID := args[0]
			feedback := args[1]
			var roundsPtr *int
			if cmd.Flags().Changed("rounds") {
				if rounds <= 0 {
					return fmt.Errorf("--rounds deve ser um inteiro maior que zero (recebido %d)", rounds)
				}
				value := rounds
				roundsPtr = &value
			}
			if strings.TrimSpace(feedback) == "" {
				return errors.New("orientação vazia: informe um texto não vazio")
			}
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			set, err := loadPromptSet(cmd, cfg, "")
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			store, err := state.Open(cfg.StateDir())
			if err != nil {
				return err
			}
			p := pipeline.NewWithPrompts(cfg, set)
			defer closeTelemetry(p)
			run := runner.New(cfg, store, p)
			out := cmd.OutOrStdout()
			if pause.Active(cfg.DataDir()) {
				return errors.New("pausa global ativa; use aiw daemon unpause (ou aiw resume --all)")
			}
			result, err := control.Guide(cfg, runID, feedback, roundsPtr, pipeline.GuidanceChannelCLI)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "orientação registrada na run %s: rounds=%d origem=%s\n", result.RunID, result.Rounds, result.Origin)
			if result.Warning != "" {
				fmt.Fprintln(out, result.Warning)
			}
			return resumeSingleRun(ctx, cfg, store, run, runID, false, 0, out)
		},
	}
	cmd.Flags().IntVar(&rounds, "rounds", 0, "número de rodadas liberadas (> 0; default delivery.guided_rounds)")
	return cmd
}
