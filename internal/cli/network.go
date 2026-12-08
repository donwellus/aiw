package cli

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/netcheck"
	"github.com/donwellus/aiw/internal/state"
)

// buildNetworkProbe constrói a sonda de conectividade do daemon. Um alvo
// explícito tem prioridade; sem alvo, deriva do source/engine ativo.
func buildNetworkProbe(cfg *config.Config, sourceName, repo string) netcheck.Probe {
	timeout := cfg.Network.Timeout.Std()
	if target := strings.TrimSpace(cfg.Network.HealthcheckTarget); target != "" {
		return netcheck.ProbeForTarget(target, timeout)
	}
	if strings.TrimSpace(repo) == "" {
		repo = codebase.SelectPath(cfg, "")
	}
	sc, err := cfg.SourceConfig(sourceName)
	if err == nil && sc.Driver == "github" {
		return netcheck.CommandProbe(timeout, "gh", "api", "rate_limit")
	}
	ec, err := cfg.EngineConfig(cfg.Defaults.Engine)
	if err == nil {
		switch ec.Driver {
		case "opencode":
			bin := ec.Bin
			if bin == "" {
				bin = "opencode"
			}
			return netcheck.CommandProbe(timeout, bin, "models")
		case "claude":
			return netcheck.TCPProbe(claudeNetworkHost(), timeout)
		}
	}
	if strings.TrimSpace(repo) != "" {
		return netcheck.CommandProbe(timeout, "git", "ls-remote", "--exit-code", repo, "HEAD")
	}
	return nil
}

// collectNetworkWait indica se um erro de coleta deve ser tratado como espera
// de rede. Só vale quando a resiliência está habilitada; com enabled:false o
// comportamento anterior (erro de coleta propaga em --once) é preservado.
func collectNetworkWait(cfg *config.Config, err error) bool {
	return cfg != nil && cfg.Network.EnabledValue() && netcheck.IsNetwork(err)
}

func claudeNetworkHost() string {
	base := strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL"))
	if base != "" {
		if parsed, err := url.Parse(base); err == nil && parsed.Host != "" {
			host := parsed.Host
			if !strings.Contains(host, ":") {
				host += ":443"
			}
			return host
		}
	}
	return "api.anthropic.com:443"
}

func networkHealthInfo(cfg *config.Config, target string, health netcheck.HealthState) *control.NetworkHealthInfo {
	return &control.NetworkHealthInfo{
		Enabled:     cfg.Network.EnabledValue(),
		Available:   health.Available,
		Attempts:    health.Attempts,
		LastError:   health.LastError,
		Target:      target,
		LastCheckAt: health.LastCheckAt,
		NextCheckAt: health.NextCheckAt,
	}
}

// checkNetworkOnce executa uma checagem de rede (usada no modo --once) e, se
// disponível, enfileira recuperações de runs waiting_network.
func checkNetworkOnce(ctx context.Context, cfg *config.Config, probe netcheck.Probe, store *state.Store, ops *control.OperationStore) *control.NetworkHealthInfo {
	if !cfg.Network.EnabledValue() {
		return &control.NetworkHealthInfo{Enabled: false}
	}
	if probe == nil {
		return &control.NetworkHealthInfo{
			Enabled:   true,
			Available: false,
			LastError: "sem alvo para verificar conectividade de rede",
		}
	}
	backoff := netcheck.NewBackoff(cfg.Network.InitialBackoff.Std(), cfg.Network.MaxBackoff.Std(), cfg.Network.JitterValue(), time.Now().UnixNano())
	monitor := netcheck.NewMonitor(probe, cfg.Network.HealthcheckInterval.Std(), backoff)
	health, _, _ := monitor.Check(ctx)
	info := networkHealthInfo(cfg, cfg.Network.HealthcheckTarget, health)
	if health.Available {
		_, _ = control.EnqueueNetworkRecoveries(ctx, cfg, store, ops, time.Now())
	}
	return info
}

func runNetworkHealth(ctx context.Context, cfg *config.Config, probe netcheck.Probe, stats *daemonStats, store *state.Store, ops *control.OperationStore) {
	if !cfg.Network.EnabledValue() {
		stats.setNetwork(&control.NetworkHealthInfo{Enabled: false})
		return
	}
	if probe == nil {
		stats.setNetwork(&control.NetworkHealthInfo{
			Enabled:   true,
			Available: false,
			LastError: "sem alvo para verificar conectividade de rede",
		})
		return
	}
	backoff := netcheck.NewBackoff(cfg.Network.InitialBackoff.Std(), cfg.Network.MaxBackoff.Std(), cfg.Network.JitterValue(), time.Now().UnixNano())
	monitor := netcheck.NewMonitor(probe, cfg.Network.HealthcheckInterval.Std(), backoff)
	for {
		health, restored, unavailable := monitor.Check(ctx)
		stats.setNetwork(networkHealthInfo(cfg, cfg.Network.HealthcheckTarget, health))
		if unavailable {
			fmt.Fprintf(os.Stderr, "[daemon] rede indisponível: %s (tentativa %d)\n", health.LastError, health.Attempts)
		}
		if restored {
			fmt.Fprintln(os.Stderr, "[daemon] rede restaurada")
		}
		if health.Available {
			if enqueued, err := control.EnqueueNetworkRecoveries(ctx, cfg, store, ops, time.Now()); err != nil {
				fmt.Fprintf(os.Stderr, "[daemon] aviso: recuperação de rede: %v\n", err)
			} else if enqueued > 0 {
				fmt.Fprintf(os.Stderr, "[daemon] %d recuperação(ões) de rede enfileirada(s)\n", enqueued)
			}
		}
		wait := time.Until(health.NextCheckAt)
		if wait <= 0 {
			wait = cfg.Network.HealthcheckInterval.Std()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
