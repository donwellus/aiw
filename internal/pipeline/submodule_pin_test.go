package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func newPipelineGitRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "init", "-b", "main")
	runGitTest(t, dir, "config", "user.email", "test@example.com")
	runGitTest(t, dir, "config", "user.name", "Test")
	writeBranchSyncFile(t, filepath.Join(dir, "README.md"), "# repo\n")
	runGitTest(t, dir, "add", "README.md")
	runGitTest(t, dir, "commit", "-m", "initial")
	return dir
}

func commitPipelineFile(t *testing.T, dir, name, content, message string) string {
	t.Helper()
	writeBranchSyncFile(t, filepath.Join(dir, name), content)
	runGitTest(t, dir, "add", "--", name)
	runGitTest(t, dir, "commit", "-m", message)
	return strings.TrimSpace(runGitTest(t, dir, "rev-parse", "HEAD"))
}

func newSubmoduleBranchFixture(t *testing.T) (*branchSyncFixture, string, string) {
	t.Helper()
	subRepo := newPipelineGitRepo(t, filepath.Join(t.TempDir(), "subrepo"))
	shaA := strings.TrimSpace(runGitTest(t, subRepo, "rev-parse", "HEAD"))
	f := newBranchSyncFixture(t, func(repo string) {
		runGitTest(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", subRepo, "sub")
	})
	return f, subRepo, shaA
}

func TestCreatePRBlocksPushThatRevertsSubmodulePin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	subRepo := newPipelineGitRepo(t, filepath.Join(t.TempDir(), "subrepo"))
	shaA := strings.TrimSpace(runGitTest(t, subRepo, "rev-parse", "HEAD"))
	shaB := commitPipelineFile(t, subRepo, "b.txt", "b\n", "B")

	repo := f.cfg.Root
	runGitTest(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaA, "sub")
	runGitTest(t, repo, "commit", "-m", "pin A")
	runGitTest(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaB, "sub")
	runGitTest(t, repo, "commit", "-m", "pin B")
	runGitTest(t, repo, "push", "origin", "main")

	runGitTest(t, f.wt.Path, "reset", "--hard", "origin/main")
	runGitTest(t, f.wt.Path, "update-index", "--add", "--cacheinfo", "160000", shaA, "sub")
	runGitTest(t, f.wt.Path, "commit", "-m", "reverte pin")

	calls := 0
	f.pipeline.createPRFn = func(ctx context.Context, dir, title, body, base, head string) (string, error) {
		calls++
		return "https://example.test/pr/2", nil
	}
	f.run.Delivery = nil
	f.run.PRURL = ""
	remoteBefore := f.remoteHead(t)
	meta := &deliveryMetadata{Title: "fix: preservar pin de submódulo", Body: "Corpo.\n", Valid: true, Source: "pr.md"}
	err := f.pipeline.createPR(ctx, f.run, f.wt, Options{}, meta)
	if err == nil {
		t.Fatal("createPR deveria bloquear push que reverte pin")
	}
	for _, want := range []string{"sub", shaA, shaB} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	if calls != 0 {
		t.Fatalf("createPRFn chamado %d vezes", calls)
	}
	if remote := f.remoteHead(t); remote != remoteBefore {
		t.Fatalf("remote mudou: %q -> %q", remoteBefore, remote)
	}
}

func installSubmoduleConflictResolver(t *testing.T, f *branchSyncFixture, sha string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "resolve-submodule.sh")
	body := "#!/bin/sh\ngit -C \"$PWD/sub\" checkout --detach " + sha + " >/dev/null 2>&1\nprintf 'DECISION: RESOLVED\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if f.cfg.Engines == nil {
		f.cfg.Engines = map[string]config.EngineConfig{}
	}
	f.cfg.Engines["resolver"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	if f.cfg.Stages == nil {
		f.cfg.Stages = map[string]config.StageConfig{}
	}
	f.cfg.Stages["correct"] = config.StageConfig{Engine: "resolver"}
}

func TestConflictResolutionBlocksPushOfRevertedSubmodulePin(t *testing.T) {
	t.Parallel()
	f, subRepo, shaA := newSubmoduleBranchFixture(t)
	shaB := commitPipelineFile(t, subRepo, "b.txt", "b\n", "B")
	runGitTest(t, subRepo, "checkout", "-b", "c", shaA)
	shaC := commitPipelineFile(t, subRepo, "c.txt", "c\n", "C")

	runGitTest(t, f.wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	runGitTest(t, filepath.Join(f.wt.Path, "sub"), "-c", "protocol.file.allow=always", "fetch", "origin")
	runGitTest(t, filepath.Join(f.wt.Path, "sub"), "checkout", "--detach", shaC)
	runGitTest(t, f.wt.Path, "add", "sub")
	runGitTest(t, f.wt.Path, "commit", "-m", "branch pin C")

	repo := f.cfg.Root
	runGitTest(t, filepath.Join(repo, "sub"), "-c", "protocol.file.allow=always", "fetch", "origin")
	runGitTest(t, filepath.Join(repo, "sub"), "checkout", "--detach", shaB)
	runGitTest(t, repo, "add", "sub")
	runGitTest(t, repo, "commit", "-m", "base pin B")
	runGitTest(t, repo, "push", "origin", "main")

	installSubmoduleConflictResolver(t, f, shaA)
	remoteBefore := f.remoteHead(t)
	handled, err := f.resolveDeliveryConflict(t)
	if err == nil {
		t.Fatal("resolução com pin histórico A deveria ser bloqueada no push")
	}
	if !handled {
		t.Fatal("handled = false")
	}
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("err = %v, esperado ErrDeliveryPending", err)
	}
	for _, want := range []string{"sub", shaA, shaB} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	if remote := f.remoteHead(t); remote != remoteBefore {
		t.Fatalf("remote mudou: %q -> %q", remoteBefore, remote)
	}
	reloaded := f.reload(t)
	if reloaded.Conflict == nil || reloaded.Conflict.Status != "paused" {
		t.Fatalf("Conflict = %+v", reloaded.Conflict)
	}
	if reloaded.Delivery == nil || reloaded.Delivery.Status != DeliveryStatusNeedsDecision {
		t.Fatalf("Delivery = %+v", reloaded.Delivery)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if indexOfEvent(events, "conflict.failed") < 0 {
		t.Fatalf("eventos = %+v", events)
	}
}

func TestResolveMergeConflictPreservesBaseSubmodulePin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, subRepo, _ := newSubmoduleBranchFixture(t)
	shaB := commitPipelineFile(t, subRepo, "b.txt", "b\n", "B")

	runGitTest(t, f.wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	writeBranchSyncFile(t, filepath.Join(f.wt.Path, "conflict.txt"), "feature\n")
	runGitTest(t, f.wt.Path, "add", "conflict.txt")
	runGitTest(t, f.wt.Path, "commit", "-m", "feature")

	repo := f.cfg.Root
	writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	runGitTest(t, filepath.Join(repo, "sub"), "-c", "protocol.file.allow=always", "fetch", "origin")
	runGitTest(t, filepath.Join(repo, "sub"), "checkout", "--detach", shaB)
	runGitTest(t, repo, "add", "conflict.txt", "sub")
	runGitTest(t, repo, "commit", "-m", "base com pin B")
	runGitTest(t, repo, "push", "origin", "main")

	installConflictResolver(t, f, "conflict.txt", "resolved")
	handled, err := f.resolveDeliveryConflict(t)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !handled {
		t.Fatal("handled = false")
	}
	if got := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD:sub")); got != shaB {
		t.Fatalf("gitlink no merge = %s, esperado %s", got, shaB)
	}
	if got := strings.TrimSpace(runGitTest(t, f.wt.Path, "-C", "sub", "rev-parse", "HEAD")); got != shaB {
		t.Fatalf("checkout do submódulo = %s, esperado %s", got, shaB)
	}
	head, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if remote := f.remoteHead(t); remote != head {
		t.Fatalf("remote = %s, esperado HEAD %s", remote, head)
	}
}

func TestResolveMergeConflictAlignmentFailureResetsMerge(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, decision string) (*branchSyncFixture, string, string, string, string) {
		t.Helper()
		ctx := context.Background()
		f, _, _ := newSubmoduleBranchFixture(t)

		runGitTest(t, f.wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
		writeBranchSyncFile(t, filepath.Join(f.wt.Path, "conflict.txt"), "feature\n")
		runGitTest(t, f.wt.Path, "add", "conflict.txt")
		runGitTest(t, f.wt.Path, "commit", "-m", "feature")

		extra := newPipelineGitRepo(t, filepath.Join(t.TempDir(), "extra"))
		shaB := commitPipelineFile(t, extra, "missing.txt", "missing\n", "ausente no remoto")

		repo := f.cfg.Root
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
		runGitTest(t, repo, "add", "conflict.txt")
		runGitTest(t, repo, "update-index", "--cacheinfo", "160000", shaB, "sub")
		runGitTest(t, repo, "commit", "-m", "base com pin indisponível")
		runGitTest(t, repo, "push", "origin", "main")

		if decision == "RESOLVED" {
			installConflictResolver(t, f, "conflict.txt", "resolved")
		} else {
			script := filepath.Join(t.TempDir(), "resolve-fail.sh")
			body := "#!/bin/sh\nprintf 'DECISION: " + decision + "\\n'\n"
			if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			if f.cfg.Engines == nil {
				f.cfg.Engines = map[string]config.EngineConfig{}
			}
			f.cfg.Engines["resolver"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
			if f.cfg.Stages == nil {
				f.cfg.Stages = map[string]config.StageConfig{}
			}
			f.cfg.Stages["correct"] = config.StageConfig{Engine: "resolver"}
		}
		oldHead, err := f.wt.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		countBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-list", "--count", "HEAD"))
		remoteBefore := f.remoteHead(t)
		return f, shaB, oldHead, countBefore, remoteBefore
	}

	assertReset := func(t *testing.T, f *branchSyncFixture, oldHead, countBefore, remoteBefore string, err error) {
		t.Helper()
		ctx := context.Background()
		head, headErr := f.wt.Head(ctx)
		if headErr != nil {
			t.Fatal(headErr)
		}
		if head != oldHead {
			t.Fatalf("HEAD = %s, esperado %s", head, oldHead)
		}
		if count := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-list", "--count", "HEAD")); count != countBefore {
			t.Fatalf("commits = %s, esperado %s", count, countBefore)
		}
		if merging, mergeErr := f.wt.HasMergeHead(ctx); mergeErr != nil || merging {
			t.Fatalf("HasMergeHead = %v, %v", merging, mergeErr)
		}
		if status, statusErr := f.wt.Status(ctx); statusErr != nil || strings.TrimSpace(status) != "" {
			t.Fatalf("status = %q, err = %v", status, statusErr)
		}
		if remote := f.remoteHead(t); remote != remoteBefore {
			t.Fatalf("remote mudou: %q -> %q", remoteBefore, remote)
		}
		reloaded := f.reload(t)
		if reloaded.Conflict == nil || reloaded.Conflict.Status != "paused" {
			t.Fatalf("Conflict = %+v", reloaded.Conflict)
		}
		if reloaded.Delivery == nil || reloaded.Delivery.Status != DeliveryStatusNeedsDecision {
			t.Fatalf("Delivery = %+v", reloaded.Delivery)
		}
		events := readEvents(t, f.cfg, f.run.ID)
		if indexOfEvent(events, "conflict.failed") < 0 {
			t.Fatalf("eventos = %+v", events)
		}
		if err == nil {
			t.Fatal("resolve deveria falhar")
		}
	}

	t.Run("falha de alinhamento", func(t *testing.T) {
		f, shaB, oldHead, countBefore, remoteBefore := setup(t, "RESOLVED")
		handled, err := f.resolveDeliveryConflict(t)
		if !handled {
			t.Fatal("handled = false")
		}
		if err != nil && !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("err = %v, esperado ErrDeliveryPending", err)
		}
		assertReset(t, f, oldHead, countBefore, remoteBefore, err)
		for _, want := range []string{"sub", shaB} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("erro %q não contém %q", err, want)
			}
		}
	})

	t.Run("falha do engine com decisão inválida", func(t *testing.T) {
		f, _, oldHead, countBefore, remoteBefore := setup(t, "CONFLICT")
		handled, err := f.resolveDeliveryConflict(t)
		if !handled {
			t.Fatal("handled = false")
		}
		if err != nil && !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("err = %v, esperado ErrDeliveryPending", err)
		}
		assertReset(t, f, oldHead, countBefore, remoteBefore, err)
		if err != nil && !strings.Contains(err.Error(), "não concluiu o conflito") {
			t.Fatalf("erro %q sem motivo da decisão inválida", err)
		}
	})
}

func TestBaseSyncConflictAlignmentFailureNoCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, _, _ := newSubmoduleBranchFixture(t)

	runGitTest(t, f.wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	writeBranchSyncFile(t, filepath.Join(f.wt.Path, "conflict.txt"), "feature\n")
	runGitTest(t, f.wt.Path, "add", "conflict.txt")
	runGitTest(t, f.wt.Path, "commit", "-m", "feature")

	extra := newPipelineGitRepo(t, filepath.Join(t.TempDir(), "extra"))
	shaB := commitPipelineFile(t, extra, "missing.txt", "missing\n", "ausente no remoto")

	repo := f.cfg.Root
	writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	runGitTest(t, repo, "add", "conflict.txt")
	runGitTest(t, repo, "update-index", "--cacheinfo", "160000", shaB, "sub")
	runGitTest(t, repo, "commit", "-m", "base com pin indisponível")
	runGitTest(t, repo, "push", "origin", "main")

	installConflictResolver(t, f, "conflict.txt", "resolved")
	oldHead, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	countBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-list", "--count", "HEAD"))
	remoteBefore := f.remoteHead(t)
	recorder := telemetry.NewRecorder()
	trace := recorder.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.base-sync-conflict"})

	err = f.pipeline.syncBaseWorktree(ctx, f.run, trace, Options{SyncBase: true}, 0, true)
	if err == nil {
		t.Fatal("base_sync deveria falhar no alinhamento")
	}
	for _, want := range []string{"sub", shaB} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	head, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if head != oldHead {
		t.Fatalf("HEAD = %s, esperado %s", head, oldHead)
	}
	if count := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-list", "--count", "HEAD")); count != countBefore {
		t.Fatalf("commits = %s, esperado %s", count, countBefore)
	}
	if merging, err := f.wt.HasMergeHead(ctx); err != nil || merging {
		t.Fatalf("HasMergeHead = %v, %v", merging, err)
	}
	if remote := f.remoteHead(t); remote != remoteBefore {
		t.Fatalf("remote mudou: %q -> %q", remoteBefore, remote)
	}
	reloaded := f.reload(t)
	if reloaded.BaseSync == nil || reloaded.BaseSync.Status != "conflict" {
		t.Fatalf("BaseSync = %+v", reloaded.BaseSync)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if indexOfEvent(events, "base.conflict") < 0 {
		t.Fatalf("eventos = %+v", events)
	}
}

func TestBaseSyncAlignmentFailureRecordsBaseSyncFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, subRepo, _ := newSubmoduleBranchFixture(t)

	runGitTest(t, f.wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	if err := os.WriteFile(filepath.Join(f.wt.Path, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, f.wt.Path, "add", "feature.txt")
	runGitTest(t, f.wt.Path, "commit", "-m", "feature")

	extra := newPipelineGitRepo(t, filepath.Join(t.TempDir(), "extra"))
	shaB := commitPipelineFile(t, extra, "missing.txt", "missing\n", "ausente no remoto")
	badURL := filepath.Join(t.TempDir(), "connection refused", "repo")

	repo := f.cfg.Root
	gitmodules := filepath.Join(repo, ".gitmodules")
	raw, err := os.ReadFile(gitmodules)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.ReplaceAll(string(raw), subRepo, badURL)
	if updated == string(raw) {
		t.Fatalf(".gitmodules sem URL de %s: %q", subRepo, string(raw))
	}
	if err := os.WriteFile(gitmodules, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", ".gitmodules")
	runGitTest(t, repo, "update-index", "--cacheinfo", "160000", shaB, "sub")
	runGitTest(t, repo, "commit", "-m", "base com pin indisponível e url quebrada")
	runGitTest(t, repo, "push", "origin", "main")

	oldHead, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	countBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-list", "--count", "HEAD"))
	recorder := telemetry.NewRecorder()
	trace := recorder.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.base-sync-failed"})

	err = f.pipeline.syncBaseWorktree(ctx, f.run, trace, Options{SyncBase: true}, 0, true)
	if err == nil {
		t.Fatal("base_sync deveria falhar no alinhamento")
	}
	if !errors.Is(err, ErrNeedsInput) {
		t.Fatalf("err = %v, esperado ErrNeedsInput", err)
	}
	if errors.Is(err, ErrWaitingNetwork) || errors.Is(err, ErrPaused) {
		t.Fatalf("erro de alinhamento classificado como rede: %v", err)
	}
	for _, want := range []string{"sub", shaB} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	head, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if head != oldHead {
		t.Fatalf("HEAD = %s, esperado %s", head, oldHead)
	}
	if count := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-list", "--count", "HEAD")); count != countBefore {
		t.Fatalf("commits = %s, esperado %s", count, countBefore)
	}
	if merging, err := f.wt.HasMergeHead(ctx); err != nil || merging {
		t.Fatalf("HasMergeHead = %v, %v", merging, err)
	}
	reloaded := f.reload(t)
	if reloaded.BaseSync == nil || reloaded.BaseSync.Status != "failed" {
		t.Fatalf("BaseSync = %+v", reloaded.BaseSync)
	}
	if !strings.Contains(reloaded.BaseSync.LastError, "sub") || !strings.Contains(reloaded.BaseSync.LastError, shaB) {
		t.Fatalf("LastError = %q", reloaded.BaseSync.LastError)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if indexOfEvent(events, "base.sync.failed") < 0 {
		t.Fatalf("eventos = %+v", events)
	}
	if indexOfEvent(events, "network.unavailable") >= 0 {
		t.Fatalf("evento de rede não deveria existir: %+v", events)
	}
}

func createSubmodulePinHistory(t *testing.T, repo string) (subRepo, shaA, shaB string) {
	t.Helper()
	subRepo = newPipelineGitRepo(t, filepath.Join(t.TempDir(), "subrepo"))
	shaA = strings.TrimSpace(runGitTest(t, subRepo, "rev-parse", "HEAD"))
	runGitTest(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", subRepo, "sub")
	runGitTest(t, repo, "commit", "-m", "add submodule at A")
	shaB = commitPipelineFile(t, subRepo, "b.txt", "b\n", "B")
	runGitTest(t, filepath.Join(repo, "sub"), "-c", "protocol.file.allow=always", "fetch", "origin")
	runGitTest(t, filepath.Join(repo, "sub"), "checkout", "--detach", shaB)
	runGitTest(t, repo, "add", "sub")
	runGitTest(t, repo, "commit", "-m", "base pin B")
	return subRepo, shaA, shaB
}

func revertWorktreeSubmoduleTo(t *testing.T, wtPath, sha string) {
	t.Helper()
	runGitTest(t, wtPath, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	runGitTest(t, filepath.Join(wtPath, "sub"), "-c", "protocol.file.allow=always", "fetch", "origin")
	runGitTest(t, filepath.Join(wtPath, "sub"), "checkout", "--detach", sha)
	runGitTest(t, wtPath, "add", "sub")
	runGitTest(t, wtPath, "commit", "-m", "reverte pin para "+sha)
}

func TestCIFixBlocksPushThatRevertsSubmodulePin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	_, shaA, shaB := createSubmodulePinHistory(t, repo)
	runGitTest(t, repo, "push", "origin", "main")

	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.CIFix = boolPtr(true)
	cfg.Delivery.CIFixChecks = []string{"verify"}
	cfg.Delivery.MaxCIFixRounds = 2
	script := filepath.Join(t.TempDir(), "fixer.sh")
	body := "#!/bin/sh\nprintf 'correção ci\\n' >> ci-fix.txt\nprintf 'DECISION: FIX_CODE\\nCOMMIT: fix(ci): corrige\\nDETAILS: ajuste\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "fixer"}}

	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-ci-fix-pin", DeliveryModePR)
	revertWorktreeSubmoduleTo(t, wt.Path, shaA)
	wt.Remote = "origin"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.PRURL = "https://github.com/owner/repo/pull/90"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusAwaitingReview}
	run.BaseCommit = strings.TrimSpace(runGitTest(t, repo, "rev-parse", "main"))
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.CI = &fakeCIProvider{result: ci.LogResult{
		Log:      "verify falhou\n",
		Metadata: ci.LogMetadata{Provider: "github", Check: "verify", Conclusion: "FAILURE"},
	}}
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.ci-fix-pin"})
	check := prCheck{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/owner/repo/actions/runs/1/job/2"}
	remoteBefore, err := worktreeRemoteSHA(t, repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}

	ok, err := p.remediateCIFailure(ctx, run, trace, wt, check, 0)
	if ok || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("remediateCIFailure = %v, %v; esperado ErrDeliveryPending", ok, err)
	}
	for _, want := range []string{"push da correção de CI bloqueado", "sub", shaA, shaB} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	remoteAfter, err := worktreeRemoteSHA(t, repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if remoteAfter != remoteBefore {
		t.Fatalf("remote mudou: %q -> %q", remoteBefore, remoteAfter)
	}
	events := readCIFixEvents(t, cfg.Root, run.ID)
	if indexOfEvent(events, "ci.fix.blocked") < 0 {
		t.Fatalf("evento ci.fix.blocked ausente: %+v", events)
	}
	if indexOfEvent(events, "ci.fix.pushed") >= 0 {
		t.Fatalf("evento ci.fix.pushed não deveria existir: %+v", events)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.CIFix == nil || strings.TrimSpace(loaded.CIFix.LastError) == "" {
		t.Fatalf("CIFix.LastError vazio: %+v", loaded.CIFix)
	}
	for _, want := range []string{"sub", shaA, shaB} {
		if !strings.Contains(loaded.CIFix.LastError, want) {
			t.Fatalf("LastError %q não contém %q", loaded.CIFix.LastError, want)
		}
	}
}

func TestExternalReviewBlocksPushThatRevertsSubmodulePin(t *testing.T) {
	ctx := context.Background()
	p, cfg, run, _, logPath, _ := externalReviewFixture(t, "run-external-pin", "linear", externalReviewFeedbackFixture)
	_, shaA, shaB := createSubmodulePinHistory(t, run.Repo)
	runGitTest(t, run.Repo, "push", "origin", "main")
	mainSHA := strings.TrimSpace(runGitTest(t, run.Repo, "rev-parse", "main"))
	runGitTest(t, run.Worktree, "reset", "--hard", mainSHA)
	revertWorktreeSubmoduleTo(t, run.Worktree, shaA)
	run.BaseCommit = mainSHA
	run.ExternalReview = &ExternalReviewState{}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	reviewer, err := p.externalReviewer(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.external-pin"})
	feedback := []source.PullRequestFeedback{{
		ID: "thread-comment:C_external", ThreadID: "THREAD_open", Kind: "review_thread", Author: "ana", Body: "corrigir timeout",
	}}
	remoteBefore, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}

	outcome, err := p.handleExternalReview(ctx, run, trace, wt, reviewer, source.PullRequest{URL: run.PRURL}, externalReviewRequest{Feedback: feedback}, 0)
	if err == nil || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("handleExternalReview = %+v, %v; esperado ErrDeliveryPending", outcome, err)
	}
	if !outcome.Handled || outcome.Fixed {
		t.Fatalf("outcome = %+v; esperado Handled e não Fixed", outcome)
	}
	for _, want := range []string{"push da correção externa", "sub", shaA, shaB} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	remoteAfter, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if remoteAfter != remoteBefore {
		t.Fatalf("remote mudou: %q -> %q", remoteBefore, remoteAfter)
	}
	ghLog := readMaybe(logPath)
	for _, forbidden := range []string{"addPullRequestReviewThreadReply", "pr comment", "pr edit"} {
		if strings.Contains(ghLog, forbidden) {
			t.Fatalf("gh log não deveria conter %q após push bloqueado:\n%s", forbidden, ghLog)
		}
	}
	events := readCIFixEvents(t, cfg.Root, run.ID)
	if indexOfEvent(events, "external_review.fixed") >= 0 {
		t.Fatalf("evento external_review.fixed não deveria existir: %+v", events)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ExternalReview == nil {
		t.Fatal("ExternalReview nil")
	}
	if len(loaded.ExternalReview.Processed) != 0 {
		t.Fatalf("feedback não deveria ter sido marcado como processado: %+v", loaded.ExternalReview.Processed)
	}
}

func TestEnsureBaseInBranchBlocksPushThatRevertsSubmodulePin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	_, shaA, shaB := createSubmodulePinHistory(t, f.cfg.Root)
	runGitTest(t, f.cfg.Root, "push", "origin", "main")
	mainSHA := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "main"))
	runGitTest(t, f.wt.Path, "reset", "--hard", mainSHA)
	revertWorktreeSubmoduleTo(t, f.wt.Path, shaA)
	f.run.BaseCommit = mainSHA
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	stub := &stubCIProvider{Status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: "stale-sha"}}
	f.pipeline.CheckProvider = stub
	remoteBefore := f.remoteHead(t)

	err := f.pipeline.ensureBaseInBranch(ctx, f.run, f.wt, nil, Options{}, 0)
	if err == nil || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("ensureBaseInBranch = %v; esperado ErrDeliveryPending", err)
	}
	for _, want := range []string{"sub", shaA, shaB} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	if remote := f.remoteHead(t); remote != remoteBefore {
		t.Fatalf("remote mudou: %q -> %q", remoteBefore, remote)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if indexOfEvent(events, "ci.refresh.failed") < 0 {
		t.Fatalf("evento ci.refresh.failed ausente: %+v", events)
	}
	if indexOfEvent(events, "base.sync.pushed") >= 0 || indexOfEvent(events, "ci.head.pushed") >= 0 {
		t.Fatalf("eventos de push não deveriam existir: %+v", events)
	}
	loaded := f.reload(t)
	if loaded.CIFix == nil || strings.TrimSpace(loaded.CIFix.LastError) == "" {
		t.Fatalf("CIFix.LastError vazio: %+v", loaded.CIFix)
	}
	for _, want := range []string{"sub", shaA, shaB} {
		if !strings.Contains(loaded.CIFix.LastError, want) {
			t.Fatalf("LastError %q não contém %q", loaded.CIFix.LastError, want)
		}
	}
}

func newPushGuardSubmoduleFixture(t *testing.T) (*branchSyncFixture, string, string) {
	t.Helper()
	f := newBranchSyncFixture(t, nil)
	_, shaA, shaB := createSubmodulePinHistory(t, f.cfg.Root)
	runGitTest(t, f.cfg.Root, "push", "origin", "main")
	mainSHA := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "main"))
	runGitTest(t, f.wt.Path, "reset", "--hard", mainSHA)
	revertWorktreeSubmoduleTo(t, f.wt.Path, shaA)
	f.run.BaseCommit = mainSHA
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	return f, shaA, shaB
}

func TestCIProviderRefreshBlocksPushWithoutUpdateBranchFallback(t *testing.T) {
	ctx := context.Background()

	t.Run("Refresh retorna erro imediatamente", func(t *testing.T) {
		logPath, _ := setupFakeCIFixGH(t)
		f, shaA, shaB := newPushGuardSubmoduleFixture(t)
		status := prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: "stale-sha"}
		remoteBefore := f.remoteHead(t)
		provider := &githubCIProvider{p: f.pipeline}

		action, err := provider.Refresh(ctx, f.run, status, "stale-sha")
		if err == nil {
			t.Fatalf("Refresh = %+v; esperado erro de push bloqueado", action)
		}
		for _, want := range []string{"push bloqueado", "sub", shaA, shaB} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("erro %q não contém %q", err, want)
			}
		}
		if remote := f.remoteHead(t); remote != remoteBefore {
			t.Fatalf("remote mudou: %q -> %q", remoteBefore, remote)
		}
		if calls := readGHCalls(t, logPath); strings.Contains(calls, "pr update-branch") {
			t.Fatalf("gh pr update-branch não deveria ser chamado:\n%s", calls)
		}
		events := readCIFixEvents(t, f.cfg.Root, f.run.ID)
		for _, event := range events {
			if event["name"] == "ci.refresh" || event["name"] == "ci.refresh.skipped" {
				t.Fatalf("evento de refresh não deveria existir: %+v", events)
			}
		}
		if f.run.CIFix != nil && strings.TrimSpace(f.run.CIFix.LastRefreshSHA) != "" {
			t.Fatalf("LastRefreshSHA = %q; esperado vazio", f.run.CIFix.LastRefreshSHA)
		}
	})

	t.Run("applyResumePolicy pausa com ci.refresh.failed", func(t *testing.T) {
		logPath, _ := setupFakeCIFixGH(t)
		f, shaA, shaB := newPushGuardSubmoduleFixture(t)
		f.cfg.Delivery.RequireCI = boolPtr(true)
		f.cfg.Delivery.ResumePolicy = "refresh"
		status := prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: "stale-sha"}
		remoteBefore := f.remoteHead(t)
		realProvider := &githubCIProvider{p: f.pipeline}
		stub := &stubCIProvider{}
		stub.FreshnessFn = func(context.Context, *RunState, prStatus) (FreshnessResult, error) {
			return FreshnessResult{State: FreshnessStale, CurrentHead: "stale-sha", CurrentBase: "b", BranchBase: "b"}, nil
		}
		stub.RefreshFn = func(ctx context.Context, run *RunState, status prStatus, sha string) (ProviderAction, error) {
			return realProvider.Refresh(ctx, run, status, sha)
		}
		f.pipeline.CheckProvider = stub

		_, err := f.pipeline.applyResumePolicy(ctx, f.run, status, nil)
		if err == nil || !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("applyResumePolicy = %v; esperado ErrDeliveryPending", err)
		}
		for _, want := range []string{"sub", shaA, shaB} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("erro %q não contém %q", err, want)
			}
		}
		if remote := f.remoteHead(t); remote != remoteBefore {
			t.Fatalf("remote mudou: %q -> %q", remoteBefore, remote)
		}
		if calls := readGHCalls(t, logPath); strings.Contains(calls, "pr update-branch") {
			t.Fatalf("gh pr update-branch não deveria ser chamado:\n%s", calls)
		}
		events := readEvents(t, f.cfg, f.run.ID)
		if indexOfEvent(events, "ci.refresh.failed") < 0 {
			t.Fatalf("evento ci.refresh.failed ausente: %+v", events)
		}
		loaded := f.reload(t)
		if loaded.Status != "paused" {
			t.Fatalf("Status = %q; esperado paused", loaded.Status)
		}
		if loaded.CIFix == nil || strings.TrimSpace(loaded.CIFix.LastError) == "" {
			t.Fatalf("CIFix.LastError vazio: %+v", loaded.CIFix)
		}
		for _, want := range []string{"sub", shaA, shaB} {
			if !strings.Contains(loaded.CIFix.LastError, want) {
				t.Fatalf("LastError %q não contém %q", loaded.CIFix.LastError, want)
			}
		}
	})
}

func TestSyncBranchBlocksPushOfRevertedSubmodulePin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		strategy SyncBranchStrategy
		force    bool
	}{
		{name: "merge", strategy: SyncBranchMerge},
		{name: "rebase", strategy: SyncBranchRebase, force: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBranchSyncFixture(t, nil)
			_, shaA, shaB := createSubmodulePinHistory(t, f.cfg.Root)
			baseParent := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "main"))
			runGitTest(t, f.wt.Path, "reset", "--hard", baseParent)
			revertWorktreeSubmoduleTo(t, f.wt.Path, shaA)
			oldHead, err := f.wt.Head(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.wt.Push(ctx); err != nil {
				t.Fatalf("push inicial da branch: %v", err)
			}
			f.advanceMain(t, "main3.txt", "main3\n")
			f.run.BaseCommit = baseParent
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			remoteBefore := f.remoteHead(t)
			if remoteBefore != oldHead {
				t.Fatalf("remote inicial = %s, esperado oldHead %s", remoteBefore, oldHead)
			}

			res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: tc.strategy, Force: tc.force})
			if err == nil {
				t.Fatalf("SyncBranch = %+v; esperado erro de push bloqueado", res)
			}
			for _, want := range []string{"sub", shaA, shaB} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("erro %q não contém %q", err, want)
				}
			}
			if res.Result != "failed" {
				t.Fatalf("result = %+v", res)
			}
			if remote := f.remoteHead(t); remote != remoteBefore {
				t.Fatalf("remote mudou: %q -> %q", remoteBefore, remote)
			}
			head, err := f.wt.Head(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if head != oldHead {
				t.Fatalf("HEAD = %s, esperado oldHead %s", head, oldHead)
			}
			loaded := f.reload(t)
			if loaded.BranchSync == nil || loaded.BranchSync.Status != "failed" {
				t.Fatalf("BranchSync = %+v", loaded.BranchSync)
			}
			events := readEvents(t, f.cfg, f.run.ID)
			found := false
			for _, event := range events {
				if event["name"] == "branch.sync.failed" && event["stage"] == "push" {
					found = true
				}
			}
			if !found {
				t.Fatalf("evento branch.sync.failed stage=push ausente: %+v", events)
			}
		})
	}
}

func TestLocalDeliveryBlocksPromotionThatRevertsSubmodulePin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	_, shaA, shaB := createSubmodulePinHistory(t, repo)
	runGitTest(t, repo, "push", "origin", "main")
	mainSHA := strings.TrimSpace(runGitTest(t, repo, "rev-parse", "main"))
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.Merge = "auto"
	cfg.Codebase.Remote = "origin"

	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-local-pin", DeliveryModeLocal)
	revertWorktreeSubmoduleTo(t, wt.Path, shaA)
	run.BaseCommit = mainSHA
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	// A verificação deve usar o HEAD da branch da run (pin A), não a main do
	// repositório principal (pin B).
	if got := strings.TrimSpace(runGitTest(t, repo, "rev-parse", "main:sub")); got != shaB {
		t.Fatalf("main local pin = %s, esperado %s", got, shaB)
	}
	wtHead, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runGitTest(t, wt.Path, "rev-parse", "HEAD:sub")); got != shaA {
		t.Fatalf("worktree HEAD pin = %s, esperado %s", got, shaA)
	}

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.local-pin"})

	deliverErr := p.deliverLocal(ctx, run, trace, 0)
	if deliverErr == nil || !errors.Is(deliverErr, ErrDeliveryPending) {
		t.Fatalf("deliverLocal = %v; esperado ErrDeliveryPending", deliverErr)
	}
	for _, want := range []string{"sub", shaA, shaB} {
		if !strings.Contains(deliverErr.Error(), want) {
			t.Fatalf("erro %q não contém %q", deliverErr, want)
		}
	}
	if got := strings.TrimSpace(runGitTest(t, repo, "rev-parse", "main")); got != mainSHA {
		t.Fatalf("main local mudou: %s -> %s", mainSHA, got)
	}
	remoteAfter, err := worktreeRemoteSHA(t, repo, "origin", "main")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteAfter) != mainSHA {
		t.Fatalf("main remota mudou: %s -> %s", mainSHA, strings.TrimSpace(remoteAfter))
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Delivery == nil || loaded.Delivery.Status != "push_failed" {
		t.Fatalf("Delivery = %+v; esperado push_failed", loaded.Delivery)
	}
	if loaded.Status == "succeeded" {
		t.Fatalf("run.Status = succeeded; task não deveria ser concluída")
	}
	if headAfter, err := wt.Head(ctx); err != nil || headAfter != wtHead {
		t.Fatalf("HEAD da run mudou: %s -> %s (err=%v)", wtHead, headAfter, err)
	}
}
