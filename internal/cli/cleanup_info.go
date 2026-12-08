package cli

import (
	"fmt"
	"io"
	"time"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/config"
)

// formatCleanupInterval mantém a saída curta (10m em vez de 10m0s) sem perder
// precisão para intervalos arbitrários.
func formatCleanupInterval(value time.Duration) string {
	if value == 0 {
		return "0"
	}
	if value%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(value/time.Minute))
	}
	return value.String()
}

// cleanupConfigSummary descreve a config efetiva de cleanup.
func cleanupConfigSummary(cfg *config.Config) string {
	if cfg == nil {
		return "cleanup: disabled"
	}
	return fmt.Sprintf(
		"cleanup: enabled=%t on_success=%t interval=%s keep_branches=%t force=%t",
		cfg.Cleanup.Enabled,
		cfg.Cleanup.OnSuccessEnabled(),
		formatCleanupInterval(cfg.Cleanup.IntervalValue()),
		cfg.Cleanup.KeepBranches,
		cfg.Cleanup.Force,
	)
}

// cleanupLastSummary descreve o último resultado persistido, tolerando
// ausência/JSON inválido como "nenhum".
func cleanupLastSummary(cfg *config.Config) string {
	record, ok := clean.ReadRecord(cfg)
	if !ok {
		return "cleanup último: nenhum"
	}
	return fmt.Sprintf(
		"cleanup último: %s trigger=%s dry_run=%t worktrees=%d branches=%d skipped=%d erros=%d",
		record.UpdatedAt.Format(time.RFC3339),
		record.Trigger,
		record.DryRun,
		record.Summary.WorktreesRemoved,
		record.Summary.BranchesDeleted,
		record.Summary.WorktreesSkipped+record.Summary.BranchesSkipped,
		record.Summary.Errors,
	)
}

// printCleanupStatus imprime config e último resultado. Usado por `aiw status`
// inclusive quando não há tarefas ativas.
func printCleanupStatus(out io.Writer, cfg *config.Config) {
	fmt.Fprintln(out, cleanupConfigSummary(cfg))
	fmt.Fprintln(out, cleanupLastSummary(cfg))
}
