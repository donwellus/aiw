package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/daemonstart"
)

func newDaemonStartCommand(opts *rootOptions) *cobra.Command {
	var workers int
	var controlWorkers int
	var interval time.Duration
	var sourceName string
	var repoFlag string
	var engineName string
	var budget float64
	var maxTasks int
	var auto bool
	var noWriteBack bool
	var force bool
	var statusAddr string
	var webhookAddr string
	var timeout time.Duration

	cmd := &cobra.Command{
		Use:   "start",
		Short: "Inicia o daemon em background",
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
			resolvedControlWorkers, err := resolveControlWorkers(
				cmd.Flags().Changed("control-workers"), controlWorkers, cfg.Defaults.ControlWorkers)
			if err != nil {
				return err
			}
			result, err := daemonstart.Start(cmd.Context(), cfg, daemonstart.Options{
				Workers:        workers,
				ControlWorkers: resolvedControlWorkers,
				Interval:       interval,
				Source:         sourceName,
				Repo:           repoFlag,
				Engine:         engineName,
				BudgetUSD:      budget,
				MaxTasks:       maxTasks,
				AutoApprove:    auto,
				NoWriteBack:    noWriteBack,
				Force:          force,
				StatusAddr:     statusAddr,
				WebhookAddr:    webhookAddr,
				Timeout:        timeout,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "daemon iniciado pid=%d source=%s workers=%d control_workers=%d interval=%s log=%s\n",
				result.PID, result.Source, result.Workers, result.ControlWorkers, result.Interval, result.LogPath)
			if result.StatusAddr != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "status: http://%s/status\n", result.StatusAddr)
			}
			return nil
		},
	}

	cmd.Flags().IntVar(&workers, "workers", 0, "número de tarefas em paralelo (default do config)")
	cmd.Flags().IntVar(&controlWorkers, "control-workers", 0, "número de operações de controle em paralelo (default do config)")
	cmd.Flags().DurationVar(&interval, "interval", 0, "intervalo entre varreduras da fonte (default do config)")
	cmd.Flags().StringVar(&sourceName, "source", "", "fonte de tarefas")
	cmd.Flags().StringVar(&repoFlag, "repo", "", "repositório alvo (sobrepõe a tarefa)")
	cmd.Flags().StringVar(&engineName, "engine", "", "engine para todos os estágios")
	cmd.Flags().Float64Var(&budget, "budget", 0, "orçamento por tarefa em USD")
	cmd.Flags().IntVar(&maxTasks, "max-tasks", 0, "máximo de tarefas enfileiradas por ciclo")
	cmd.Flags().BoolVar(&auto, "auto", false, "aprova gates automaticamente")
	cmd.Flags().BoolVar(&noWriteBack, "no-write-back", false, "não atualiza o estado na fonte")
	cmd.Flags().BoolVar(&force, "force", false, "ignora deduplicação de tarefas concluídas/pausadas")
	cmd.Flags().StringVar(&statusAddr, "status-addr", "", "endereço HTTP para /healthz e /status (ex.: 127.0.0.1:8787)")
	cmd.Flags().StringVar(&webhookAddr, "webhook-addr", "", "endereço HTTP para webhooks (github)")
	cmd.Flags().DurationVar(&timeout, "timeout", daemonstart.DefaultTimeout, "tempo máximo para aguardar o heartbeat do daemon")
	return cmd
}
