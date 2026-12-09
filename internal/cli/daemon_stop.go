package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/daemonstop"
)

func newDaemonStopCommand(opts *rootOptions) *cobra.Command {
	var force bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "stop",
		Short: "Encerra o daemon drenando até a fronteira de estágio; --force encerra imediatamente",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			result, err := daemonstop.Stop(cmd.Context(), cfg, daemonstop.Options{Force: force, Timeout: timeout})
			if result != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "daemon parado pid=%d drained=%t forced=%t timed_out=%t elapsed=%s removed_state=%t\n",
					result.PID, result.Drained, result.Forced, result.TimedOut, result.Elapsed, result.RemovedState)
				if result.Warning != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", result.Warning)
				}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "encerra imediatamente sem aguardar o drain (SIGTERM e SIGKILL após carência)")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "tempo máximo para drenar; sem a flag usa defaults.drain_timeout e, sem o campo, 5m; sem --force o timeout mantém o daemon vivo")
	return cmd
}
