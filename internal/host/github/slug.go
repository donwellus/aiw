package github

import (
	"net/url"
	"strings"
)

// SlugFromRemote extrai owner/repo de URLs GitHub de remote (HTTPS, SSH e
// scp-like). Rejeita host diferente de github.com e paths que não tenham
// exatamente dois segmentos.
func SlugFromRemote(raw string) (string, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", false
	}
	value = strings.TrimSuffix(value, "/")
	value = strings.TrimSuffix(value, ".git")

	var host, pathPart string
	switch {
	case strings.Contains(value, "://"):
		parsed, err := url.Parse(value)
		if err != nil {
			return "", false
		}
		host = parsed.Hostname()
		pathPart = parsed.Path
	case strings.Contains(value, "@") && strings.Contains(value, ":"):
		rest := value[strings.Index(value, "@")+1:]
		colon := strings.Index(rest, ":")
		if colon < 0 {
			return "", false
		}
		host = rest[:colon]
		pathPart = rest[colon+1:]
	default:
		return "", false
	}
	if !strings.EqualFold(host, "github.com") {
		return "", false
	}
	return cleanSlug(pathPart)
}

// SlugFromPullRequestURL extrai owner/repo de URLs
// https://github.com/owner/repo/pull/<número>.
func SlugFromPullRequestURL(raw string) (string, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", false
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", false
	}
	if !strings.EqualFold(parsed.Hostname(), "github.com") {
		return "", false
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) != 4 || !strings.EqualFold(parts[2], "pull") {
		return "", false
	}
	return cleanSlug(parts[0] + "/" + parts[1])
}

func cleanSlug(pathPart string) (string, bool) {
	parts := strings.Split(strings.Trim(pathPart, "/"), "/")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", false
	}
	return parts[0] + "/" + parts[1], true
}
