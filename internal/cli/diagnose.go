package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/diagnose"
)

func newDiagnoseCommand(opts *rootOptions) *cobra.Command {
	var stage string
	var asJSON bool
	var tail int
	var engineDetails bool
	var raw bool
	cmd := &cobra.Command{
		Use:   "diagnose <run-id>",
		Short: "Diagnostica falha/pausa de uma execução (read-only)",
		Long: `Consolida o diagnóstico read-only de uma execução: resumo, estágios, eventos
relevantes, artefatos-chave, dados persistidos de CI, avisos e, opcionalmente,
detalhes por engine (--engine-details) e dados brutos redigidos (--raw). O
próximo passo sugerido é apenas texto/JSON; nenhuma ação é executada.`,
		Example: `  aiw diagnose 20261224-120000-88-ab12cd
  aiw diagnose 20261224-120000-88-ab12cd --stage architect
  aiw diagnose 20261224-120000-88-ab12cd --json
  aiw diagnose 20261224-120000-88-ab12cd --tail 50
  aiw diagnose 20261224-120000-88-ab12cd --engine-details
  aiw diagnose 20261224-120000-88-ab12cd --raw`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return errors.New("informe o run-id: aiw diagnose <run-id>")
			}
			if len(args) > 1 {
				return fmt.Errorf("uso: aiw diagnose <run-id> [flags] (argumentos extras: %s)", strings.Join(args[1:], " "))
			}
			if tail < 0 {
				return errors.New("--tail deve ser >= 0")
			}
			if tail == 0 {
				tail = diagnose.DefaultTail
			}
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			report, err := diagnose.Build(cfg, args[0], diagnose.Options{
				Stage:         stage,
				Tail:          tail,
				EngineDetails: engineDetails,
				Raw:           raw,
			})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return diagnose.RenderJSON(out, report)
			}
			return diagnose.RenderText(out, report)
		},
	}
	cmd.Flags().StringVar(&stage, "stage", "", "restringe estágios, eventos e artefatos ao estágio informado")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emite um único objeto JSON no stdout")
	cmd.Flags().IntVar(&tail, "tail", diagnose.DefaultTail, "limita os eventos relevantes aos últimos N (0 = default 20)")
	cmd.Flags().BoolVar(&engineDetails, "engine-details", false, "inclui detalhes read-only por engine (best-effort)")
	cmd.Flags().BoolVar(&raw, "raw", false, "inclui stdout/stderr/JSON bruto disponível (redigido e truncado)")
	return cmd
}
