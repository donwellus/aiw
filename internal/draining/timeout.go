package draining

import "time"

const (
	// OriginFlag identifica um prazo informado explicitamente (flag ou
	// timeout_seconds do MCP).
	OriginFlag = "flag"
	// OriginConfig identifica defaults.drain_timeout.
	OriginConfig = "config"
	// OriginDefault identifica o fallback do caminho (5m no stop/SIGINT,
	// 15m no restart).
	OriginDefault = "default"
)

// ResolveTimeout aplica explícito > config > fallback e devolve a origem.
// explicitSet permite representar um zero explícito (SIGINT --drain-timeout 0).
func ResolveTimeout(explicit time.Duration, explicitSet bool, configured time.Duration, configuredSet bool, fallback time.Duration) (time.Duration, string) {
	switch {
	case explicitSet:
		return explicit, OriginFlag
	case configuredSet:
		return configured, OriginConfig
	default:
		return fallback, OriginDefault
	}
}
