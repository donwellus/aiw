package config

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

const cifixRegexPrefix = "re:"

// MatchCheckPattern informa se o nome de check casa o padrão configurado,
// aplicando a mesma classificação usada na validação: literal, glob ou regex
// (prefixo re:). Um padrão inválido é ignorado no matching (retorna false).
func MatchCheckPattern(pattern, name string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}
	name = strings.TrimSpace(name)

	if strings.HasPrefix(pattern, cifixRegexPrefix) {
		expr := pattern[len(cifixRegexPrefix):]
		re, err := regexp.Compile("(?i)" + expr)
		if err != nil {
			return false
		}
		return re.MatchString(name)
	}
	if strings.ContainsAny(pattern, "*?[") {
		ok, err := path.Match(strings.ToLower(pattern), strings.ToLower(name))
		return err == nil && ok
	}
	return strings.EqualFold(pattern, name)
}

// validateCheckPatterns classifica cada entrada exatamente como o matching e
// rejeita glob/regex malformados. Não altera o slice recebido.
func validateCheckPatterns(patterns []string) error {
	for _, raw := range patterns {
		pattern := strings.TrimSpace(raw)
		if pattern == "" {
			continue
		}
		if strings.HasPrefix(pattern, cifixRegexPrefix) {
			expr := pattern[len(cifixRegexPrefix):]
			if _, err := regexp.Compile("(?i)" + expr); err != nil {
				return fmt.Errorf("delivery.ci_fix_checks inválido %q: regex inválida: %v", raw, err)
			}
			continue
		}
		if strings.ContainsAny(pattern, "*?[") {
			if _, err := path.Match(strings.ToLower(pattern), ""); err != nil {
				return fmt.Errorf("delivery.ci_fix_checks inválido %q: padrão glob inválido: %v", raw, err)
			}
		}
	}
	return nil
}
