package config

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// normalizeCIFixTestPath normaliza um path/padrão de suporte a teste: separador
// "/", remoção de prefixo "./", path.Clean e lowercase. Valores vazios ou que
// limpam para "." são tratados como vazios.
func normalizeCIFixTestPath(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	value = filepath.ToSlash(value)
	value = strings.TrimPrefix(value, "./")
	value = path.Clean(value)
	if value == "." {
		return ""
	}
	return strings.ToLower(value)
}

// MatchCIFixTestFile informa se um path de arquivo casa um padrão da allowlist
// de suporte a teste. Sem semântica de regex: literal é igualdade
// case-insensitive; padrões com `*`/`?`/`[` usam path.Match. Um padrão
// inválido retorna false.
func MatchCIFixTestFile(pattern, file string) bool {
	pattern = normalizeCIFixTestPath(pattern)
	file = normalizeCIFixTestPath(file)
	if pattern == "" || file == "" {
		return false
	}
	if strings.ContainsAny(pattern, "*?[") {
		ok, err := path.Match(pattern, file)
		return err == nil && ok
	}
	return pattern == file
}

// validateCIFixTestPatterns rejeita padrões glob malformados na allowlist. Não
// ordena, normaliza nem substitui o slice recebido.
func validateCIFixTestPatterns(patterns []string) error {
	for _, raw := range patterns {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		pattern := normalizeCIFixTestPath(raw)
		if strings.ContainsAny(pattern, "*?[") {
			if _, err := path.Match(pattern, ""); err != nil {
				return fmt.Errorf(
					"delivery.ci_fix_test_files inválido %q: padrão glob inválido: %v",
					raw, err,
				)
			}
		}
	}
	return nil
}
