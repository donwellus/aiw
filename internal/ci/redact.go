package ci

import (
	"regexp"
	"unicode/utf8"
)

var redactPatterns = []struct {
	re          *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`github_pat_[A-Za-z0-9_]+`), "<redacted>"},
	{regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]+`), "<redacted>"},
	{regexp.MustCompile(`ghp_[A-Za-z0-9]+`), "<redacted>"},
	{regexp.MustCompile(`sk-[A-Za-z0-9_\-]+`), "<redacted>"},
	{regexp.MustCompile(`AKIA[0-9A-Z]{16}`), "<redacted>"},
	{regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._\-]+`), "${1}<redacted>"},
	{regexp.MustCompile(`(?i)(Authorization:\s*)\S.*`), "${1}<redacted>"},
	{regexp.MustCompile(`(?i)\b(api[_-]?key|secret|token|password)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`), "${1}${2}<redacted>"},
}

func RedactSecrets(value string) string {
	for _, pattern := range redactPatterns {
		value = pattern.re.ReplaceAllString(value, pattern.replacement)
	}
	return value
}

const truncationSuffix = "\n...(truncado)\n"

func TruncateLog(value string, max int) (log string, truncated bool, originalBytes int) {
	if max <= 0 {
		max = DefaultMaxLogBytes
	}
	originalBytes = len(value)
	if len(value) <= max {
		return value, false, originalBytes
	}
	cut := max
	if cut > len(truncationSuffix)+1 {
		cut -= len(truncationSuffix)
	}
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	if cut >= len(truncationSuffix)+1 {
		return value[:cut] + truncationSuffix, true, originalBytes
	}
	return value[:cut], true, originalBytes
}
