package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/claude"
	"github.com/donwellus/aiw/internal/install"
	"github.com/donwellus/aiw/internal/opencode"
)

// installTargets monta o registro de targets do instalador. Adicionar um novo
// client (por exemplo, claude) exige apenas implementar install.Target e
// incluí-lo aqui; o dispatch do comando não muda.
func installTargets() *install.Registry {
	return install.NewRegistry(claude.NewTarget(), opencode.NewTarget())
}

func newInstallCommand(opts *rootOptions) *cobra.Command {
	var global bool
	var force bool
	registry := installTargets()
	cmd := &cobra.Command{
		Use:   "install <client>",
		Short: "Instala a integração de um client do coordinator",
		Long: "Instala a integração de um client do coordinator no projeto alvo " +
			"(--root) ou nos caminhos globais do client (--global). " +
			"Não carrega .aiw/config.yaml nem inicia daemon.",
		Args: func(cmd *cobra.Command, args []string) error {
			return registry.ClientError(args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			result, err := registry.Install(cmd.Context(), args[0], opts.root, install.Options{
				Global: global,
				Force:  force,
			})
			if err != nil {
				return err
			}
			printInstallResult(cmd.OutOrStdout(), result)
			return nil
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "instala nos caminhos globais do client")
	cmd.Flags().BoolVar(&force, "force", false, "sobrescreve arquivos gerenciados existentes")
	return cmd
}

func printInstallResult(out io.Writer, result install.Result) {
	for _, file := range result.Files {
		fmt.Fprintf(out, "%s: %s (%s)\n", file.Label, file.Path, fileState(file))
	}
	if result.Message != "" {
		fmt.Fprintln(out, result.Message)
	}
	if result.Hint != "" {
		fmt.Fprintln(out, result.Hint)
	}
}

func fileState(file install.FileResult) string {
	if file.Kind == install.FileConfig {
		if file.Changed {
			return "criado/atualizado"
		}
		return "preservado"
	}
	if file.Changed {
		return "atualizado"
	}
	return "já estava atualizado"
}
