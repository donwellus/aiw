package reviewers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const commandTimeout = 20 * time.Second

// Login resolve o login autenticado no `gh` usando a worktree como diretório.
func Login(ctx context.Context, dir string) (string, error) {
	out, err := runGH(ctx, dir, "api", "user", "--jq", ".login")
	if err != nil {
		return "", err
	}
	login := strings.TrimSpace(string(out))
	if login == "" {
		return "", errors.New("gh api user não retornou login")
	}
	return login, nil
}

// History consulta os HistoryLimit PRs mergeados mais recentes.
func History(ctx context.Context, dir string) ([]PR, error) {
	out, err := runGH(ctx, dir,
		"pr", "list",
		"--state", "merged",
		"--limit", strconv.Itoa(HistoryLimit),
		"--json", "number,author,files,reviews",
	)
	if err != nil {
		return nil, err
	}
	return ParseHistory(out)
}

// Request executa `gh pr edit <pr_url> --add-reviewer <login>` para cada login,
// na ordem recebida. Lista vazia é no-op.
func Request(ctx context.Context, dir, prURL string, logins []string) error {
	if len(logins) == 0 {
		return nil
	}
	args := make([]string, 0, 3+2*len(logins))
	args = append(args, "pr", "edit", prURL)
	for _, login := range logins {
		args = append(args, "--add-reviewer", login)
	}
	_, err := runGH(ctx, dir, args...)
	return err
}

func runGH(ctx context.Context, dir string, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "gh", args...)
	if trimmed := strings.TrimSpace(dir); trimmed != "" {
		cmd.Dir = trimmed
	}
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
