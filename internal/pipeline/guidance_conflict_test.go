package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func installGuidanceConflictResolver(t *testing.T, f *branchSyncFixture, dir string) {
	t.Helper()
	script := filepath.Join(dir, "resolve-guided.sh")
	body := "#!/bin/sh\n" + retryCounterScript(dir, "conflict-engine") + `if [ "$n" -eq 1 ]; then
  printf 'DECISION: CONFLICT\nDETAILS: ambíguo, aguarde orientação\n'
else
  printf 'resolved\n' > conflict.txt
  printf 'DECISION: RESOLVED\nDETAILS: resolvido após orientação\n'
fi
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if f.cfg.Engines == nil {
		f.cfg.Engines = map[string]config.EngineConfig{}
	}
	f.cfg.Engines["guided-resolver"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	if f.cfg.Stages == nil {
		f.cfg.Stages = map[string]config.StageConfig{}
	}
	f.cfg.Stages["correct"] = config.StageConfig{Engine: "guided-resolver"}
}

func TestConflictGuidanceNewAttemptPendingGateAndRoundSeq(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	f.cfg.Delivery.ConflictMaxRounds = 2
	dir := t.TempDir()
	installGuidanceConflictResolver(t, f, dir)
	f.causeConflict(t, "feature\n", "main\n")

	setGuidanceForTest(f.run, "Resolva preservando o comportamento do branch.", 2, 0.1)
	f.pipeline.Telemetry = telemetry.NewRecorder()
	trace := f.pipeline.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.guided-conflict"})
	_, err := f.pipeline.resolveMergeConflict(ctx, f.run, trace, f.wt, prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("primeiro conflito deveria pausar: %v", err)
	}
	if got := retryCounter(dir, "conflict-engine"); got != 1 {
		t.Fatalf("engine chamado %d vez(es), esperado 1", got)
	}
	loaded := f.reload(t)
	if loaded.Conflict == nil || !loaded.Conflict.PendingDecision || loaded.Conflict.Attempts != 1 || loaded.Conflict.RoundSeq != 1 {
		t.Fatalf("estado após CONFLICT = %+v", loaded.Conflict)
	}

	// Mesma evidência e sem nova orientação: não chama o corretor.
	_, err = f.pipeline.resolveMergeConflict(ctx, loaded, trace, f.wt, prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
	if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "aguarda decisão humana") {
		t.Fatalf("gate de pendência = %v", err)
	}
	if got := retryCounter(dir, "conflict-engine"); got != 1 {
		t.Fatalf("engine chamado %d vez(es) no gate, esperado 1", got)
	}

	// Nova orientação substitui o saldo e reabilita uma tentativa; o artefato
	// usa RoundSeq (2) e não Attempts para numerar.
	setGuidanceForTest(loaded, "Nova orientação", 1, 0.1)
	loaded.Conflict.PendingDecision = false
	loaded.Conflict.PendingHead = ""
	loaded.Conflict.PendingBase = ""
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	handled, err := f.pipeline.resolveMergeConflict(ctx, loaded, trace, f.wt, prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
	if err != nil || !handled {
		t.Fatalf("segunda tentativa = %v, %v", handled, err)
	}
	if got := retryCounter(dir, "conflict-engine"); got != 2 {
		t.Fatalf("engine chamado %d vez(es), esperado 2", got)
	}
	loaded = f.reload(t)
	if loaded.Conflict.Attempts != 0 || loaded.Conflict.LifetimeAttempts != 2 || loaded.Conflict.CumulativeAttempts() != 2 || loaded.Conflict.RoundSeq != 2 {
		t.Fatalf("contadores após reset = %+v", loaded.Conflict)
	}
	for _, name := range []string{"conflict-round-1.md", "conflict-round-2.md"} {
		if _, err := os.Stat(filepath.Join(f.run.Worktree, ".aiw-run", name)); err != nil {
			t.Fatalf("%s ausente: %v", name, err)
		}
	}
	resets := 0
	for _, event := range readEvents(t, f.cfg, f.run.ID) {
		if event["name"] == ConflictEventAttemptsReset {
			resets++
			if event["reason"] != ConflictResetReasonResolvedPushed {
				t.Fatalf("motivo de reset = %v", event["reason"])
			}
			for _, key := range []string{"base", "head", "round_seq", "attempts_before", "lifetime_attempts"} {
				if _, ok := event[key]; !ok {
					t.Fatalf("evento de reset sem %s: %+v", key, event)
				}
			}
		}
	}
	if resets != 1 {
		t.Fatalf("eventos conflict.attempts.reset = %d, esperado 1", resets)
	}

	// Saldo esgotado (base 1, liberadas 1, usadas 1) volta ao limite sem engine.
	loaded = f.reload(t)
	_, err = f.pipeline.resolveMergeConflict(ctx, loaded, trace, f.wt, prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
	if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "conflito de merge excedeu 2 rodada(s)") {
		t.Fatalf("limite guiado = %v", err)
	}
	for _, want := range []string{"liberadas=1", "usadas=1", "restantes=0", "conflict.txt"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("limite sem %q: %v", want, err)
		}
	}
	if got := retryCounter(dir, "conflict-engine"); got != 2 {
		t.Fatalf("engine chamado %d vez(es) com saldo esgotado, esperado 2", got)
	}
	artifact, err := os.ReadFile(filepath.Join(f.run.Worktree, ".aiw-run", "conflict-limit.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(artifact), "liberadas=1") || !strings.Contains(string(artifact), "Custo desde a orientação") {
		t.Fatalf("artefato de limite sem resumo:\n%s", artifact)
	}
}

func TestConflictCallerRoundSeqStartsAtOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name string
		act  func(t *testing.T, f *branchSyncFixture) error
	}{
		{"base sync", func(t *testing.T, f *branchSyncFixture) error {
			trace := f.pipeline.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.base-sync-conflict"})
			return f.pipeline.syncBaseWorktree(ctx, f.run, trace, Options{SyncBase: true}, 0, true)
		}},
		{"branch sync", func(t *testing.T, f *branchSyncFixture) error {
			_, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
			return err
		}},
		{"delivery local", func(t *testing.T, f *branchSyncFixture) error {
			trace := f.pipeline.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.local-conflict"})
			_, err := f.pipeline.prepareLocalDelivery(ctx, f.run, trace, "main", 0)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBranchSyncFixture(t, func(repo string) {
				writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
			})
			installConflictResolver(t, f, "conflict.txt", "resolved\n")
			f.causeConflict(t, "feature\n", "main\n")
			f.pipeline.Telemetry = telemetry.NewRecorder()
			if err := tc.act(t, f); err != nil {
				t.Fatalf("ação: %v", err)
			}
			dir := filepath.Join(f.run.Worktree, ".aiw-run")
			if _, err := os.Stat(filepath.Join(dir, "conflict-round-1.md")); err != nil {
				t.Fatalf("conflict-round-1.md ausente: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "conflict-round-2.md")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("conflict-round-2.md não deveria existir: %v", err)
			}
		})
	}
}

func TestConflictRoundSeqLegacyFallback(t *testing.T) {
	t.Parallel()
	f := newBranchSyncFixture(t, nil)
	runDir := filepath.Join(f.run.Worktree, ".aiw-run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"conflict-round-1.md", "conflict-round-2.md"} {
		if err := os.WriteFile(filepath.Join(runDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	state := &ConflictState{Attempts: 1}
	if got := f.pipeline.conflictNextRoundSeq(f.run, state); got != 3 {
		t.Fatalf("seq legada = %d, esperado 3", got)
	}
	state.RoundSeq = 4
	if got := f.pipeline.conflictNextRoundSeq(f.run, state); got != 5 {
		t.Fatalf("seq com RoundSeq = %d, esperado 5", got)
	}
}
