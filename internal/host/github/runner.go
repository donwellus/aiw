// Package github concentra as operações do host GitHub usadas pelo pipeline,
// independentemente da source da tarefa: slug owner/repo, leitura de review de
// PR e resposta em threads/comentários.
package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/donwellus/aiw/internal/netcheck"
)

// Runner executa o gh e devolve stdout. Erros preservam a classificação de
// rede feita por netcheck.ClassifyOutput.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

// ExecRunner devolve um Runner que executa o gh no PATH. bin vazio usa "gh".
func ExecRunner(bin string) Runner {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		bin = "gh"
	}
	return func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, bin, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = strings.TrimSpace(stdout.String())
			}
			base := fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, msg)
			return stdout.Bytes(), netcheck.ClassifyOutput("gh", msg, exitCode(err), base)
		}
		return stdout.Bytes(), nil
	}
}

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
