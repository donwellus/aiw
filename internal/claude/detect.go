package claude

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// detectInstructions lê CLAUDE.md/AGENTS.md no root e devolve linhas
// `instruções:` orientando o usuário. Nunca cria nem edita os arquivos.
func detectInstructions(root string) []string {
	claudePath := filepath.Join(root, "CLAUDE.md")
	agentsPath := filepath.Join(root, "AGENTS.md")

	claude, claudeExists, claudeErr := readIfExists(claudePath)
	_, agentsExists, agentsErr := readIfExists(agentsPath)

	var lines []string
	if claudeErr != nil {
		lines = append(lines, fmt.Sprintf("instruções: não foi possível ler %s: %v", claudePath, claudeErr))
	}
	if agentsErr != nil {
		lines = append(lines, fmt.Sprintf("instruções: não foi possível ler %s: %v", agentsPath, agentsErr))
	}

	switch {
	case agentsExists && claudeExists && !strings.Contains(claude, "@AGENTS.md"):
		lines = append(lines, "instruções: CLAUDE.md não importa AGENTS.md; adicione a linha @AGENTS.md ao CLAUDE.md (o instalador não edita esse arquivo)")
	case agentsExists && !claudeExists:
		lines = append(lines, "instruções: AGENTS.md é lido diretamente pelo Claude Code a partir da 2.1.277 (2.1.281 em provedores como Bedrock, Vertex, Foundry ou com telemetria desabilitada); em versões anteriores, crie CLAUDE.md com @AGENTS.md ou atualize o Claude Code")
	}
	return lines
}

func readIfExists(path string) (string, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return string(data), true, nil
}
