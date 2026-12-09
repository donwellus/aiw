package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/daemonrestart"
	"github.com/donwellus/aiw/internal/daemonstart"
)

func newDaemonRestartCommand(opts *rootOptions) *cobra.Command {
	var requestID string
	var timeout time.Duration
	var workers int
	var interval time.Duration
	var sourceName string
	var engineName string
	var budget float64
	var maxTasks int
	var force bool
	cmd := &cobra.Command{
		Use:   "restart",
		Short: "Reinicia o daemon drenando; --force encerra o antigo imediatamente",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			sourceName, err = cfg.SourceAlias(sourceName)
			if err != nil {
				return err
			}
			id := requestID
			if id == "" {
				id = daemonrestart.NewID()
			}
			overrides := daemonstart.Options{
				Workers:   workers,
				Interval:  interval,
				Source:    sourceName,
				Engine:    engineName,
				BudgetUSD: budget,
				MaxTasks:  maxTasks,
			}
			if err := daemonrestart.RunWithOptions(cfg, daemonrestart.RunOptions{
				RequestID: id,
				Timeout:   timeout,
				Force:     force,
				Overrides: overrides,
			}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "restart %s concluído\n", id)
			if state, ok := daemonrestart.Latest(cfg); ok {
				fmt.Fprintf(cmd.OutOrStdout(), "old_args: %v\n", state.OldArgs)
				fmt.Fprintf(cmd.OutOrStdout(), "new_args: %v\n", state.NewArgs)
				fmt.Fprintf(cmd.OutOrStdout(), "workers: %d\n", state.Workers)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&workers, "workers", 0, "número de tarefas em paralelo (default do config)")
	cmd.Flags().DurationVar(&interval, "interval", 0, "intervalo entre varreduras (default do config)")
	cmd.Flags().StringVar(&sourceName, "source", "", "fonte de tarefas (default do config)")
	cmd.Flags().StringVar(&engineName, "engine", "", "engine para todos os estágios (opcional)")
	cmd.Flags().Float64Var(&budget, "budget", 0, "orçamento por tarefa em USD (default do config)")
	cmd.Flags().IntVar(&maxTasks, "max-tasks", 0, "máximo de tarefas enfileiradas por ciclo")
	cmd.Flags().BoolVar(&force, "force", false, "encerra o daemon antigo imediatamente, sem aguardar o drain")
	cmd.Flags().StringVar(&requestID, "request", "", "ID de uma solicitação assíncrona")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "tempo máximo para drenar; sem a flag usa defaults.drain_timeout e, sem o campo, 15m; sem --force o timeout mantém o daemon antigo vivo")
	_ = cmd.Flags().MarkHidden("request")
	return cmd
}
