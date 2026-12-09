package cli

import (
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
)

func TestDrainTimeoutSummary(t *testing.T) {
	if got := drainTimeoutSummary(nil); got != "defaults.drain_timeout: 5m0s (default; restart 15m)" {
		t.Fatalf("nil: %q", got)
	}
	if got := drainTimeoutSummary(&config.Config{}); got != "defaults.drain_timeout: 5m0s (default; restart 15m)" {
		t.Fatalf("ausente: %q", got)
	}
	value := config.Duration(10 * time.Minute)
	cfg := &config.Config{Defaults: config.Defaults{DrainTimeout: &value}}
	if got := drainTimeoutSummary(cfg); got != "defaults.drain_timeout: 10m0s (config)" {
		t.Fatalf("config: %q", got)
	}
}
