package selfupdate

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// VersionTimeout limita apenas a execução de <binary> version para ler a
// identidade do binário instalado em disco.
const VersionTimeout = 5 * time.Second

// BinaryRunner executa o binário em disco (ex.: args ["version"]) em dir e
// devolve stdout. Injetável para testes; nil => realBinaryRunner.
type BinaryRunner func(ctx context.Context, dir, binary string, args ...string) (string, error)

func realBinaryRunner(ctx context.Context, dir, binary string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			return strings.TrimSpace(stdout.String()), fmt.Errorf("%s %s: %w: %s", binary, strings.Join(args, " "), err, message)
		}
		return strings.TrimSpace(stdout.String()), fmt.Errorf("%s %s: %w", binary, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(stdout.String()), nil
}
