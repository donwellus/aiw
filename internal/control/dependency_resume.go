package control

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/state"
)

var errDependencyResumeNotEligible = errors.New("run inelegível para auto-retomada por dependência")

// PreservePausedDependencyBlocked indica se o bloqueio de dependência de um
// TaskRecord paused deve ser preservado pelo Collect: a run correspondente
// ainda existe e está paused, então o sweep de auto-retomada precisa observar
// a transição antes de limpar blocked_by/blocked_reason.
func PreservePausedDependencyBlocked(cfg *config.Config, record state.TaskRecord) bool {
	if cfg == nil || record.Status != "paused" || strings.TrimSpace(record.RunID) == "" {
		return false
	}
	run, err := pipeline.LoadRun(cfg, record.RunID)
	if err != nil || run == nil {
		return false
	}
	return run.Status == "paused"
}

// clearDependencyBlockForResume roda no callback prepare de EnqueueIfIdle,
// sob o lease por run e antes de a operação ficar visível ao executor. Relê
// o record atual e só limpa blocked_by/blocked_reason se ele ainda for o
// mesmo record paused/running id observado e ainda estiver bloqueado pelo
// mesmo conjunto; caso contrário retorna errDependencyResumeNotEligible sem
// gravar nem publicar operação.
func clearDependencyBlockForResume(store *state.Store, record state.TaskRecord, gate runner.DependencyGate) error {
	current, found := store.Get(record.Source, record.ID)
	if !found {
		return errDependencyResumeNotEligible
	}
	if current.Status != "paused" || current.RunID != record.RunID {
		return errDependencyResumeNotEligible
	}
	if !sameDependencyBlockers(current.BlockedBy, record.BlockedBy) {
		return errDependencyResumeNotEligible
	}
	updated := current
	updated.DependsOn = append([]string(nil), gate.DependsOn...)
	updated.BlockedBy = nil
	updated.BlockedReason = ""
	if err := store.Put(updated); err != nil {
		return fmt.Errorf("limpando bloqueio da task %s: %w", record.ID, err)
	}
	return nil
}

func sameDependencyBlockers(a, b []string) bool {
	return slices.Equal(normalizeDependencySet(a), normalizeDependencySet(b))
}

func normalizeDependencySet(values []string) []string {
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			continue
		}
		normalized = append(normalized, value)
	}
	sort.Strings(normalized)
	return slices.Compact(normalized)
}

// EnqueueDependencyResumeRecoveries faz o sweep de auto-retomada de runs paused
// cujo TaskRecord tinha blocked_by não vazio e cuja avaliação atual pelo gate
// único de dependências está desbloqueada. Enfileira no máximo uma operação
// resume por run via EnqueueIfIdle, limpando o bloqueio do record no prepare
// sob o lease da run e emitindo o evento auditável resume.unblocked.
func EnqueueDependencyResumeRecoveries(ctx context.Context, cfg *config.Config, store *state.Store, ops *OperationStore) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if cfg == nil || store == nil || ops == nil {
		return 0, nil
	}
	if pause.Active(cfg.DataDir()) || draining.Active(cfg.DataDir()) {
		return 0, nil
	}
	seen := map[string]bool{}
	enqueued := 0
	for _, record := range state.LatestByID(store.All()) {
		if err := ctx.Err(); err != nil {
			return enqueued, err
		}
		if record.Status != "paused" || strings.TrimSpace(record.RunID) == "" || len(record.BlockedBy) == 0 || seen[record.RunID] {
			continue
		}
		seen[record.RunID] = true
		run, err := pipeline.LoadRun(cfg, record.RunID)
		if err != nil || run == nil || run.Status != "paused" {
			continue
		}
		if fileExists(filepath.Join(cfg.RunsDir(), run.ID, pipeline.PauseMarker)) {
			continue
		}
		gate := runner.EvaluateDependencies(ctx, cfg, store, run)
		if gate.Held || gate.Blocked {
			continue
		}
		op, ok, err := ops.EnqueueIfIdle(ActionResume, run.ID, map[string]any{"dependency_unblocked": true},
			func() error { return clearDependencyBlockForResume(store, record, gate) })
		if err != nil {
			if errors.Is(err, errDependencyResumeNotEligible) {
				continue
			}
			return enqueued, fmt.Errorf("enfileirando auto-retomada por dependência da run %s: %w", run.ID, err)
		}
		if !ok || op == nil {
			continue
		}
		runner.AppendResumeUnblockedEventOnce(cfg, run, record.BlockedBy, gate.DependsOn, op.ID)
		enqueued++
	}
	return enqueued, nil
}
