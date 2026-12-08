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
	slug, ok := githubSlugFromRemote(remoteURL)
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

// deliveryPollSummary descreve a passagem periódica de delivery configurada.
func deliveryPollSummary(cfg *config.Config) string {
	poll := cfg.Delivery.PollIntervalValue()
	if poll <= 0 {
		return "delivery.poll_interval: 0 (desligado)"
	}
	return fmt.Sprintf("delivery.poll_interval: %s", poll)
}

// githubSlugFromRemote extrai owner/repo de URLs HTTPS, SSH e scp-like do
// GitHub.
func githubSlugFromRemote(raw string) (string, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", false
	}
	value = strings.TrimSuffix(value, "/")
	value = strings.TrimSuffix(value, ".git")

	var host, pathPart string
	switch {
	case strings.Contains(value, "://"):
		parsed, err := url.Parse(value)
		if err != nil {
			return "", false
		}
		host = parsed.Hostname()
		pathPart = parsed.Path
	case strings.Contains(value, "@") && strings.Contains(value, ":"):
		rest := value[strings.Index(value, "@")+1:]
		colon := strings.Index(rest, ":")
		if colon < 0 {
			return "", false
		}
		host = rest[:colon]
		pathPart = rest[colon+1:]
	default:
		return "", false
	}
	if !strings.EqualFold(host, "github.com") {
		return "", false
	}
	parts := strings.Split(strings.Trim(pathPart, "/"), "/")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", false
	}
	return parts[0] + "/" + parts[1], true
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
