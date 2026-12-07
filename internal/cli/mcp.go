package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/mcpserver"
	"github.com/donwellus/aiw/internal/state"
)

func newMCPCommand(opts *rootOptions) *cobra.Command {
	var allowWrite bool
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Servidor MCP para o coordenador",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			if _, err := os.Stat(cfg.Path); err != nil {
				return fmt.Errorf("config do AIW não encontrado em %s; use --root ou --config para apontar o repositório", cfg.Path)
			}
			store, err := state.Open(cfg.StateDir())
			if err != nil {
				return err
			}
			server := mcpserver.New(cfg, store, versionString(), allowWrite, cmd.InOrStdin(), cmd.OutOrStdout())
			return server.Serve(cmd.Context())
		},
	}
	cmd.Flags().BoolVar(&allowWrite, "allow-write", false, "habilita pause/resume/approve/release/clean")
	return cmd
}
