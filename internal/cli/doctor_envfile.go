package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/donwellus/aiw/internal/config"
)

// checkEnvFile valida o env_file configurado (existência, sintaxe, permissões
// e, dentro de repositório git, tracked/ignored) sem nunca imprimir valores do
// arquivo. Sem env_file é no-op e preserva a saída atual do doctor.
func checkEnvFile(ctx context.Context, cfg *config.Config, ok, fail func(string, ...any)) {
	if cfg == nil || !cfg.EnvFileEnabled() {
		return
	}
	snap, err := cfg.LoadEnvFile()
	if err != nil {
		fail("env_file: %v", err)
		return
	}
	failed := false
	failf := func(format string, args ...any) {
		failed = true
		fail(format, args...)
	}

	if info, statErr := os.Stat(cfg.ResolveEnvFilePath()); statErr != nil {
		failf("env_file: não foi possível inspecionar %s: %v", snap.RelPath, statErr)
	} else if perm := info.Mode().Perm(); perm&0o044 != 0 {
		failf("env_file: %s possui permissão %04o; recomendado 0600 (chmod 600 %s)", snap.RelPath, perm, snap.RelPath)
	}

	if insideGit(ctx, cfg.Root) {
		if gitExitCode(ctx, cfg.Root, "ls-files", "--error-unmatch", "--", snap.RelPath) == 0 {
			failf("env_file: %s é rastreado pelo git; remova do índice", snap.RelPath)
		}
		switch code := gitExitCode(ctx, cfg.Root, "check-ignore", "-q", "--", snap.RelPath); code {
		case 0:
			// ignorado pelo git: ok
		case 1:
			failf("env_file: %s não é ignorado pelo git; adicione ao .gitignore", snap.RelPath)
		default:
			failf("env_file: não foi possível verificar .gitignore para %s", snap.RelPath)
		}
	}

	if failed {
		return
	}
	names := snap.Names()
	if len(names) == 0 {
		ok("env_file: %s (0 variável(is))", snap.RelPath)
		return
	}
	ok("env_file: %s (%d variável(is): %s)", snap.RelPath, len(names), strings.Join(names, ", "))
}

func insideGit(ctx context.Context, dir string) bool {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--is-inside-work-tree").Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func gitExitCode(ctx context.Context, dir string, args ...string) int {
	full := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	err := cmd.Run()
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
