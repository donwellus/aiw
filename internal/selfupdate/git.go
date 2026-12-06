package selfupdate

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// FetchTimeout limita apenas o fetch; os demais comandos herdam o contexto do
// chamador.
const FetchTimeout = 5 * time.Second

// Runner executa um comando externo em dir e devolve stdout. É injetável para
// permitir testes sem rede.
type Runner func(ctx context.Context, dir string, args ...string) (string, error)

func realRunner(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			return strings.TrimSpace(stdout.String()), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, message)
		}
		return strings.TrimSpace(stdout.String()), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func fetchRef(ctx context.Context, runner Runner, dir string) error {
	fetchCtx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	_, err := runner(fetchCtx, dir, "fetch", "--quiet", "origin", "main")
	return err
}

func revParse(ctx context.Context, runner Runner, dir, ref string) (string, error) {
	out, err := runner(ctx, dir, "rev-parse", "--verify", ref)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func revListCount(ctx context.Context, runner Runner, dir, from, to string) (int, error) {
	out, err := runner(ctx, dir, "rev-list", "--count", from+".."+to)
	if err != nil {
		return 0, err
	}
	count, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("rev-list inválido %q: %w", out, err)
	}
	return count, nil
}
