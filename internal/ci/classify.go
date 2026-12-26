package ci

import (
	"fmt"
	"strings"
)

func classifyError(stderr string, exitCode int) error {
	msg := strings.TrimSpace(stderr)
	lower := strings.ToLower(msg)
	permanent := []string{
		"bad credentials",
		"authentication",
		"gh auth login",
		"http 401",
		"http 403",
		"status code 401",
		"status code 403",
		"not found",
		"http 404",
		"status code 404",
		// logs de job expirados no GitHub
		"http 410",
		"status code 410",
		"invalid argument",
		"unknown flag",
		"no such run",
		"could not resolve to a run",
	}
	for _, pattern := range permanent {
		if strings.Contains(lower, pattern) {
			return fmt.Errorf("%w: %s", ErrPermanent, msg)
		}
	}
	transient := []string{
		"still in progress",
		"still running",
		"has not completed",
		"logs will be available",
		"not yet available",
		"i/o timeout",
		"connection reset",
		"connection refused",
		"no such host",
		"tls handshake",
		"unexpected eof",
		"http 429",
		"http 500",
		"http 502",
		"http 503",
		"http 504",
		"rate limit",
		"timeout",
	}
	for _, pattern := range transient {
		if strings.Contains(lower, pattern) {
			return fmt.Errorf("%w: %s", ErrTransient, msg)
		}
	}
	if msg == "" {
		return fmt.Errorf("%w: erro desconhecido (exit %d)", ErrTransient, exitCode)
	}
	return fmt.Errorf("%w: %s", ErrTransient, msg)
}
