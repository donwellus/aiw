package selfupdate

import (
	"regexp"
	"runtime/debug"
	"strings"
)

var (
	commitToken = regexp.MustCompile(`[0-9a-fA-F]{7,40}`)
	commitHex   = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	parenGroup  = regexp.MustCompile(`\([^)]*\)`)
)

// CurrentCommit lê a revisão VCS completa do binário em execução. Nunca usa a
// forma abreviada exibida por versionString como fonte canônica.
func CurrentCommit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key != "vcs.revision" {
			continue
		}
		value := strings.ToLower(strings.TrimSpace(setting.Value))
		if commitHex.MatchString(value) {
			return value
		}
	}
	return ""
}

// BinaryIdentity devolve o commit canônico extraído da versão de exibição e a
// própria versão de exibição. O commit pode ser abreviado quando a versão só
// expõe um prefixo.
func BinaryIdentity(version string) (canonicalCommit string, displayVersion string) {
	displayVersion = version
	token := commitToken.FindString(version)
	if token == "" {
		return "", displayVersion
	}
	return strings.ToLower(token), displayVersion
}

// normalizeVersion deixa a versão comparável: minúsculas, sem prefixo "v",
// sem sufixo "-dirty" e sem conteúdo entre parênteses.
func normalizeVersion(version string) string {
	value := strings.ToLower(strings.TrimSpace(version))
	value = parenGroup.ReplaceAllString(value, "")
	value = strings.ReplaceAll(value, "-dirty", "")
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "v")
	return strings.TrimSpace(value)
}

func isFullCommit(value string) bool {
	return len(value) == 40 && commitHex.MatchString(value)
}

func sameCommit(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func commitPrefixMatch(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if len(a) < 7 || len(b) < 7 {
		return false
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}
