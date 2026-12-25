package cli

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/install"
	"github.com/donwellus/aiw/internal/selfupdate"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/sources"
)

func newDoctorCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Valida config, engines, fontes e telemetria",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.load()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			failures := 0
			warns := 0
			ok := func(format string, args ...any) {
				fmt.Fprintf(out, "ok   "+format+"\n", args...)
			}
			warn := func(format string, args ...any) {
				warns++
				fmt.Fprintf(out, "warn "+format+"\n", args...)
			}
			fail := func(format string, args ...any) {
				failures++
				fmt.Fprintf(out, "fail "+format+"\n", args...)
			}

			fmt.Fprintf(out, "config: %s\n", cfg.Path)
			fmt.Fprintf(out, "raiz:   %s\n", cfg.Root)
			for _, warning := range cfg.Warnings {
				warn("config: %s", warning)
			}
			checkEnvFile(cmd.Context(), cfg, ok, fail)
			resolved, resolveErr := codebase.Resolve(cmd.Context(), cfg, nil, "")
			if resolveErr != nil {
				fail("codebase: %v", resolveErr)
			} else {
				remoteLabel := resolved.Remote
				if remoteLabel == "" {
					remoteLabel = "none"
				}
				ok("codebase: path=%s remote=%s branch=%s provider=%s", resolved.Path, remoteLabel, resolved.Branch, resolved.Provider)
				for _, warning := range resolved.Warnings {
					warn("codebase: %s", warning)
				}
				if applicable, deliveryWarnings := delegatedDeliveryDiagnostics(cmd.Context(), cfg, resolved); applicable {
					if len(deliveryWarnings) == 0 {
						ok("delivery delegated: auto-merge e required reviews configurados")
					}
					for _, warning := range deliveryWarnings {
						warn("delivery delegated: %s", warning)
					}
				}
				if diag := externalReviewDiagnostics(cmd.Context(), cfg, resolved); diag.Applicable {
					ok("external review: reviewer=%s mode=%s", diag.Reviewer, diag.Mode)
					for _, warning := range diag.Warnings {
						warn("external review: %s", warning)
					}
				}
			}
			if text, isWarn := deliveryReviewersDiagnostic(cmd.Context(), cfg, resolved, resolveErr); isWarn {
				warn("%s", text)
			} else {
				ok("%s", text)
			}
			ok("delivery: mode=%s merge=%s pr_meta=%s branch_prefix=%s",
				cfg.Delivery.Mode, cfg.Delivery.Merge,
				cfg.Delivery.PRMetaValue(), cfg.Delivery.BranchPrefixValue())
			fmt.Fprintln(out, cleanupConfigSummary(cfg))
			fmt.Fprintln(out, cleanupLastSummary(cfg))
			fmt.Fprintln(out, deliveryPollSummary(cfg))
			fmt.Fprintln(out, deliveryGuidedRoundsSummary(cfg))
			fmt.Fprintln(out, deliverySizeSummary(cfg))
			fmt.Fprintln(out, drainTimeoutSummary(cfg))
			ok("%s", reviewMaxDiffBytesSummary(cfg))
			if cfg.Cleanup.Force {
				message := "cleanup.force=true: a automação pode remover worktrees sujos"
				if !cfg.Cleanup.Enabled {
					message += " (sem efeito enquanto enabled=false)"
				}
				warn("%s", message)
			}
			fmt.Fprintln(out)

			target, err := installTargets().Get("opencode")
			if err != nil {
				warn("coordinator OpenCode: %v", err)
			} else if coordinator, err := target.Inspect(cmd.Context(), cfg.Root, install.Options{}); err != nil {
				warn("coordinator OpenCode: %v", err)
			} else if message := coordinatorWarning(coordinator); message != "" {
				warn("%s", message)
			} else {
				ok("coordinator OpenCode v%s", coordinator.Version)
			}

			if _, err := exec.LookPath("git"); err != nil {
				fail("git não encontrado no PATH")
			} else {
				ok("git disponível")
			}
			if _, err := exec.LookPath("gh"); err != nil {
				warn("gh não encontrado (necessário apenas para delivery.mode: pr; delivery.pr legado continua aceito)")
			} else {
				ok("gh disponível")
			}

			daemonInfo, daemonActive := control.DaemonActive(cfg, 15*time.Second)
			update := selfupdate.Probe(context.Background(), selfupdate.Input{
				Config:             cfg,
				Daemon:             daemonInfo,
				DaemonActive:       daemonActive,
				CoordinatorVersion: versionString(),
				CoordinatorCommit:  selfupdate.CurrentCommit(),
			})
			if update.DaemonOutdated != nil && *update.DaemonOutdated {
				warn("daemon usa binário em disco antigo; restart necessário")
			}
			if update.CoordinatorOutdated != nil && *update.CoordinatorOutdated {
				warn("coordinator usa binário antigo; reinicie o processo MCP (ação manual)")
			}
			if update.BinaryDiskState == "unknown" && update.BinaryDiskReason != "" {
				warn("diagnóstico do binário em disco inconclusivo: %s", update.BinaryDiskReason)
			}
			if update.ConfigChanged != nil && *update.ConfigChanged {
				warn("config mudou desde o start do daemon; restart necessário para aplicar")
			}
			if update.AIWUpdateAvailable != nil && *update.AIWUpdateAvailable {
				warn("AIW desatualizado em relação a origin/main; atualize manualmente (make install) e reinicie o daemon com confirmação")
			}
			if update.AIWUpdateState == "unknown" && update.AIWUpdateReason != "" {
				warn("diagnóstico de atualização do AIW inconclusivo: %s", update.AIWUpdateReason)
			}
			if update.OriginMainState == "unknown" && update.OriginMainReason != "" {
				warn("origem do projeto inconclusiva: %s", update.OriginMainReason)
			}
			if daemonActive && update.ConfigState == "unknown" && update.ConfigReason != "" {
				warn("diagnóstico de config inconclusivo: %s", update.ConfigReason)
			}
			if daemonActive && update.DaemonOutdatedState == "unknown" && update.DaemonOutdatedReason != "" {
				warn("diagnóstico de versão do daemon inconclusivo: %s", update.DaemonOutdatedReason)
			}

			engines := engine.NewRegistry(cfg)
			names := engines.Names()
			sort.Strings(names)
			for _, name := range names {
				if _, err := engines.Get(name); err != nil {
					fail("engine %s: %v", name, err)
				} else {
					ok("engine %s", name)
				}
			}

			sourceRegistry := sources.NewRegistry(cfg)
			sourceNames := sourceRegistry.Names()
			sort.Strings(sourceNames)
			for _, name := range sourceNames {
				opened, err := sourceRegistry.Open(name)
				if err != nil {
					fail("fonte %s: %v", name, err)
					continue
				}
				sc, err := cfg.SourceConfig(name)
				if err != nil {
					fail("fonte %s: %v", name, err)
					continue
				}
				if checker, isChecker := opened.(source.Checker); isChecker {
					if err := checker.Check(context.Background()); err != nil {
						fail("fonte %s: %v", name, err)
					} else {
						ok("fonte %s (%s)", name, sc.Driver)
						if mapper, isMapper := opened.(source.StateMapper); isMapper {
							ok("fonte %s (%s) estados: %s", name, sc.Driver, stateMappingSummary(mapper.StateMapping()))
						}
					}
					continue
				}
				if sc.Driver == "folder" {
					path := cfg.ResolvePath(sc.Path)
					info, statErr := os.Stat(path)
					switch {
					case statErr != nil:
						warn("fonte %s sem pasta %s: %v", name, path, statErr)
					case !info.IsDir():
						warn("fonte %s: %s não é uma pasta", name, path)
					default:
						ok("fonte %s (%s)", name, path)
					}
				} else {
					ok("fonte %s (%s)", name, sc.Driver)
				}
			}

			switch cfg.Telemetry.Provider {
			case "", "noop":
				ok("telemetria noop")
			case "langfuse":
				if cfg.Telemetry.PublicKey == "" || cfg.Telemetry.SecretKey == "" {
					warn("Langfuse sem LANGFUSE_PUBLIC_KEY/LANGFUSE_SECRET_KEY (traces serão descartados)")
				}
				url := strings.TrimRight(cfg.Telemetry.Host, "/") + "/api/public/health"
				client := &http.Client{Timeout: 5 * time.Second}
				resp, err := client.Get(url)
				if err != nil {
					fail("Langfuse inacessível em %s: %v", url, err)
				} else {
					resp.Body.Close()
					if resp.StatusCode >= 400 {
						fail("Langfuse respondeu %d em %s", resp.StatusCode, url)
					} else {
						ok("Langfuse em %s", cfg.Telemetry.Host)
					}
				}
			default:
				fail("provider de telemetria desconhecido: %s", cfg.Telemetry.Provider)
			}

			if failures > 0 {
				return fmt.Errorf("%d verificação(ões) falharam", failures)
			}
			if warns > 0 {
				fmt.Fprintf(out, "\n%d aviso(s)\n", warns)
			}
			fmt.Fprintln(out, "\nambiente pronto")
			return nil
		},
	}
}

// coordinatorWarning produz a mensagem de warning do coordinator OpenCode a
// partir do contrato genérico de inspeção. Retorna string vazia quando o
// coordinator está instalado e atualizado.
func coordinatorWarning(status install.Status) string {
	switch {
	case !status.Installed:
		return "coordinator OpenCode ausente; rode aiw install opencode"
	case !status.Current && status.Version == "":
		return "coordinator OpenCode sem versão; rode aiw install opencode --force"
	case !status.Current:
		return fmt.Sprintf(
			"coordinator OpenCode v%s desatualizado; esperado v%s; rode aiw install opencode --force",
			status.Version, status.ExpectedVersion,
		)
	default:
		return ""
	}
}

// stateMappingSummary formata o mapeamento efetivo de estados para o doctor.
// Valor vazio ou "none" é exibido como "none".
func stateMappingSummary(mapping source.StateMapping) string {
	label := func(value string) string {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || strings.EqualFold(trimmed, "none") {
			return "none"
		}
		return trimmed
	}
	return fmt.Sprintf(
		"running=%s done=%s failed=%s pending=%s canceled=%s",
		label(mapping.Running),
		label(mapping.Done),
		label(mapping.Failed),
		label(mapping.Pending),
		label(mapping.Canceled),
	)
}
