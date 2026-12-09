// Package codebase resolve o único codebase de um root: path, remote,
// provider, branch base e respectivos warnings.
package codebase

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/worktree"
)

const (
	ProviderGitHub      = "github"
	ProviderLocal       = "local"
	ProviderUnsupported = "unsupported"
)

// ExternalReviewError indica que delivery.external_review exige um codebase
// com provider GitHub, mas o codebase resolvido é local ou não suportado.
type ExternalReviewError struct {
	Mode     string
	Provider string
}

func (e *ExternalReviewError) Error() string {
	provider := strings.TrimSpace(e.Provider)
	if provider == "" {
		provider = "não resolvido"
	}
	return fmt.Sprintf(
		"delivery.external_review: %s exige codebase com provider GitHub (provider=%s); configure codebase.remote de um repositório GitHub ou use delivery.external_review: ignore",
		e.Mode, provider,
	)
}

// ExternalReviewMode normaliza delivery.external_review para
// ignore|consume|require. Qualquer valor fora de consume/require (inclusive
// vazio) é tratado como ignore.
func ExternalReviewMode(cfg *config.Config) string {
	if cfg == nil {
		return "ignore"
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Delivery.ExternalReview)) {
	case "consume", "require":
		return strings.ToLower(strings.TrimSpace(cfg.Delivery.ExternalReview))
	default:
		return "ignore"
	}
}

// ValidateExternalReviewMode falha quando consume/require é combinado com um
// provider de codebase diferente de github.
func ValidateExternalReviewMode(cfg *config.Config, provider string) error {
	mode := ExternalReviewMode(cfg)
	if mode == "ignore" {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(provider), ProviderGitHub) {
		return nil
	}
	return &ExternalReviewError{Mode: mode, Provider: strings.ToLower(strings.TrimSpace(provider))}
}

// Resolved é o codebase efetivo de uma run/root.
type Resolved struct {
	Path       string   // absoluto e limpo; preserva o path configurado
	Remote     string   // nome efetivo; "" = local
	Branch     string   // branch lógica (configurada ou default detectado)
	BaseRef    string   // revisão git usada como base
	BaseCommit string   // SHA completo resolvido localmente
	Provider   string   // github | local | unsupported
	Warnings   []string // deduplicados por mensagem exata
}

// BaseFetch descreve a tentativa best-effort de atualizar a base no remoto
// durante a criação de uma run nova. Before/After são SHAs completos.
type BaseFetch struct {
	Attempted bool   // true quando havia remote efetivo e o caminho de fetch iniciou
	Remote    string // remote efetivo usado no fetch
	Branch    string // branch base usada no fetch
	BaseRef   string // ref final usada como base (remota se existir; senão local)
	Before    string // SHA que a run usaria sem o fetch; vazio se não havia base
	After     string // SHA final usado; igual a Resolved.BaseCommit
	Err       error  // erro da tentativa (git ou lock); nil em sucesso
}

// SelectPath escolhe o path do codebase sem tocar no git nem emitir warnings.
// Precedência: override explícito (--repo) > codebase.path > Root (fallback de
// config montada à mão). Relativo resolve contra Root; o retorno é absoluto e
// limpo quando possível.
func SelectPath(cfg *config.Config, override string) string {
	if cfg == nil {
		return ""
	}
	candidate := ""
	if strings.TrimSpace(override) != "" {
		candidate = cfg.ResolvePath(strings.TrimSpace(override))
	} else if strings.TrimSpace(cfg.Codebase.Path) != "" {
		candidate = cfg.ResolvePath(strings.TrimSpace(cfg.Codebase.Path))
	} else {
		candidate = cfg.Root
	}
	if strings.TrimSpace(candidate) == "" {
		return ""
	}
	if abs, err := filepath.Abs(candidate); err == nil {
		candidate = abs
	}
	return filepath.Clean(candidate)
}

// Resolve valida o path, detecta o remote/provider sem rede, resolve a branch
// base e calcula os warnings de mismatch. Em erro retorna Resolved{} zerado.
func Resolve(ctx context.Context, cfg *config.Config, task *source.Task, override string) (Resolved, error) {
	resolved, _, err := resolve(ctx, cfg, task, override, false)
	return resolved, err
}

// ResolveForRun é o caminho de criação de run nova: igual a Resolve, mas, com
// remote efetivo, faz fetch best-effort da branch base antes de fixar
// BaseRef/BaseCommit. Doctor, adoção de PR, ensureCodebaseState e resume
// continuam usando Resolve.
func ResolveForRun(ctx context.Context, cfg *config.Config, task *source.Task, override string) (Resolved, BaseFetch, error) {
	return resolve(ctx, cfg, task, override, true)
}

func resolve(ctx context.Context, cfg *config.Config, task *source.Task, override string, fetchBase bool) (Resolved, BaseFetch, error) {
	if cfg == nil {
		return Resolved{}, BaseFetch{}, fmt.Errorf("codebase não resolvido: config ausente")
	}
	path := SelectPath(cfg, override)
	if path == "" {
		return Resolved{}, BaseFetch{}, fmt.Errorf("codebase não resolvido: use --repo ou codebase.path no config")
	}
	info, err := os.Stat(path)
	if err != nil {
		return Resolved{}, BaseFetch{}, fmt.Errorf("codebase %s não existe: %w", path, err)
	}
	if !info.IsDir() {
		return Resolved{}, BaseFetch{}, fmt.Errorf("codebase %s não é um diretório", path)
	}
	if _, err := worktree.TopLevel(ctx, path); err != nil {
		return Resolved{}, BaseFetch{}, fmt.Errorf("codebase %s não é um repositório git: %w", path, err)
	}

	resolved := Resolved{Path: path, Provider: ProviderLocal}

	var warnings []string
	var remoteURL string
	remote := worktree.NormalizeRemote(cfg.Codebase.Remote)
	if remote != "" {
		url, ok, err := worktree.RemoteURL(ctx, path, remote)
		if err != nil {
			return Resolved{}, BaseFetch{}, fmt.Errorf("lendo remote %q: %w", remote, err)
		}
		if !ok {
			warnings = append(warnings, fmt.Sprintf("codebase.remote %q não existe no repositório; usando entrega local", remote))
			remote = ""
		} else {
			remoteURL = url
		}
	}
	resolved.Remote = remote
	resolved.Provider = detectProvider(remote, remoteURL)
	if err := ValidateExternalReviewMode(cfg, resolved.Provider); err != nil {
		return Resolved{}, BaseFetch{}, err
	}
	if resolved.Provider == ProviderUnsupported {
		host := remoteHost(remoteURL)
		if host == "" {
			host = remoteURL
		}
		warnings = append(warnings, fmt.Sprintf(
			"codebase.remote %q: provider %q não suportado para PR/CI (host %q); push git local continua permitido",
			remote, ProviderUnsupported, host,
		))
	}

	var branch string
	var configured bool
	if fetchBase {
		branch, configured, err = branchName(ctx, cfg, path, remote)
	} else {
		// Caminho sem rede: valida a branch exatamente como o Resolve antigo,
		// antes de escolher a base.
		branch, err = resolveBranch(ctx, cfg, path, remote)
	}
	if err != nil {
		return Resolved{}, BaseFetch{}, err
	}

	fetch := BaseFetch{Remote: remote, Branch: branch}
	if fetchBase && remote != "" {
		fetch.Before, err = baseSnapshot(ctx, path, remote, branch)
		if err != nil {
			return Resolved{}, fetch, err
		}
		fetch.Attempted = true
		fetch.Err = worktree.FetchBranch(ctx, path, remote, branch)
		// Cancelamento da run não vira fallback silencioso. Erros de rede/git com
		// ctx vivo continuam best-effort.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Resolved{}, fetch, ctxErr
		}
	}

	if fetchBase {
		// A branch pode ter sido descoberta no remoto pelo fetch; valida depois.
		if err := ensureBranchExists(ctx, path, remote, branch, configured); err != nil {
			return Resolved{}, fetch, err
		}
	}

	baseRef := branch
	if remote != "" {
		ref := "refs/remotes/" + remote + "/" + branch
		exists, err := worktree.RefExists(ctx, path, ref)
		if err != nil {
			return Resolved{}, fetch, fmt.Errorf("verificando %s: %w", ref, err)
		}
		if exists {
			baseRef = ref
		}
	}
	baseCommit, err := worktree.ResolveCommit(ctx, path, baseRef)
	if err != nil {
		return Resolved{}, fetch, fmt.Errorf("resolvendo base %q: %w", baseRef, err)
	}

	warnings = append(warnings, mismatchWarnings(cfg, task, path)...)
	resolved.Branch = branch
	resolved.BaseRef = baseRef
	resolved.BaseCommit = baseCommit
	resolved.Warnings = dedupe(warnings)

	fetch.BaseRef = baseRef
	fetch.After = baseCommit
	return resolved, fetch, nil
}

// branchName escolhe a branch base (configurada ou default) sem exigir que a
// ref exista. configured indica se veio de codebase.branch.
func branchName(ctx context.Context, cfg *config.Config, path, remote string) (branch string, configured bool, err error) {
	branch = strings.TrimSpace(cfg.Codebase.Branch)
	configured = branch != ""
	if branch == "" {
		branch = worktree.DefaultBranch(ctx, path, remote)
	}
	if strings.TrimSpace(branch) == "" {
		return "", configured, fmt.Errorf("codebase sem branch base resolvível em %s", path)
	}
	return branch, configured, nil
}

// ensureBranchExists valida a existência local/remota da branch base.
func ensureBranchExists(ctx context.Context, path, remote, branch string, configured bool) error {
	localExists, err := worktree.BranchExists(ctx, path, branch)
	if err != nil {
		return fmt.Errorf("verificando branch %q: %w", branch, err)
	}
	remoteExists := false
	if remote != "" {
		ref := "refs/remotes/" + remote + "/" + branch
		remoteExists, err = worktree.RefExists(ctx, path, ref)
		if err != nil {
			return fmt.Errorf("verificando branch %q: %w", branch, err)
		}
	}
	if localExists || remoteExists {
		return nil
	}
	if configured {
		suffix := ""
		if remote != "" {
			suffix = fmt.Sprintf(" nem em refs/remotes/%s/%s", remote, branch)
		}
		return fmt.Errorf("codebase.branch %q não existe em %s%s", branch, path, suffix)
	}
	return fmt.Errorf("branch base %q não encontrada em %s", branch, path)
}

func resolveBranch(ctx context.Context, cfg *config.Config, path, remote string) (string, error) {
	branch, configured, err := branchName(ctx, cfg, path, remote)
	if err != nil {
		return "", err
	}
	if err := ensureBranchExists(ctx, path, remote, branch, configured); err != nil {
		return "", err
	}
	return branch, nil
}

// baseSnapshot devolve o SHA que a regra atual usaria sem fetch, preferindo a
// ref remota de rastreamento e caindo para a branch local. Retorna "" quando
// nenhuma das duas existe.
func baseSnapshot(ctx context.Context, path, remote, branch string) (string, error) {
	if remote != "" {
		ref := "refs/remotes/" + remote + "/" + branch
		exists, err := worktree.RefExists(ctx, path, ref)
		if err != nil {
			return "", err
		}
		if exists {
			return worktree.ResolveCommit(ctx, path, ref)
		}
	}
	exists, err := worktree.BranchExists(ctx, path, branch)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", nil
	}
	return worktree.ResolveCommit(ctx, path, branch)
}

func detectProvider(remote, remoteURL string) string {
	if remote == "" {
		return ProviderLocal
	}
	if strings.EqualFold(remoteHost(remoteURL), "github.com") {
		return ProviderGitHub
	}
	return ProviderUnsupported
}

var scpLikeURL = regexp.MustCompile(`^(?:[^@/]+@)?([^:/]+):`)

// remoteHost extrai o host de uma URL de remote sem rede. Suporta URLs com
// esquema (https://, ssh://, file://) e o formato scp-like [user@]host:path.
func remoteHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		return parsed.Hostname()
	}
	if match := scpLikeURL.FindStringSubmatch(raw); len(match) == 2 {
		return match[1]
	}
	return ""
}

func mismatchWarnings(cfg *config.Config, task *source.Task, path string) []string {
	if task == nil {
		return nil
	}
	var warnings []string
	effective := canonicalPath(cfg, path)
	if strings.TrimSpace(task.RepoHint) != "" {
		hint := canonicalPath(cfg, task.RepoHint)
		if hint != effective {
			warnings = append(warnings, fmt.Sprintf("Task.RepoHint %q diverge do codebase %q; ignorado", task.RepoHint, path))
		}
	}
	for _, label := range task.Labels {
		if !strings.HasPrefix(strings.ToLower(label), "repo:") {
			continue
		}
		name := label[len("repo:"):]
		mapped, ok := cfg.Workspace.RepoMap[name]
		if !ok || strings.TrimSpace(mapped) == "" {
			continue
		}
		if canonicalPath(cfg, mapped) != effective {
			warnings = append(warnings, fmt.Sprintf(
				"label %q aponta para %q via workspace.repo_map, diverge do codebase %q; ignorado",
				label, mapped, path,
			))
		}
	}
	return warnings
}

func canonicalPath(cfg *config.Config, path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	if cfg != nil {
		path = cfg.ResolvePath(path)
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.Clean(path)
}

func dedupe(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}
