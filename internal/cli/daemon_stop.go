package cli

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/daemonstop"
)

func newDaemonStopCommand(opts *rootOptions) *cobra.Command {
	var force bool
	var timeout time.Duration
	var asJSON bool
	var quiet bool
	cmd := &cobra.Command{
		Use:   "stop",
		Short: "Encerra o daemon após a chamada de engine em andamento de cada run; --force encerra imediatamente",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			tty := daemonStopOutputIsTerminal(out)
			renderer := &daemonStopRenderer{out: out, tty: tty}
			stopOptions := daemonstop.Options{
				Force:           force,
				Timeout:         timeout,
				ObserveInterval: daemonStopObserveInterval,
			}
			if !asJSON && !quiet {
				stopOptions.OnEvent = renderer.onEvent
				if tty && !force {
					stopOptions.HeartbeatInterval = daemonStopHeartbeatInterval
				}
			}
			result, err := daemonstop.Stop(cmd.Context(), cfg, stopOptions)
			if result != nil {
				if asJSON {
					encoder := json.NewEncoder(out)
					encoder.SetIndent("", "  ")
					if encodeErr := encoder.Encode(result); encodeErr != nil {
						return encodeErr
					}
				} else {
					printDaemonStopResult(out, result)
				}
				if result.Warning != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", result.Warning)
				}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "encerra imediatamente sem aguardar o drain (SIGTERM e SIGKILL após carência)")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "tempo máximo para drenar; sem a flag usa defaults.drain_timeout e, sem o campo, 5m; sem --force o timeout mantém o daemon vivo")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emite um único objeto JSON com snapshot e resultado")
	cmd.Flags().BoolVar(&quiet, "quiet", false, "emite somente a linha final")
	cmd.MarkFlagsMutuallyExclusive("json", "quiet")
	return cmd
}
