package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func installCycleConflictResolver(t *testing.T, f *branchSyncFixture, dir, counter string) {
	t.Helper()
	script := filepath.Join(dir, "cycle-resolver.sh")
	body := "#!/bin/sh\n" + retryCounterScript(dir, counter) + `printf 'resolved\n' > conflict.txt
printf 'DECISION: RESOLVED\nDETAILS: resolvido\n'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if f.cfg.Engines == nil {
		f.cfg.Engines = map[string]config.EngineConfig{}
	}
	f.cfg.Engines["cycle-resolver"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	if f.cfg.Stages == nil {
		f.cfg.Stages = map[string]config.StageConfig{}
	}
	f.cfg.Stages["correct"] = config.StageConfig{Engine: "cycle-resolver"}
}

func conflictResetEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "events.jsonl"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatalf("lendo eventos: %v", err)
	}
	var out []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("evento inválido %q: %v", line, err)
		}
		if event["name"] == ConflictEventAttemptsReset {
			out = append(out, event)
		}
	}
	return out
}

// advanceOriginMain publica um novo commit em main pelo bare remote, sem tocar
// no clone principal (que contém o worktree aninhado em .aiw/worktrees).
func (f *branchSyncFixture) advanceOriginMain(t *testing.T, file, content string) string {
	t.Helper()
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	runGitTest(t, dir, "clone", "--branch", "main", f.origin, work)
	runGitTest(t, work, "config", "user.email", "test@example.com")
	runGitTest(t, work, "config", "user.name", "Test")
	writeBranchSyncFile(t, filepath.Join(work, file), content)
	commitAllTest(t, work, "main: "+file)
	runGitTest(t, work, "push", "origin", "main")
	return strings.TrimSpace(runGitTest(t, work, "rev-parse", "HEAD"))
}

func (f *branchSyncFixture) startConflict(t *testing.T, label string) string {
	t.Helper()
	writeBranchSyncFile(t, filepath.Join(f.wt.Path, "conflict.txt"), "feature-"+label+"\n")
	commitAllTest(t, f.wt.Path, "feature "+label)
	return f.advanceOriginMain(t, "conflict.txt", "main-"+label+"\n")
}

func (f *branchSyncFixture) resolveWithRun(t *testing.T, run *RunState) (bool, error) {
	t.Helper()
	ctx := context.Background()
	if f.pipeline.Telemetry == nil {
		f.pipeline.Telemetry = telemetry.NewRecorder()
	}
	trace := f.pipeline.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.cycle-conflict"})
	return f.pipeline.resolveMergeConflict(ctx, run, trace, f.wt, prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
}

func TestConflictResolvedPushResetsCycleAndThirdConflictCallsResolver(t *testing.T) {
	t.Parallel()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	f.cfg.Delivery.ConflictMaxRounds = 2
	dir := t.TempDir()
	installCycleConflictResolver(t, f, dir, "cycle-engine")

	for round := 1; round <= 2; round++ {
		f.startConflict(t, string(rune('a'+round)))
		handled, err := f.resolveWithRun(t, f.run)
		if err != nil || !handled {
			t.Fatalf("resolução %d = %v, %v", round, handled, err)
		}
		loaded := f.reload(t)
		if loaded.Conflict == nil ||
			loaded.Conflict.Attempts != 0 ||
			loaded.Conflict.LifetimeAttempts != round ||
			loaded.Conflict.CumulativeAttempts() != round ||
			loaded.Conflict.RoundSeq != round {
			t.Fatalf("estado após resolução %d = %+v", round, loaded.Conflict)
		}
		events := conflictResetEvents(t, f.cfg, f.run.ID)
		if len(events) != round {
			t.Fatalf("eventos de reset após rodada %d = %d", round, len(events))
		}
		last := events[len(events)-1]
		if last["reason"] != ConflictResetReasonResolvedPushed {
			t.Fatalf("motivo = %v", last["reason"])
		}
		for _, key := range []string{"base", "head", "round_seq", "attempts_before", "lifetime_attempts"} {
			if _, ok := last[key]; !ok {
				t.Fatalf("evento sem %s: %+v", key, last)
			}
		}
		f.run = loaded
	}

	if got := retryCounter(dir, "cycle-engine"); got != 2 {
		t.Fatalf("engine chamado %d vez(es), esperado 2", got)
	}

	// Terceiro conflito: limite configurado é 2, mas o ciclo atual está zerado.
	f.startConflict(t, "limit")
	handled, err := f.resolveWithRun(t, f.run)
	if err != nil || !handled {
		t.Fatalf("terceiro conflito = %v, %v", handled, err)
	}
	if got := retryCounter(dir, "cycle-engine"); got != 3 {
		t.Fatalf("engine chamado %d vez(es), esperado 3", got)
	}
	loaded := f.reload(t)
	if loaded.Conflict.Attempts != 0 || loaded.Conflict.LifetimeAttempts != 3 || loaded.Conflict.RoundSeq != 3 {
		t.Fatalf("estado após terceiro conflito = %+v", loaded.Conflict)
	}
	for _, name := range []string{"conflict-round-1.md", "conflict-round-2.md", "conflict-round-3.md"} {
		if _, err := os.Stat(filepath.Join(f.run.Worktree, ".aiw-run", name)); err != nil {
			t.Fatalf("%s ausente: %v", name, err)
		}
	}
	for _, event := range readEvents(t, f.cfg, f.run.ID) {
		if event["name"] == "conflict.limit" {
			t.Fatalf("conflict.limit inesperado: %+v", event)
		}
	}
}

func TestConflictValidationFailureDoesNotResetCycleAttempts(t *testing.T) {
	t.Parallel()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	f.cfg.Delivery.ConflictMaxRounds = 2
	f.cfg.Codebase.TestCommands = []string{"false"}
	dir := t.TempDir()
	installCycleConflictResolver(t, f, dir, "cycle-engine")

	for round := 1; round <= 2; round++ {
		f.startConflict(t, string(rune('a'+round)))
		_, err := f.resolveWithRun(t, f.run)
		if !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("falha de validação %d = %v", round, err)
		}
		loaded := f.reload(t)
		if loaded.Conflict.Attempts != round || loaded.Conflict.LifetimeAttempts != round {
			t.Fatalf("contadores após falha %d = %+v", round, loaded.Conflict)
		}
		if events := conflictResetEvents(t, f.cfg, f.run.ID); len(events) != 0 {
			t.Fatalf("reset inesperado em falha de validação: %+v", events)
		}
		f.run = loaded
	}

	f.startConflict(t, "limit")
	_, err := f.resolveWithRun(t, f.run)
	if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "conflito de merge excedeu 2 rodada(s)") {
		t.Fatalf("limite = %v", err)
	}
	if got := retryCounter(dir, "cycle-engine"); got != 2 {
		t.Fatalf("engine chamado %d vez(es), esperado 2", got)
	}
	if events := conflictResetEvents(t, f.cfg, f.run.ID); len(events) != 0 {
		t.Fatalf("reset inesperado: %+v", events)
	}
	artifact, err := os.ReadFile(filepath.Join(f.run.Worktree, ".aiw-run", "conflict-limit.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(artifact), "conflito de merge excedeu") {
		t.Fatalf("artefato de limite:\n%s", artifact)
	}
}

func TestConflictCycleBaseCommitRecordsIntegratedBase(t *testing.T) {
	t.Parallel()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	dir := t.TempDir()
	installCycleConflictResolver(t, f, dir, "cycle-engine")
	baseSHA := f.startConflict(t, "a")
	handled, err := f.resolveWithRun(t, f.run)
	if err != nil || !handled {
		t.Fatalf("resolve = %v, %v", handled, err)
	}
	loaded := f.reload(t)
	if loaded.Conflict.CycleBaseCommit != baseSHA {
		t.Fatalf("CycleBaseCommit = %q, esperado %q", loaded.Conflict.CycleBaseCommit, baseSHA)
	}
	if loaded.Conflict.Attempts != 0 || loaded.Conflict.RoundSeq != 1 {
		t.Fatalf("estado pós-reset = %+v", loaded.Conflict)
	}
}

func TestConflictLegacyAttemptsStateCompatibility(t *testing.T) {
	t.Parallel()
	f := newBranchSyncFixture(t, nil)
	f.run.Conflict = &ConflictState{Attempts: 2}
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"attempts": 2`) || strings.Contains(string(raw), "lifetime_attempts") {
		t.Fatalf("run.json legado inesperado: %s", raw)
	}
	loaded := f.reload(t)
	if loaded.Conflict == nil || loaded.Conflict.Attempts != 2 || loaded.Conflict.LifetimeAttempts != 0 || loaded.Conflict.CumulativeAttempts() != 2 {
		t.Fatalf("leitura legada = %+v", loaded.Conflict)
	}
	if !conflictLimitReached(loaded, loaded.Conflict, 2) || conflictLimitReached(loaded, loaded.Conflict, 3) {
		t.Fatal("limite configurado sobre run legada divergente")
	}
	loaded.Guidance = &GuidanceState{History: []GuidanceEntry{{ConflictBase: 1, ConflictReleased: 1}}}
	if !conflictLimitReached(loaded, loaded.Conflict, 3) {
		t.Fatal("limite guiado sobre run legada deveria estar atingido")
	}
	summary := BuildGuidanceSummary(loaded)
	if summary == nil || summary.Conflict == nil || summary.Conflict.Used != 1 || summary.Conflict.Remaining != 0 {
		t.Fatalf("resumo guiado legado = %+v", summary)
	}
	if !f.pipeline.resetConflictAttempts(loaded, loaded.Conflict, ConflictResetReasonResolvedPushed, "base", "head") {
		t.Fatal("reset legado deveria ocorrer")
	}
	if loaded.Conflict.Attempts != 0 || loaded.Conflict.LifetimeAttempts != 2 || loaded.Conflict.CumulativeAttempts() != 2 {
		t.Fatalf("estado após reset legado = %+v", loaded.Conflict)
	}
}

func TestConflictResetHelperIsIdempotentAndPreservesRoundSeq(t *testing.T) {
	t.Parallel()
	f := newBranchSyncFixture(t, nil)
	state := &ConflictState{Attempts: 1, LifetimeAttempts: 4, RoundSeq: 5}
	if !f.pipeline.resetConflictAttempts(f.run, state, ConflictResetReasonExternalBaseResolved, "base1", "head1") {
		t.Fatal("primeiro reset deveria ocorrer")
	}
	if state.Attempts != 0 || state.LifetimeAttempts != 4 || state.RoundSeq != 5 {
		t.Fatalf("estado após reset = %+v", state)
	}
	state.Attempts = 1
	if f.pipeline.resetConflictAttempts(f.run, state, ConflictResetReasonExternalBaseResolved, "base1", "head1") {
		t.Fatal("mesmo par (head, base) não deveria rezerar")
	}
	if state.Attempts != 1 || state.RoundSeq != 5 {
		t.Fatalf("estado após reset repetido = %+v", state)
	}
	events := conflictResetEvents(t, f.cfg, f.run.ID)
	if len(events) != 1 {
		t.Fatalf("eventos de reset = %d, esperado 1", len(events))
	}
}

func TestConflictEarlyFailureAndCleanMergeClearPreviousCycleBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("falha precoce no fetch", func(t *testing.T) {
		f := newBranchSyncFixture(t, nil)
		oldBase := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "HEAD"))
		f.run.Conflict = &ConflictState{
			Attempts:         0,
			LifetimeAttempts: 1,
			RoundSeq:         1,
			CycleBaseCommit:  oldBase,
			LastResetHead:    "prev-head",
			LastResetBase:    oldBase,
		}
		f.run.CodebaseRemote = "remote-inexistente"
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		_, err := f.resolveWithRun(t, f.run)
		if !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("erro = %v", err)
		}
		loaded := f.reload(t)
		if loaded.Conflict.Attempts != 1 || loaded.Conflict.LifetimeAttempts != 2 || loaded.Conflict.CycleBaseCommit != "" || loaded.Conflict.Status != "paused" {
			t.Fatalf("estado após falha de fetch = %+v", loaded.Conflict)
		}
		if events := conflictResetEvents(t, f.cfg, f.run.ID); len(events) != 0 {
			t.Fatalf("reset inesperado: %+v", events)
		}
		h := f.advanceOriginMain(t, "later.txt", "later\n")
		runGitTest(t, f.wt.Path, "fetch", "origin", "main")
		wt := &worktree.Worktree{Repo: f.cfg.Root, Path: f.wt.Path, Branch: f.wt.Branch, BaseCommit: f.run.BaseCommit, Remote: "origin"}
		if ancestor, aerr := wt.IsAncestor(ctx, oldBase, h); aerr != nil || !ancestor {
			t.Fatalf("precondição IsAncestor(%s, %s) = %v, %v", oldBase, h, ancestor, aerr)
		}
		if f.pipeline.maybeResetConflictForExternalHead(ctx, loaded, wt, h) {
			t.Fatal("base antiga não deveria disparar reset após falha precoce")
		}
		if loaded.Conflict.Attempts != 1 || loaded.Conflict.LifetimeAttempts != 2 {
			t.Fatalf("estado alterado por reset indevido = %+v", loaded.Conflict)
		}
		if events := conflictResetEvents(t, f.cfg, f.run.ID); len(events) != 0 {
			t.Fatalf("reset inesperado após observação: %+v", events)
		}
	})

	t.Run("merge limpo seguido de falha de validação", func(t *testing.T) {
		f := newBranchSyncFixture(t, nil)
		oldBase := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "HEAD"))
		f.run.Conflict = &ConflictState{
			Attempts:         0,
			LifetimeAttempts: 1,
			RoundSeq:         1,
			CycleBaseCommit:  oldBase,
			LastResetHead:    "prev-head",
			LastResetBase:    oldBase,
		}
		f.cfg.Codebase.TestCommands = []string{"false"}
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		advanced := f.advanceOriginMain(t, "new-file.txt", "new\n")
		runGitTest(t, f.wt.Path, "fetch", "origin", "main")
		_, err := f.resolveWithRun(t, f.run)
		if !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("erro = %v", err)
		}
		loaded := f.reload(t)
		if loaded.Conflict.Attempts != 1 || loaded.Conflict.LifetimeAttempts != 2 || loaded.Conflict.CycleBaseCommit != "" {
			t.Fatalf("estado após merge limpo/falha = %+v", loaded.Conflict)
		}
		if events := conflictResetEvents(t, f.cfg, f.run.ID); len(events) != 0 {
			t.Fatalf("reset inesperado: %+v", events)
		}
		wt := &worktree.Worktree{Repo: f.cfg.Root, Path: f.wt.Path, Branch: f.wt.Branch, BaseCommit: f.run.BaseCommit, Remote: "origin"}
		if ancestor, aerr := wt.IsAncestor(ctx, oldBase, advanced); aerr != nil || !ancestor {
			t.Fatalf("precondição IsAncestor(%s, %s) = %v, %v", oldBase, advanced, ancestor, aerr)
		}
		if f.pipeline.maybeResetConflictForExternalHead(ctx, loaded, wt, advanced) {
			t.Fatal("merge limpo não deveria registrar base de ciclo")
		}
		if loaded.Conflict.Attempts != 1 || loaded.Conflict.LifetimeAttempts != 2 {
			t.Fatalf("estado alterado = %+v", loaded.Conflict)
		}
		if events := conflictResetEvents(t, f.cfg, f.run.ID); len(events) != 0 {
			t.Fatalf("reset inesperado após observação: %+v", events)
		}
	})
}
