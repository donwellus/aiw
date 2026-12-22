package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/control"
)

func newDaemonPauseCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "pause",
		Short: "Pausa global: deixa o daemon idle (processo vivo) sem coletar novas tarefas",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			result, err := control.Pause(cfg, "", "manual")
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if result.AlreadyActive {
				fmt.Fprintln(out, "pausa global já está ativa")
				return nil
			}
			fmt.Fprintln(out, "pausa global solicitada")
			fmt.Fprintln(out, "runs em andamento pausam antes da próxima chamada de engine; work/daemon param de pegar novas tarefas")
			fmt.Fprintln(out, "para remover a pausa sem retomar runs: aiw daemon unpause")
			fmt.Fprintln(out, "para retomar tudo: aiw resume --all")
			return nil
		},
	}
}
