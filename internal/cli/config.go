package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/donwellus/aiw/internal/configedit"
	"github.com/donwellus/aiw/internal/state"
)

func newConfigCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Lê e altera o config do projeto de forma validada e auditável",
	}
	cmd.AddCommand(newConfigGetCommand(opts), newConfigPreviewCommand(opts), newConfigApplyCommand(opts))
	return cmd
}

func newConfigGetCommand(opts *rootOptions) *cobra.Command {
	var asJSON bool
	var asYAML bool
	cmd := &cobra.Command{
		Use:   "get",
		Short: "Mostra o config redigido com hash e estado do daemon",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			info, err := configedit.Get(cfg, nil)
			if err != nil {
				return err
			}
			if asJSON {
				data, err := json.MarshalIndent(info, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(data))
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "# path: %s\n", info.Path)
			fmt.Fprintf(out, "# hash: %s\n", info.Hash)
			fmt.Fprintf(out, "# daemon_active: %t\n", info.DaemonActive)
			fmt.Fprintf(out, "# restart_required: %t\n", info.RestartRequired)
			data, err := yaml.Marshal(info.Config)
			if err != nil {
				return err
			}
			fmt.Fprint(out, string(data))
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "saída JSON")
	cmd.Flags().BoolVar(&asYAML, "yaml", false, "saída YAML (padrão)")
	cmd.MarkFlagsMutuallyExclusive("json", "yaml")
	return cmd
}

func newConfigPreviewCommand(opts *rootOptions) *cobra.Command {
	var sets []string
	var patchPath string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "preview",
		Short: "Gera um preview de alteração do config, sem aplicar",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(sets) == 0 && strings.TrimSpace(patchPath) == "" {
				return fmt.Errorf("informe --set ou --patch")
			}
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			patch := configedit.Patch{Set: map[string]any{}}
			if strings.TrimSpace(patchPath) != "" {
				var data []byte
				if patchPath == "-" {
					data, err = io.ReadAll(cmd.InOrStdin())
				} else {
					data, err = os.ReadFile(patchPath)
				}
				if err != nil {
					return err
				}
				patch, err = configedit.ParsePatchJSON(data)
				if err != nil {
					return err
				}
			}
			for _, raw := range sets {
				path, value, err := configedit.ParseSetArg(cfg, raw)
				if err != nil {
					return err
				}
				if patch.Set == nil {
					patch.Set = map[string]any{}
				}
				patch.Set[path] = value
			}
			store, err := state.Open(cfg.StateDir())
			if err != nil {
				return err
			}
			preview, err := configedit.BuildPreview(cfg, store, patch)
			if err != nil {
				return err
			}
			if asJSON {
				data, err := json.MarshalIndent(preview, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(data))
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "preview_id: %s\n", preview.PreviewID)
			fmt.Fprintf(out, "config_path: %s\n", preview.ConfigPath)
			fmt.Fprintf(out, "base_hash: %s\n", preview.BaseHash)
			fmt.Fprintf(out, "new_hash: %s\n", preview.NewHash)
			fmt.Fprintf(out, "daemon_active: %t\n", preview.DaemonActive)
			fmt.Fprintf(out, "restart_required: %t\n", preview.RestartRequired)
			if len(preview.ActiveRuns) > 0 {
				fmt.Fprintln(out, "runs_ativas:")
				for _, run := range preview.ActiveRuns {
					fmt.Fprintf(out, "  - %s (%s, %s)\n", run.RunID, run.Status, run.TaskID)
				}
			}
			for _, warning := range preview.Warnings {
				fmt.Fprintf(out, "aviso: %s\n", warning)
			}
			if preview.Diff != "" {
				fmt.Fprintln(out, preview.Diff)
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&sets, "set", nil, "altera chave=valor (repetível)")
	cmd.Flags().StringVar(&patchPath, "patch", "", "arquivo JSON {\"set\": {...}} ou - para stdin")
	cmd.Flags().BoolVar(&asJSON, "json", false, "saída JSON")
	return cmd
}

func newConfigApplyCommand(opts *rootOptions) *cobra.Command {
	var previewID string
	var confirm bool
	var reason string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Aplica um preview com lock, backup e auditoria",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(previewID) == "" {
				return fmt.Errorf("--preview-id obrigatório")
			}
			if !confirm {
				return fmt.Errorf("--confirm obrigatório")
			}
			if strings.TrimSpace(reason) == "" {
				return fmt.Errorf("--reason obrigatório")
			}
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			store, err := state.Open(cfg.StateDir())
			if err != nil {
				return err
			}
			result, err := configedit.Apply(cfg, store, configedit.ApplyOptions{
				PreviewID: previewID,
				Confirm:   confirm,
				Reason:    reason,
				Origin:    configedit.OriginCLI,
			})
			if err != nil {
				return err
			}
			if asJSON {
				data, err := json.MarshalIndent(result, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(data))
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "applied: %t\n", result.Applied)
			fmt.Fprintf(out, "preview_id: %s\n", result.PreviewID)
			fmt.Fprintf(out, "config_path: %s\n", result.ConfigPath)
			fmt.Fprintf(out, "base_hash: %s\n", result.BaseHash)
			fmt.Fprintf(out, "new_hash: %s\n", result.NewHash)
			fmt.Fprintf(out, "backup: %s\n", result.BackupPath)
			fmt.Fprintf(out, "audit: %s\n", result.AuditPath)
			fmt.Fprintf(out, "restart_required: %t\n", result.RestartRequired)
			fmt.Fprintln(out, "reinicie o daemon separadamente com: aiw daemon restart ou aiw_daemon_restart")
			return nil
		},
	}
	cmd.Flags().StringVar(&previewID, "preview-id", "", "ID do preview")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirma a aplicação")
	cmd.Flags().StringVar(&reason, "reason", "", "motivo da alteração")
	cmd.Flags().BoolVar(&asJSON, "json", false, "saída JSON")
	return cmd
}
