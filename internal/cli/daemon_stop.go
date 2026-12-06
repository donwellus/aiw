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
		Short: "Encerra o daemon com drain; use --force para não aguardar runs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.load()
			if err != nil {
				return err
			}
			result, err := daemonstop.Stop(cmd.Context(), cfg, daemonstop.Options{Force: force, Timeout: timeout})
			if result != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "daemon parado pid=%d drained=%t forced=%t elapsed=%s removed_state=%t\n",
					result.PID, result.Drained, result.Forced, result.Elapsed, result.RemovedState)
				if result.Warning != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", result.Warning)
				}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "encerra sem aguardar o drain (SIGTERM e SIGKILL após carência)")
	cmd.Flags().DurationVar(&timeout, "timeout", daemonstop.DefaultTimeout, "tempo máximo para aguardar o drain")
	return cmd
}
