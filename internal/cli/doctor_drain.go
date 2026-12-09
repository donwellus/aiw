package cli

import (
	"fmt"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/daemonrestart"
	"github.com/donwellus/aiw/internal/daemonstop"
)

// drainTimeoutSummary descreve o prazo efetivo de drain e sua origem. Sem o
// campo, explicita os dois defaults (stop/SIGINT 5m, restart 15m).
func drainTimeoutSummary(cfg *config.Config) string {
	if cfg != nil {
		if value, ok := cfg.Defaults.DrainTimeoutValue(); ok {
			return fmt.Sprintf("defaults.drain_timeout: %s (config)", value)
		}
	}
	return fmt.Sprintf("defaults.drain_timeout: %s (default; restart %s)",
		daemonstop.DefaultTimeout, formatCleanupInterval(daemonrestart.DefaultTimeout))
}
