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
	"github.com/donwellus/aiw/internal/worktree"
)

func (f *externalSyncFixture) advanceBase(file, content string) string {
	f.t.Helper()
	repo := f.cfg.ResolvePath(f.cfg.Codebase.Path)
	writeTestFile(f.t, filepath.Join(repo, file), content)
	runTestGit(f.t, repo, "add", "-A")
	runTestGit(f.t, repo, "commit", "-m", "base: "+file)
	runTestGit(f.t, repo, "push", "origin", "main")
	return strings.TrimSpace(runTestGit(f.t, repo, "rev-parse", "HEAD"))
}

func (f *externalSyncFixture) mergeBaseIntoExternal() string {
	f.t.Helper()
	runTestGit(f.t, f.extDir, "fetch", "origin", "main")
	runTestGit(f.t, f.extDir, "merge", "--no-edit", "origin/main")
	head := strings.TrimSpace(runTestGit(f.t, f.extDir, "rev-parse", "HEAD"))
	runTestGit(f.t, f.extDir, "push", "origin", f.run.Branch)
	return head
}

func installExternalResetResolver(t *testing.T, f *externalSyncFixture, dir string) {
	t.Helper()
	script := filepath.Join(dir, "resolve-ext.sh")
	body := "#!/bin/sh\n" + retryCounterScript(dir, "ext-resolver") + `printf 'resolved\n' > conflict.txt
printf 'DECISION: RESOLVED\nDETAILS: resolvido\n'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if f.cfg.Engines == nil {
		f.cfg.Engines = map[string]config.EngineConfig{}
	}
	f.cfg.Engines["ext-resolver"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	if f.cfg.Stages == nil {
		f.cfg.Stages = map[string]config.StageConfig{}
	}
	f.cfg.Stages["correct"] = config.StageConfig{Engine: "ext-resolver"}
}

func seedConflictAtLimit(f *externalSyncFixture, base string) {
	// Garante que o estado persistido use o objeto run atualizado do fixture.
	f.run.Conflict = &ConflictState{
		Attempts:         2,
		LifetimeAttempts: 2,
		RoundSeq:         2,
		BaseRef:          "main",
		CycleBaseCommit:  base,
		Status:           "paused",
	}
	if err := SaveRun(f.cfg, f.run); err != nil {
		f.t.Fatal(err)
	}
}

func TestExternalCommitContainingCycleBaseResetsAndAllowsNewConflict(t *testing.T) {
	ctx := context.Background()
	f := newExternalSyncFixture(t, "run-ext-reset", "manual")
	base := f.advanceBase("base.txt", "base\n")
	seedConflictAtLimit(f, base)
	head := f.mergeBaseIntoExternal()

	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.ext-reset"})
	outcome, err := f.p.absorbExternalHead(ctx, f.run, trace, externalSyncResume, f.wt)
	if err != nil || !outcome.Absorbed {
		t.Fatalf("absorção = %+v, %v", outcome, err)
	}
	loaded := f.reload()
	if loaded.Conflict == nil || loaded.Conflict.Attempts != 0 || loaded.Conflict.LifetimeAttempts != 2 || loaded.Conflict.RoundSeq != 2 {
		t.Fatalf("estado após absorção = %+v", loaded.Conflict)
	}
	events := conflictResetEvents(t, f.cfg, f.run.ID)
	if len(events) != 1 {
		t.Fatalf("eventos de reset = %d, esperado 1", len(events))
	}
	event := events[0]
	if event["reason"] != ConflictResetReasonExternalBaseResolved ||
		event["base"] != base || event["head"] != head ||
		event["round_seq"] != float64(2) || event["attempts_before"] != float64(2) {
		t.Fatalf("evento de reset = %+v", event)
	}

	// Mesmo par (head, base) com nova tentativa não reemite nem zera.
	loaded.Conflict.Attempts = 1
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	wt := &worktree.Worktree{Repo: loaded.Repo, Path: loaded.Worktree, Branch: loaded.Branch, BaseCommit: loaded.BaseCommit, Remote: remoteEfetivo(loaded)}
	if f.p.maybeResetConflictForExternalHead(ctx, loaded, wt, head) {
		t.Fatal("mesmo par (head, base) não deveria reemitir reset")
	}
	if loaded.Conflict.Attempts != 1 {
		t.Fatalf("Attempts alterado no par repetido = %+v", loaded.Conflict)
	}
	if got := len(conflictResetEvents(t, f.cfg, f.run.ID)); got != 1 {
		t.Fatalf("eventos após par repetido = %d, esperado 1", got)
	}

	// Novo conflito após o reset chama o corretor.
	loaded.Conflict.Attempts = 0
	loaded.Conflict.LifetimeAttempts = 2
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	installExternalResetResolver(t, f, dir)
	writeTestFile(t, filepath.Join(f.wt.Path, "conflict.txt"), "feature\n")
	runTestGit(t, f.wt.Path, "add", "-A")
	runTestGit(t, f.wt.Path, "commit", "-m", "feature conflict")
	f.advanceBase("conflict.txt", "main\n")
	handled, err := f.p.resolveMergeConflict(ctx, loaded, trace, f.wt, prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
	if err != nil || !handled {
		t.Fatalf("novo conflito = %v, %v", handled, err)
	}
	if got := retryCounter(dir, "ext-resolver"); got != 1 {
		t.Fatalf("resolvedor chamado %d vez(es), esperado 1", got)
	}
}

func TestExternalCommitWithoutCycleBaseDoesNotReset(t *testing.T) {
	ctx := context.Background()
	f := newExternalSyncFixture(t, "run-ext-nobase", "manual")
	base := f.advanceBase("base.txt", "base\n")
	seedConflictAtLimit(f, base)
	f.externalCommit("external.txt", "external\n")

	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.ext-nobase"})
	if _, err := f.p.absorbExternalHead(ctx, f.run, trace, externalSyncResume, f.wt); err != nil {
		t.Fatalf("absorção: %v", err)
	}
	loaded := f.reload()
	if loaded.Conflict.Attempts != 2 || loaded.Conflict.LifetimeAttempts != 2 {
		t.Fatalf("estado não deveria resetar = %+v", loaded.Conflict)
	}
	if events := conflictResetEvents(t, f.cfg, f.run.ID); len(events) != 0 {
		t.Fatalf("reset inesperado: %+v", events)
	}
	dir := t.TempDir()
	installExternalResetResolver(t, f, dir)
	_, err := f.p.resolveMergeConflict(ctx, loaded, trace, f.wt, prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
	if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "conflito de merge excedeu 2 rodada(s)") {
		t.Fatalf("limite = %v", err)
	}
	if got := retryCounter(dir, "ext-resolver"); got != 0 {
		t.Fatalf("resolvedor chamado %d vez(es), esperado 0", got)
	}
}

func TestExternalMergeAbsorptionWithoutRemoteCycleBaseDoesNotReset(t *testing.T) {
	ctx := context.Background()
	f := newExternalSyncFixture(t, "run-ext-merge-local-merge", "manual")
	base := f.advanceBase("base.txt", "base\n")
	seedConflictAtLimit(f, base)

	// Deixa no branch local um merge commit não publicado que já contém a base
	// conflitante (equivalente a uma resolução que falhou após CommitMerge).
	runTestGit(t, f.wt.Path, "fetch", "origin", "main")
	f.localCommit("local.txt", "local\n")
	runTestGit(t, f.wt.Path, "merge", "--no-edit", "origin/main")
	localMerge := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD"))
	if ancestor, err := f.wt.IsAncestor(ctx, base, localMerge); err != nil || !ancestor {
		t.Fatalf("precondição: merge local deve conter a base (%v, %v)", ancestor, err)
	}

	// Commit externo não contém a base; a absorção por merge gera um newHead que
	// contém a base apenas via histórico local.
	remoteHead := f.externalCommit("external.txt", "external\n")
	runTestGit(t, f.wt.Path, "fetch", "origin", f.run.Branch)
	if ancestor, err := f.wt.IsAncestor(ctx, base, remoteHead); err != nil || ancestor {
		t.Fatalf("precondição: commit externo não pode conter a base (%v, %v)", ancestor, err)
	}

	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.ext-merge-local-merge"})
	outcome, err := f.p.absorbExternalHead(ctx, f.run, trace, externalSyncResume, f.wt)
	if err != nil || !outcome.Absorbed {
		t.Fatalf("absorção = %+v, %v", outcome, err)
	}
	if outcome.Strategy != externalSyncStrategyMerge {
		t.Fatalf("estratégia = %q, esperado %q", outcome.Strategy, externalSyncStrategyMerge)
	}
	newHead := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD"))
	if ancestor, err := f.wt.IsAncestor(ctx, base, newHead); err != nil || !ancestor {
		t.Fatalf("precondição: newHead absorvido deve conter a base (%v, %v)", ancestor, err)
	}
	loaded := f.reload()
	if loaded.Conflict.Attempts != 2 || loaded.Conflict.LifetimeAttempts != 2 {
		t.Fatalf("estado não deveria resetar = %+v", loaded.Conflict)
	}
	if events := conflictResetEvents(t, f.cfg, f.run.ID); len(events) != 0 {
		t.Fatalf("reset inesperado: %+v", events)
	}
}

func TestBaseAdvanceOnlyDoesNotResetConflictCycle(t *testing.T) {
	ctx := context.Background()
	f := newExternalSyncFixture(t, "run-ext-baseonly", "manual")
	base := f.advanceBase("base.txt", "base1\n")
	seedConflictAtLimit(f, base)
	f.advanceBase("base2.txt", "base2\n")

	localHead, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	loaded := f.reload()
	loaded.CIFix = &CIFixState{LastHead: strings.TrimSpace(localHead), LastHeadSource: "external"}
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	if handled, rerr := f.p.reconcileHead(ctx, loaded, prStatus{State: "OPEN", HeadRefOid: localHead}, map[string]bool{}); rerr != nil || handled {
		t.Fatalf("reconcileHead com head inalterado = %v, %v", handled, rerr)
	}
	if loaded.Conflict.Attempts != 2 {
		t.Fatalf("Attempts após avanço de base = %+v", loaded.Conflict)
	}
	if events := conflictResetEvents(t, f.cfg, f.run.ID); len(events) != 0 {
		t.Fatalf("reset inesperado por avanço de base: %+v", events)
	}
	dir := t.TempDir()
	installExternalResetResolver(t, f, dir)
	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.ext-baseonly"})
	_, err = f.p.resolveMergeConflict(ctx, loaded, trace, f.wt, prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
	if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "conflito de merge excedeu 2 rodada(s)") {
		t.Fatalf("limite = %v", err)
	}
	if got := retryCounter(dir, "ext-resolver"); got != 0 {
		t.Fatalf("resolvedor chamado %d vez(es), esperado 0", got)
	}
}

func TestReconcileHeadResetsOnceAndAbsorbDeduplicates(t *testing.T) {
	ctx := context.Background()
	f := newExternalSyncFixture(t, "run-ext-reconcile", "manual")
	base := f.advanceBase("base.txt", "base\n")
	seedConflictAtLimit(f, base)
	head := f.mergeBaseIntoExternal()

	loaded := f.reload()
	loaded.CIFix = &CIFixState{LastHead: "old-head", LastHeadSource: "external"}
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	handled, err := f.p.reconcileHead(ctx, loaded, prStatus{State: "OPEN", HeadRefOid: head}, map[string]bool{})
	if err != nil || !handled {
		t.Fatalf("reconcileHead = %v, %v", handled, err)
	}
	events := conflictResetEvents(t, f.cfg, f.run.ID)
	if len(events) != 1 || events[0]["reason"] != ConflictResetReasonExternalBaseResolved ||
		events[0]["base"] != base || events[0]["head"] != head {
		t.Fatalf("eventos após reconcileHead = %+v", events)
	}
	loaded = f.reload()
	if loaded.Conflict.Attempts != 0 || loaded.Conflict.LifetimeAttempts != 2 {
		t.Fatalf("estado após reconcileHead = %+v", loaded.Conflict)
	}
	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.ext-reconcile"})
	if _, err := f.p.absorbExternalHead(ctx, loaded, trace, externalSyncResume, f.wt); err != nil {
		t.Fatalf("absorção do mesmo head: %v", err)
	}
	if got := len(conflictResetEvents(t, f.cfg, f.run.ID)); got != 1 {
		t.Fatalf("eventos após absorção do mesmo par = %d, esperado 1", got)
	}
}
