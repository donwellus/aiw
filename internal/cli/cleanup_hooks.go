package cli

import (
	"context"
	"fmt"
	"os"

	"github.com/donwellus/aiw/internal/cleanup"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/state"
)

// cleanupOnSuccess é a seam de teste para simular falha do cleanup sem alterar
// o fluxo principal.
var cleanupOnSuccess = cleanup.OnSuccess

// cleanupAfterSuccess dispara a limpeza da run depois que o claim já foi
// liberado e o TaskRecord foi gravado. Erros são logados e ignorados: nunca
// mudam o exit code nem o status da run.
func cleanupAfterSuccess(ctx context.Context, cfg *config.Config, store *state.Store, runID string) {
	if cfg == nil || runID == "" || !cfg.Cleanup.Enabled || !cfg.Cleanup.OnSuccessEnabled() {
		return
	}
	if _, err := cleanupOnSuccess(ctx, cfg, store, runID, cleanup.PersistedState(cfg)); err != nil {
		fmt.Fprintf(os.Stderr, "cleanup: %v\n", err)
	}
}

// cleanupSucceededOutcomes limpa, após o pool terminar, somente outcomes
// succeeded. Durante drain/pausa a varredura posterior serve de retry.
func cleanupSucceededOutcomes(ctx context.Context, cfg *config.Config, store *state.Store, outcomes []runner.Outcome) {
	if cfg == nil || !cfg.Cleanup.Enabled || !cfg.Cleanup.OnSuccessEnabled() || ctx.Err() != nil {
		return
	}
	if blocked, _ := cleanup.PersistedState(cfg).Blocked(); blocked {
		return
	}
	for _, outcome := range outcomes {
		if outcome.Status != "succeeded" || outcome.RunID == "" {
			continue
		}
		cleanupAfterSuccess(ctx, cfg, store, outcome.RunID)
	}
}
