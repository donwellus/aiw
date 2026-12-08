package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/worktree"
)

const (
	DeliveryModeAuto  = "auto"
	DeliveryModePR    = "pr"
	DeliveryModeLocal = "local"
	DeliveryModeNone  = "none"
)

// configuredDeliveryMode lê cfg.Delivery.Mode. Se o campo estiver vazio em um
// Config montado à mão (sem Normalize), aplica o mapeamento legado da parte 1:
// PR=true -> pr, PR=false -> local, PR=nil -> auto. Mode explícito vence.
func configuredDeliveryMode(cfg *config.Config) string {
	if cfg == nil {
		return DeliveryModeAuto
	}
	if mode := strings.ToLower(strings.TrimSpace(cfg.Delivery.Mode)); mode != "" {
		return mode
	}
	if cfg.Delivery.PR == nil {
		return DeliveryModeAuto
	}
	if *cfg.Delivery.PR {
		return DeliveryModePR
	}
	return DeliveryModeLocal
}

// resolveDeliveryMode recebe o modo configurado/override e o codebase já
// resolvido. Retorna sempre pr|local|none; auto é apenas entrada.
func resolveDeliveryMode(configured, remote, provider string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(configured))
	if mode == "" {
		mode = DeliveryModeAuto
	}
	remote = worktree.NormalizeRemote(remote)
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		provider = codebase.ProviderLocal
	}
	switch mode {
	case DeliveryModeNone:
		return DeliveryModeNone, nil
	case DeliveryModeLocal:
		return DeliveryModeLocal, nil
	case DeliveryModePR:
		if remote == "" || provider != codebase.ProviderGitHub {
			return "", fmt.Errorf(
				"delivery.mode: pr exige codebase.remote existente com provider GitHub (remote=%q, provider=%q); configure codebase.remote ou use delivery.mode: local/none",
				remote, provider,
			)
		}
		return DeliveryModePR, nil
	case DeliveryModeAuto:
		if remote == "" {
			return DeliveryModeLocal, nil
		}
		if provider == codebase.ProviderGitHub {
			return DeliveryModePR, nil
		}
		return "", fmt.Errorf(
			"delivery.mode: auto com codebase.remote %q de provider %q não suportado para PR; use delivery.mode: local ou none",
			remote, provider,
		)
	default:
		return "", fmt.Errorf("delivery.mode inválido %q (use auto, pr, local ou none)", mode)
	}
}

// codebaseProvider devolve o provider do codebase da run; fallback "local".
// Nunca consulta o driver da source.
func codebaseProvider(run *RunState) string {
	if run == nil {
		return codebase.ProviderLocal
	}
	switch strings.ToLower(strings.TrimSpace(run.CodebaseProvider)) {
	case codebase.ProviderGitHub:
		return codebase.ProviderGitHub
	case codebase.ProviderLocal:
		return codebase.ProviderLocal
	case codebase.ProviderUnsupported:
		return codebase.ProviderUnsupported
	default:
		return codebase.ProviderLocal
	}
}

// resolveDeliveryModeOverride valida um modo já resolvido herdado de uma run
// anterior. Nunca aceita auto.
func resolveDeliveryModeOverride(value string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(value))
	switch mode {
	case DeliveryModePR, DeliveryModeLocal, DeliveryModeNone:
		return mode, nil
	default:
		return "", fmt.Errorf("delivery_mode override inválido %q (use pr, local ou none)", value)
	}
}

// validateCreatePROption valida o escape hatch Options.CreatePR contra o modo
// efetivamente resolvido.
func validateCreatePROption(createPR bool, mode string) error {
	if createPR && mode != DeliveryModePR {
		return fmt.Errorf("create_pr exige delivery.mode: pr (modo resolvido %q)", mode)
	}
	return nil
}

// ensureDeliveryMode lê/backfilla o modo persistido da run, aplicando a matriz
// de resolução e persistindo DeliveryMode/CreatePR.
func (p *Pipeline) ensureDeliveryMode(run *RunState, dir string) (string, error) {
	if run == nil {
		return "", errors.New("ensureDeliveryMode: run ausente")
	}
	mode := strings.ToLower(strings.TrimSpace(run.DeliveryMode))
	switch mode {
	case DeliveryModePR, DeliveryModeLocal, DeliveryModeNone:
		if err := verifyPRCodebase(run, mode); err != nil {
			return "", err
		}
	case "":
		inferred, err := p.inferDeliveryMode(run)
		if err != nil {
			return "", err
		}
		mode = inferred
	default:
		return "", fmt.Errorf("delivery_mode inválido %q (use pr, local ou none)", mode)
	}
	run.DeliveryMode = mode
	run.CreatePR = mode == DeliveryModePR
	if err := saveRun(run, dir); err != nil {
		return "", err
	}
	return mode, nil
}

// inferDeliveryMode aplica a inferência para runs antigas sem delivery_mode.
func (p *Pipeline) inferDeliveryMode(run *RunState) (string, error) {
	if run == nil {
		return "", errors.New("ensureDeliveryMode: run ausente")
	}
	if strings.TrimSpace(run.PRURL) != "" || run.CreatePR || (run.Delivery != nil && run.Delivery.Kind == "pull_request") {
		if err := verifyPRCodebase(run, DeliveryModePR); err != nil {
			return "", err
		}
		return DeliveryModePR, nil
	}
	if run.Delivery != nil && run.Delivery.Kind == "local" {
		return DeliveryModeLocal, nil
	}
	mode, err := resolveDeliveryMode(configuredDeliveryMode(p.Cfg), run.CodebaseRemote, codebaseProvider(run))
	if err != nil {
		return "", err
	}
	return mode, nil
}

// verifyPRCodebase valida o invariante estrito de pr: remote existente e
// provider GitHub, inclusive quando a run já tem PRURL.
func verifyPRCodebase(run *RunState, mode string) error {
	if mode != DeliveryModePR {
		return nil
	}
	if remoteEfetivo(run) != "" && codebaseProvider(run) == codebase.ProviderGitHub {
		return nil
	}
	return fmt.Errorf(
		"delivery_mode: pr exige codebase.remote com provider GitHub (remote=%q, provider=%q); não há fallback para entrega local",
		remoteEfetivo(run), codebaseProvider(run),
	)
}

// deliveryModeOf devolve o modo persistido ou, para runs antigas, a inferência
// por PRURL/Delivery.Kind/CreatePR; se não houver evidência, resolve pela
// config + codebase persistido em modo somente-leitura. Pode retornar "".
func (p *Pipeline) deliveryModeOf(run *RunState) string {
	if run == nil {
		return ""
	}
	mode := strings.ToLower(strings.TrimSpace(run.DeliveryMode))
	switch mode {
	case DeliveryModePR, DeliveryModeLocal, DeliveryModeNone:
		return mode
	case "":
	default:
		return ""
	}
	if strings.TrimSpace(run.PRURL) != "" || run.CreatePR || (run.Delivery != nil && run.Delivery.Kind == "pull_request") {
		return DeliveryModePR
	}
	if run.Delivery != nil && run.Delivery.Kind == "local" {
		return DeliveryModeLocal
	}
	if p == nil || p.Cfg == nil {
		return ""
	}
	resolved, err := resolveDeliveryMode(configuredDeliveryMode(p.Cfg), run.CodebaseRemote, codebaseProvider(run))
	if err != nil {
		return ""
	}
	return resolved
}

// EnsureDeliveryMode faz o backfill de codebase antes de inferir/persistir o
// modo. É o ponto de entrada do control/rerun para runs antigas.
func EnsureDeliveryMode(ctx context.Context, cfg *config.Config, run *RunState, dir string) (string, error) {
	if cfg == nil || run == nil {
		return "", errors.New("EnsureDeliveryMode: cfg/run ausente")
	}
	p := New(cfg)
	if err := p.ensureCodebaseState(ctx, run, dir); err != nil {
		return "", err
	}
	return p.ensureDeliveryMode(run, dir)
}
