package claude

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// versionCommand é o ponto de injeção do probe `claude --version` nos testes.
var versionCommand = func(ctx context.Context) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "claude", "--version").CombinedOutput()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

var semverPattern = regexp.MustCompile(`\b(\d+)\.(\d+)\.(\d+)\b`)

type semanticVersion struct {
	major int
	minor int
	patch int
}

// versionWarnings converte o resultado do probe em linhas `aviso:`. Nunca
// retorna erro: o install é client-only e funciona sem Claude instalado.
func versionWarnings(raw string, err error) []string {
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return []string{missingClaudeWarning}
		}
		return []string{unknownVersionWarning}
	}
	version, ok := parseVersion(raw)
	if !ok {
		return []string{unknownVersionWarning}
	}
	switch {
	case compareVersion(version, semanticVersion{2, 1, 277}) < 0:
		return []string{oldVersionWarning}
	case compareVersion(version, semanticVersion{2, 1, 281}) < 0:
		return []string{restrictedProviderWarning}
	default:
		return nil
	}
}

func parseVersion(raw string) (semanticVersion, bool) {
	match := semverPattern.FindStringSubmatch(raw)
	if len(match) != 4 {
		return semanticVersion{}, false
	}
	major, errMajor := strconv.Atoi(match[1])
	minor, errMinor := strconv.Atoi(match[2])
	patch, errPatch := strconv.Atoi(match[3])
	if errMajor != nil || errMinor != nil || errPatch != nil {
		return semanticVersion{}, false
	}
	return semanticVersion{major: major, minor: minor, patch: patch}, true
}

func compareVersion(left, right semanticVersion) int {
	if left.major != right.major {
		return left.major - right.major
	}
	if left.minor != right.minor {
		return left.minor - right.minor
	}
	return left.patch - right.patch
}

const missingClaudeWarning = "aviso: claude não encontrado no PATH; a instalação client-only foi concluída, mas o Claude Code precisa estar instalado para usar a skill e o MCP"

const oldVersionWarning = "aviso: Claude Code anterior a 2.1.277; atualize para 2.1.277+ (2.1.281+ em provedores restritos). Nessa versão, leitura direta de AGENTS.md, skills, MCP e permissions.ask podem não estar disponíveis"

const restrictedProviderWarning = "aviso: Claude Code anterior a 2.1.281; em provedores como Bedrock, Vertex ou Foundry e com telemetria desabilitada, AGENTS.md só é lido diretamente a partir da 2.1.281"

const unknownVersionWarning = "aviso: não foi possível determinar a versão do Claude Code; o install client-only foi concluído. Requisitos: Claude Code 2.1.277+ (2.1.281+ em provedores restritos) com skills, MCP e permissions.ask"
