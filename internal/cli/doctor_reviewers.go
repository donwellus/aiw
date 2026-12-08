package cli

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/reviewers"
)

// deliveryReviewersDiagnostic descreve a configuração de delivery.reviewers.
// É sempre best-effort: o modo auto pode ser inconclusivo, mas nunca falha o
// doctor.
func deliveryReviewersDiagnostic(
	ctx context.Context,
	cfg *config.Config,
	resolved codebase.Resolved,
	resolveErr error,
) (text string, isWarn bool) {
	if cfg == nil {
		return "delivery reviewers: desativado", false
	}
	rc := cfg.Delivery.Reviewers
	if !rc.Enabled() {
		return "delivery reviewers: desativado", false
	}
	if !rc.Auto {
		return "delivery reviewers: lista=" + strings.Join(rc.Logins, ","), false
	}

	count := cfg.Delivery.ReviewersCountValue()
	prefix := fmt.Sprintf("delivery reviewers: auto count=%d", count)
	inconclusive := func(reason string) (string, bool) {
		return fmt.Sprintf("%s; seleção inconclusiva: %s", prefix, reason), true
	}
	if resolveErr != nil {
		return inconclusive("codebase não resolvido")
	}
	if strings.TrimSpace(resolved.Path) == "" {
		return inconclusive("codebase não resolvido")
	}
	if resolved.Provider != codebase.ProviderGitHub {
		provider := strings.TrimSpace(resolved.Provider)
		if provider == "" {
			provider = "desconhecido"
		}
		return inconclusive(fmt.Sprintf("provider %s não é GitHub", provider))
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return inconclusive("gh ausente")
	}

	history, err := reviewers.History(ctx, resolved.Path)
	if err != nil {
		return inconclusive("consulta de histórico: " + err.Error())
	}
	author, loginErr := reviewers.Login(ctx, resolved.Path)
	logins := reviewers.SelectAuto(history, []string{"."}, author, count)
	examples := "none"
	if len(logins) > 0 {
		examples = strings.Join(logins, ",")
	}
	message := fmt.Sprintf("%s exemplos=%s", prefix, examples)
	if loginErr != nil {
		return message + "; seleção inconclusiva: login do autor indisponível", true
	}
	return message, false
}
