package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/config"
	hostgithub "github.com/donwellus/aiw/internal/host/github"
	"github.com/donwellus/aiw/internal/worktree"
)

type rulesetSummary struct {
	ID          int    `json:"id"`
	Target      string `json:"target"`
	Enforcement string `json:"enforcement"`
	Conditions  struct {
		RefName struct {
			Include []string `json:"include"`
			Exclude []string `json:"exclude"`
		} `json:"ref_name"`
	} `json:"conditions"`
}

type rulesetDetail struct {
	Rules []struct {
		Type       string `json:"type"`
		Parameters struct {
			RequiredApprovingReviewCount int `json:"required_approving_review_count"`
		} `json:"parameters"`
	} `json:"rules"`
}

// delegatedDeliveryDiagnostics avalia, de forma best-effort, se o host está
// pronto para delivery.merge: delegated: auto-merge permitido e required
// reviews na branch base via branch protection ou ruleset. Nunca incrementa
// failures; retorna warnings acionáveis.
func delegatedDeliveryDiagnostics(ctx context.Context, cfg *config.Config, resolved codebase.Resolved) (bool, []string) {
	if cfg == nil || strings.ToLower(strings.TrimSpace(cfg.Delivery.Merge)) != "delegated" {
		return false, nil
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.Delivery.Mode))
	if mode == "" {
		switch {
		case cfg.Delivery.PR == nil:
			mode = "auto"
		case *cfg.Delivery.PR:
			mode = "pr"
		default:
			mode = "local"
		}
	}
	switch mode {
	case "local", "none":
		return false, nil
	case "auto":
		if strings.TrimSpace(resolved.Remote) == "" {
			return false, nil
		}
	case "pr":
	default:
		return false, nil
	}

	var warnings []string
	if resolved.Provider != codebase.ProviderGitHub {
		warnings = append(warnings, fmt.Sprintf(
			"delivery delegated exige provider GitHub (provider=%s); auto-merge e rulesets não serão verificados",
			resolved.Provider,
		))
		return true, warnings
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return true, append(warnings, "gh ausente; diagnóstico de delivery delegated inconclusivo")
	}

	remoteURL, ok, err := worktree.RemoteURL(ctx, resolved.Path, resolved.Remote)
	if err != nil || !ok || strings.TrimSpace(remoteURL) == "" {
		message := "remote não resolvido"
		if err != nil {
			message = err.Error()
		}
		return true, append(warnings, "não foi possível resolver o remote para o diagnóstico de delivery delegated: "+message)
	}
	slug, ok := hostgithub.SlugFromRemote(remoteURL)
	if !ok {
		return true, append(warnings, fmt.Sprintf(
			"remote %q não é github.com; diagnóstico de delivery delegated inconclusivo",
			remoteURL,
		))
	}
	base := strings.TrimSpace(resolved.Branch)
	if base == "" {
		base = "main"
	}

	if data, apiErr := doctorRunGH(ctx, "api", "repos/"+slug); apiErr != nil {
		warnings = append(warnings, fmt.Sprintf("não foi possível consultar auto-merge em %s: %v", slug, apiErr))
	} else {
		var payload struct {
			AllowAutoMerge bool `json:"allow_auto_merge"`
		}
		if json.Unmarshal(data, &payload) != nil {
			warnings = append(warnings, "não foi possível interpretar allow_auto_merge de "+slug)
		} else if !payload.AllowAutoMerge {
			warnings = append(warnings, fmt.Sprintf(
				"auto-merge não permitido em %s; habilite Allow auto-merge no repositório",
				slug,
			))
		}
	}

	protected := branchProtectionRequiresReviews(ctx, slug, base)
	if !protected {
		protected = rulesetRequiresReviews(ctx, slug, base)
	}
	if !protected {
		warnings = append(warnings, fmt.Sprintf(
			"branch %s sem required reviews; configure branch protection/ruleset com required reviews",
			base,
		))
	}
	return true, warnings
}

func branchProtectionRequiresReviews(ctx context.Context, slug, base string) bool {
	data, err := doctorRunGH(ctx, "api", "repos/"+slug+"/branches/"+url.PathEscape(base)+"/protection")
	if err != nil {
		return false
	}
	var payload struct {
		RequiredPullRequestReviews struct {
			RequiredApprovingReviewCount int `json:"required_approving_review_count"`
		} `json:"required_pull_request_reviews"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return false
	}
	return payload.RequiredPullRequestReviews.RequiredApprovingReviewCount > 0
}

func rulesetRequiresReviews(ctx context.Context, slug, base string) bool {
	data, err := doctorRunGH(ctx, "api", "repos/"+slug+"/rulesets?includes_parents=true")
	if err != nil {
		return false
	}
	var summaries []rulesetSummary
	if err := json.Unmarshal(data, &summaries); err != nil {
		return false
	}
	for _, summary := range summaries {
		if !strings.EqualFold(strings.TrimSpace(summary.Enforcement), "active") {
			continue
		}
		if !rulesetAppliesToBranch(summary, base) {
			continue
		}
		detailData, detailErr := doctorRunGH(ctx, "api", fmt.Sprintf("repos/%s/rulesets/%d", slug, summary.ID))
		if detailErr != nil {
			continue
		}
		var detail rulesetDetail
		if json.Unmarshal(detailData, &detail) == nil && rulesetRequiredReviews(detail) {
			return true
		}
	}
	return false
}

func rulesetAppliesToBranch(summary rulesetSummary, base string) bool {
	if !strings.EqualFold(strings.TrimSpace(summary.Target), "branch") {
		return false
	}
	include := summary.Conditions.RefName.Include
	exclude := summary.Conditions.RefName.Exclude
	if len(include) == 0 {
		return false
	}
	match := func(patterns []string) bool {
		for _, pattern := range patterns {
			pattern = strings.TrimSpace(pattern)
			switch pattern {
			case "~ALL", "~DEFAULT_BRANCH", "refs/heads/" + base, base:
				return true
			}
			if matched, err := path.Match(pattern, "refs/heads/"+base); err == nil && matched {
				return true
			}
			if matched, err := path.Match(pattern, base); err == nil && matched {
				return true
			}
		}
		return false
	}
	if !match(include) {
		return false
	}
	return !match(exclude)
}

func rulesetRequiredReviews(detail rulesetDetail) bool {
	for _, rule := range detail.Rules {
		if strings.EqualFold(strings.TrimSpace(rule.Type), "pull_request") &&
			rule.Parameters.RequiredApprovingReviewCount > 0 {
			return true
		}
	}
	return false
}

// deliveryPollSummary descreve a passagem periódica de delivery configurada e
// a reconciliação de PR mergeado também em auto.
func deliveryPollSummary(cfg *config.Config) string {
	poll := cfg.Delivery.PollIntervalValue()
	if poll <= 0 {
		return "delivery.poll_interval: 0 (desligado) para manual e delegated; reconciliação também em auto"
	}
	return fmt.Sprintf("delivery.poll_interval: %s (manual e delegated; reconciliação também em auto)", poll)
}

// deliveryGuidedRoundsSummary descreve o saldo padrão de orientação humana.
func deliveryGuidedRoundsSummary(cfg *config.Config) string {
	return fmt.Sprintf("delivery.guided_rounds: %d (default de orientação sem --rounds)", cfg.Delivery.GuidedRoundsValue())
}

// deliverySizeSummary descreve o limite de linhas adicionadas por entrega.
func deliverySizeSummary(cfg *config.Config) string {
	limit := cfg.Delivery.MaxAddedLinesValue()
	if limit <= 0 {
		return "delivery.max_added_lines: 0 (desativado)"
	}
	return fmt.Sprintf("delivery.max_added_lines: %d (ativo)", limit)
}

// externalReviewDiagnostic descreve a origem do reviewer externo e as
// limitações detectadas no gh.
type externalReviewDiagnostic struct {
	Applicable bool
	Reviewer   string
	Mode       string
	Warnings   []string
}

// externalReviewDiagnostics avalia, best-effort, o reviewer externo do host do
// codebase: origem/modo, presença e autenticação do gh e permissões de leitura
// de reviews e escrita em threads. Nunca incrementa failures.
func externalReviewDiagnostics(ctx context.Context, cfg *config.Config, resolved codebase.Resolved) externalReviewDiagnostic {
	mode := codebase.ExternalReviewMode(cfg)
	if mode == "ignore" {
		return externalReviewDiagnostic{}
	}
	diag := externalReviewDiagnostic{Applicable: true, Mode: mode}
	if resolved.Provider != codebase.ProviderGitHub {
		diag.Reviewer = "codebase " + resolved.Provider
		diag.Warnings = append(diag.Warnings, fmt.Sprintf(
			"provider %s não suporta leitura/escrita de review; configure codebase.remote GitHub ou use delivery.external_review: ignore",
			resolved.Provider,
		))
		return diag
	}

	remoteURL, ok, err := worktree.RemoteURL(ctx, resolved.Path, resolved.Remote)
	if err != nil || !ok || strings.TrimSpace(remoteURL) == "" {
		message := "remote não resolvido"
		if err != nil {
			message = err.Error()
		}
		diag.Reviewer = "codebase github (remote=" + resolved.Remote + ")"
		diag.Warnings = append(diag.Warnings, "não foi possível resolver owner/repo do codebase: "+message)
		return diag
	}
	slug, ok := hostgithub.SlugFromRemote(remoteURL)
	if !ok {
		diag.Reviewer = "codebase github (remote=" + resolved.Remote + ")"
		diag.Warnings = append(diag.Warnings, fmt.Sprintf(
			"remote %q não é github.com; leitura/escrita de review inconclusiva",
			remoteURL,
		))
		return diag
	}
	diag.Reviewer = "codebase github (" + slug + ")"

	if _, err := exec.LookPath("gh"); err != nil {
		diag.Warnings = append(diag.Warnings, "gh ausente; leitura/escrita de review inconclusiva")
		return diag
	}
	if _, err := doctorRunGH(ctx, "auth", "status"); err != nil {
		diag.Warnings = append(diag.Warnings, fmt.Sprintf("gh não autenticado: %v", err))
		return diag
	}
	data, err := doctorRunGH(ctx, "api", "repos/"+slug)
	if err != nil {
		diag.Warnings = append(diag.Warnings, fmt.Sprintf("diagnóstico de review inconclusivo por API/rede em %s: %v", slug, err))
		return diag
	}
	var payload struct {
		Permissions struct {
			Pull     bool `json:"pull"`
			Push     bool `json:"push"`
			Maintain bool `json:"maintain"`
			Admin    bool `json:"admin"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		diag.Warnings = append(diag.Warnings, fmt.Sprintf("diagnóstico de review inconclusivo: resposta inválida de %s", slug))
		return diag
	}
	if !payload.Permissions.Pull {
		diag.Warnings = append(diag.Warnings, fmt.Sprintf("sem permissão de leitura de reviews em %s", slug))
	}
	if !payload.Permissions.Push && !payload.Permissions.Maintain && !payload.Permissions.Admin {
		diag.Warnings = append(diag.Warnings, fmt.Sprintf("sem permissão de escrita para responder threads em %s", slug))
	}
	return diag
}

func doctorRunGH(ctx context.Context, args ...string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "gh", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return stdout.Bytes(), fmt.Errorf("gh %s: %s", strings.Join(args, " "), message)
	}
	return stdout.Bytes(), nil
}
