package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/worktree"
)

func countNamedEvents(events []map[string]any, name string) int {
	total := 0
	for _, event := range events {
		if event["name"] == name {
			total++
		}
	}
	return total
}

func countConflictEngineCalls(events []map[string]any) int {
	total := 0
	for _, event := range events {
		if event["name"] == "engine.call" && event["step"] == "conflict" {
			total++
		}
	}
	return total
}

func TestSyncBranchTestFailurePreservesAndReusesResolution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved\n")
	oldHead := f.causeConflict(t, "feature\n", "main\n")
	f.cfg.Codebase.TestCommands = []string{"false"}
	remoteBefore := f.remoteHead(t)

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, StackPropagation: true})
	if err == nil {
		t.Fatal("testes falhando deveriam retornar erro")
	}
	if res.Result != "failed" {
		t.Fatalf("result = %+v", res)
	}
	after := f.reload(t)
	if after.Status != "paused" {
		t.Fatalf("Status = %q, esperado paused", after.Status)
	}
	st := after.BranchSync
	if st == nil || st.Status != "failed" || st.Stage != "tests" || st.FailureKind != BranchSyncFailureTest {
		t.Fatalf("BranchSync = %+v", st)
	}
	if st.Attempts != 1 || st.ExpectedAction == "" || strings.TrimSpace(st.LastError) == "" {
		t.Fatalf("BranchSync sem contador/ação/erro: %+v", st)
	}
	if st.ResolutionCommit == "" || st.ResolutionFromHead != oldHead || st.ResolutionToCommit != res.BaseCommit {
		t.Fatalf("resolução não preservada: %+v", st)
	}
	if head, _ := f.wt.Head(ctx); head != oldHead {
		t.Fatalf("HEAD = %s, esperado %s", head, oldHead)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("push parcial em falha de teste: %q -> %q", remoteBefore, f.remoteHead(t))
	}
	refCommit, err := worktree.RefCommit(ctx, f.wt.Path, resolutionRefName(f.run.ID))
	if err != nil || refCommit != st.ResolutionCommit {
		t.Fatalf("ref de resolução = %q err=%v, esperado %q", refCommit, err, st.ResolutionCommit)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if got := countConflictEngineCalls(events); got != 1 {
		t.Fatalf("engine.call conflict = %d, esperado 1", got)
	}
	if got := countNamedEvents(events, "tests.result"); got != 1 {
		t.Fatalf("tests.result = %d, esperado 1", got)
	}
	if got := countNamedEvents(events, "branch.sync.failed"); got != 1 {
		t.Fatalf("branch.sync.failed = %d, esperado 1", got)
	}

	f.cfg.Codebase.TestCommands = []string{"true"}
	res2, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, StackPropagation: true})
	if err != nil {
		t.Fatalf("retry explícito: %v", err)
	}
	if res2.Result != "synced" || !res2.Pushed {
		t.Fatalf("result = %+v", res2)
	}
	events = readEvents(t, f.cfg, f.run.ID)
	if got := countConflictEngineCalls(events); got != 1 {
		t.Fatalf("engine.call conflict no retry = %d, esperado continuar 1", got)
	}
	if got := countNamedEvents(events, "branch.sync.resolution_reused"); got != 1 {
		t.Fatalf("branch.sync.resolution_reused = %d, esperado 1", got)
	}
	if got := countNamedEvents(events, "tests.result"); got != 2 {
		t.Fatalf("tests.result = %d, esperado 2", got)
	}
	if f.remoteHead(t) != res2.NewHead {
		t.Fatalf("remote = %q, esperado %q", f.remoteHead(t), res2.NewHead)
	}
	if data, err := os.ReadFile(filepath.Join(f.wt.Path, "conflict.txt")); err != nil || strings.TrimSpace(string(data)) != "resolved" {
		t.Fatalf("conflict.txt = %q err=%v", data, err)
	}
	final := f.reload(t)
	if final.BranchSync == nil || final.BranchSync.Status != "synced" || final.BranchSync.ResolutionCommit != "" || final.BranchSync.Attempts != 0 {
		t.Fatalf("BranchSync final = %+v", final.BranchSync)
	}
	if exists, err := worktree.RefExists(ctx, f.wt.Path, resolutionRefName(f.run.ID)); err != nil || exists {
		t.Fatalf("ref de resolução deveria ser removida: exists=%v err=%v", exists, err)
	}
}

func TestSyncBranchDiscardsResolutionWhenPairChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved\n")
	f.causeConflict(t, "feature\n", "main\n")
	f.cfg.Codebase.TestCommands = []string{"false"}
	if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, StackPropagation: true}); err == nil {
		t.Fatal("falha de teste esperada")
	}
	if st := f.reload(t).BranchSync; st == nil || st.ResolutionCommit == "" {
		t.Fatalf("resolução não preservada: %+v", st)
	}
	f.advanceMain(t, "extra.txt", "extra\n")
	f.cfg.Codebase.TestCommands = []string{"true"}
	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, StackPropagation: true})
	if err != nil {
		t.Fatalf("sync com novo par: %v", err)
	}
	if res.Result != "synced" {
		t.Fatalf("result = %+v", res)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if got := countConflictEngineCalls(events); got != 2 {
		t.Fatalf("engine.call conflict = %d, esperado 2 (novo par)", got)
	}
	if got := countNamedEvents(events, "branch.sync.resolution_reused"); got != 0 {
		t.Fatalf("resolution_reused = %d, esperado 0 para par novo", got)
	}
	if exists, err := worktree.RefExists(ctx, f.wt.Path, resolutionRefName(f.run.ID)); err != nil || exists {
		t.Fatalf("ref antiga deveria ser descartada: exists=%v err=%v", exists, err)
	}
	final := f.reload(t)
	if final.BranchSync == nil || final.BranchSync.Status != "synced" || final.BranchSync.ResolutionCommit != "" {
		t.Fatalf("BranchSync final = %+v", final.BranchSync)
	}
}

func TestSyncBranchInvalidPreservedResolutionFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved\n")
	oldHead := f.causeConflict(t, "feature\n", "main\n")
	f.cfg.Codebase.TestCommands = []string{"false"}
	if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, StackPropagation: true}); err == nil {
		t.Fatal("falha de teste esperada")
	}
	remoteBefore := f.remoteHead(t)
	run := f.reload(t)
	run.BranchSync.ResolutionCommit = strings.Repeat("a", 40)
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.cfg.Codebase.TestCommands = []string{"true"}
	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, StackPropagation: true})
	if err == nil || res.Result != "failed" {
		t.Fatalf("resolução inválida deveria falhar: result=%+v err=%v", res, err)
	}
	after := f.reload(t)
	st := after.BranchSync
	if after.Status != "paused" || st == nil || st.Status != "failed" || st.Stage != "resolution" || st.FailureKind != BranchSyncFailurePermanent {
		t.Fatalf("estado após resolução inválida: status=%s sync=%+v", after.Status, st)
	}
	if !strings.Contains(st.LastError, "resolução preservada") || st.ExpectedAction == "" {
		t.Fatalf("LastError/ação = %q / %q", st.LastError, st.ExpectedAction)
	}
	if head, _ := f.wt.Head(ctx); head != oldHead {
		t.Fatalf("HEAD = %s, esperado %s", head, oldHead)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("push parcial em resolução inválida: %q -> %q", remoteBefore, f.remoteHead(t))
	}
	if got := countConflictEngineCalls(readEvents(t, f.cfg, f.run.ID)); got != 1 {
		t.Fatalf("engine.call conflict = %d, esperado 1 (sem chamar novamente)", got)
	}
}

func TestSyncBranchTransientFetchFailureBackoffAndRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	if err := f.wt.Push(ctx); err != nil {
		t.Fatal(err)
	}
	remoteBefore := f.remoteHead(t)
	f.cfg.Network.MaxRetries = 2
	f.cfg.Network.InitialBackoff = config.Duration(10 * time.Minute)
	jitter := 0.0
	f.cfg.Network.Jitter = &jitter
	runGitTest(t, f.cfg.Root, "remote", "set-url", "origin", "https://nonexistent.invalid/repo.git")

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, Automatic: true})
	if err == nil || res.Result != "failed" {
		t.Fatalf("fetch inválido deveria falhar: result=%+v err=%v", res, err)
	}
	after := f.reload(t)
	st := after.BranchSync
	if after.Status != "paused" || st == nil || st.Status != "failed" || st.Stage != "fetch" || st.FailureKind != BranchSyncFailureTransient {
		t.Fatalf("estado após fetch: status=%s sync=%+v", after.Status, st)
	}
	if st.Attempts != 1 || st.NextRetryAt.IsZero() || !st.NextRetryAt.After(time.Now().UTC()) || st.ExpectedAction == "" {
		t.Fatalf("backoff não agendado: %+v", st)
	}
	if originHead := strings.Fields(runGitTest(t, f.cfg.Root, "ls-remote", f.origin, "refs/heads/"+f.wt.Branch)); len(originHead) > 0 && originHead[0] != remoteBefore {
		t.Fatalf("remote mudou em falha de fetch: %q -> %q", remoteBefore, originHead[0])
	}
	if got := countNamedEvents(readEvents(t, f.cfg, f.run.ID), "branch.sync.failed"); got != 1 {
		t.Fatalf("branch.sync.failed = %d, esperado 1", got)
	}

	resSkip, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, Automatic: true})
	if err != nil || resSkip.Result != "skipped" {
		t.Fatalf("retry antes do backoff deveria pular: result=%+v err=%v", resSkip, err)
	}
	if stAfter := f.reload(t).BranchSync; stAfter.Attempts != 1 || !stAfter.NextRetryAt.Equal(st.NextRetryAt) {
		t.Fatalf("skip alterou estado: %+v", stAfter)
	}
	if got := countNamedEvents(readEvents(t, f.cfg, f.run.ID), "branch.sync.failed"); got != 1 {
		t.Fatalf("branch.sync.failed após skip = %d, esperado 1", got)
	}

	run := f.reload(t)
	run.BranchSync.NextRetryAt = time.Now().UTC().Add(-time.Minute)
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, Automatic: true}); err == nil {
		t.Fatal("segunda falha de fetch esperada")
	}
	after2 := f.reload(t)
	st2 := after2.BranchSync
	if st2.Attempts != 2 || !st2.NextRetryAt.IsZero() {
		t.Fatalf("limite não esgotado: %+v", st2)
	}
	if !strings.Contains(st2.ExpectedAction, "limite") {
		t.Fatalf("ExpectedAction sem limite: %q", st2.ExpectedAction)
	}
	if got := countNamedEvents(readEvents(t, f.cfg, f.run.ID), "branch.sync.failed"); got != 2 {
		t.Fatalf("branch.sync.failed = %d, esperado 2", got)
	}
	resSkip2, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, Automatic: true})
	if err != nil || resSkip2.Result != "skipped" {
		t.Fatalf("pós-limite deveria pular: result=%+v err=%v", resSkip2, err)
	}
	if got := countNamedEvents(readEvents(t, f.cfg, f.run.ID), "branch.sync.failed"); got != 2 {
		t.Fatalf("branch.sync.failed pós-limite = %d, esperado 2", got)
	}

	runGitTest(t, f.cfg.Root, "remote", "set-url", "origin", f.origin)
	f.advanceMain(t, "after.txt", "after\n")
	resOK, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, Automatic: true})
	if err != nil || resOK.Result != "synced" {
		t.Fatalf("novo commit deveria liberar sync: result=%+v err=%v", resOK, err)
	}
	final := f.reload(t)
	if final.BranchSync == nil || final.BranchSync.Status != "synced" || final.BranchSync.Attempts != 0 || !final.BranchSync.NextRetryAt.IsZero() {
		t.Fatalf("sucesso não zerou retry: %+v", final.BranchSync)
	}
	if f.remoteHead(t) != resOK.NewHead {
		t.Fatalf("remote = %q, esperado %q", f.remoteHead(t), resOK.NewHead)
	}
}

func TestResumeStackedExplicitRetryReusesResolution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved\n")
	oldHead := f.causeConflict(t, "feature\n", "main\n")
	f.cfg.Codebase.TestCommands = []string{"false"}
	f.run.StackParent = &StackParentState{TaskID: "parent", RunID: "run-parent"}
	f.run.Stacked = true
	f.run.StackSyncPending = true
	f.run.DeliveryMode = DeliveryModePR
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, StackPropagation: true}); err == nil {
		t.Fatal("falha de teste esperada")
	}
	remoteBefore := f.remoteHead(t)

	_, err := f.pipeline.Resume(ctx, f.run.ID, Options{})
	if err == nil {
		t.Fatal("resume com testes falhando deveria permanecer pausado")
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if got := countConflictEngineCalls(events); got != 1 {
		t.Fatalf("engine.call conflict = %d, esperado 1 (reuso no resume)", got)
	}
	if got := countNamedEvents(events, "branch.sync.resolution_reused"); got != 1 {
		t.Fatalf("resolution_reused = %d, esperado 1", got)
	}
	after := f.reload(t)
	if after.Status != "paused" || after.BranchSync == nil || after.BranchSync.Status != "failed" || after.BranchSync.Stage != "tests" {
		t.Fatalf("estado pós-resume = status=%s sync=%+v", after.Status, after.BranchSync)
	}
	if head, _ := f.wt.Head(ctx); head != oldHead {
		t.Fatalf("HEAD = %s, esperado %s", head, oldHead)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("push parcial no resume: %q -> %q", remoteBefore, f.remoteHead(t))
	}
}
