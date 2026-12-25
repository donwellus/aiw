package engine

import (
	"os"
	"strings"
)

// mergeEnv combina slices de ambiente preservando a primeira posição de cada
// chave e usando o valor da última ocorrência (last-wins), sem gerar chaves
// duplicadas. Entradas sem "=" usam a string inteira como chave.
func mergeEnv(base []string, overrides ...[]string) []string {
	positions := make(map[string]int, len(base))
	var out []string
	add := func(entries []string) {
		for _, entry := range entries {
			key := entry
			if idx := strings.Index(entry, "="); idx >= 0 {
				key = entry[:idx]
			}
			if pos, ok := positions[key]; ok {
				out[pos] = entry
				continue
			}
			positions[key] = len(out)
			out = append(out, entry)
		}
	}
	add(base)
	for _, override := range overrides {
		add(override)
	}
	return out
}

// commandEnv monta o ambiente do processo: os.Environ() + reqEnv + reserved.
// Reserved vence por entrar depois (ex.: OPENCODE_CONFIG interno).
func commandEnv(reqEnv []string, reserved ...string) []string {
	return mergeEnv(os.Environ(), reqEnv, reserved)
}
