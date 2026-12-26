package pipeline

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/worktree"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runGitTestErr(dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return out
}

func runGitTestErr(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func writeBranchSyncFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commitAllTest(t *testing.T, dir, message string) {
	t.Helper()
	runGitTest(t, dir, "add", "-A")
	runGitTest(t, dir, "commit", "-m", message)
}

type branchSyncFixture struct {
	pipeline *Pipeline
	cfg      *config.Config
	origin   string
	wt       *worktree.Worktree
	run      *RunState
}

func newBranchSyncFixture(t *testing.T, prep func(repo string)) *branchSyncFixture {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	origin := filepath.Join(base, "origin.git")
	runGitTest(t, base, "init", "--bare", origin)
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "init", "-b", "main")
	runGitTest(t, repo, "config", "user.email", "test@example.com")
	runGitTest(t, repo, "config", "user.name", "Test")
	writeBranchSyncFile(t, filepath.Join(repo, "README.md"), "# repo\n")
	if prep != nil {
		prep(repo)
	}
	commitAllTest(t, repo, "initial")
	runGitTest(t, repo, "remote", "add", "origin", origin)
	runGitTest(t, repo, "push", "-u", "origin", "main")
	runGitTest(t, repo, "remote", "set-head", "origin", "main")

	cfg := &config.Config{
		Root: repo,
		Defaults: config.Defaults{
			ClaimTTL: config.Duration(time.Hour),
		},
		Workspace: config.WorkspaceConfig{},
		Codebase: config.CodebaseConfig{
			Path:         repo,
			Remote:       "origin",
			TestCommands: []string{"true"},
		},
		Sources: map[string]config.SourceConfig{
			"folder": {Driver: "folder"},
		},
		Delivery: config.DeliveryConfig{ResolveConflicts: "auto"},
	}
	runID := "run-sync"
	wt, err := worktree.Create(ctx, repo, cfg.DataDir(), runID, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &RunState{
		ID:               runID,
		Task:             source.Task{Source: "folder", ExternalID: "task-" + runID, Title: runID, ClaimKey: "folder:task-" + runID},
		Source:           "folder",
		Ref:              source.Ref{Source: "folder", ID: "task-" + runID},
		Repo:             repo,
		Worktree:         wt.Path,
		Branch:           wt.Branch,
		BaseCommit:       wt.BaseCommit,
		BaseBranch:       "main",
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		Status:           "paused",
		Stage:            "deliver",
		Delivery: &DeliveryState{
			Provider: "github",
			Kind:     "pull_request",
			URL:      "https://example.test/pr/1",
			Branch:   wt.Branch,
			Status:   "waiting_ci",
		},
		Gates:     map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	return &branchSyncFixture{
		pipeline: New(cfg),
		cfg:      cfg,
		origin:   origin,
		wt:       wt,
		run:      run,
	}
}

func (f *branchSyncFixture) advanceMain(t *testing.T, name, content string) string {
	t.Helper()
	writeBranchSyncFile(t, filepath.Join(f.cfg.Root, name), content)
	commitAllTest(t, f.cfg.Root, "main: "+name)
	runGitTest(t, f.cfg.Root, "push", "origin", "main")
	return strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "HEAD"))
}

func (f *branchSyncFixture) reload(t *testing.T) *RunState {
	t.Helper()
	run, err := LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func (f *branchSyncFixture) remoteHead(t *testing.T) string {
	t.Helper()
	out := runGitTest(t, f.cfg.Root, "ls-remote", "origin", "refs/heads/"+f.wt.Branch)
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// advanceOriginBranchFile avança a branch no remote bare por um segundo clone,
// sem tocar nas refs de rastreamento do clone principal.
func advanceOriginBranchFile(t *testing.T, origin, branch, file, content, message string) string {
	t.Helper()
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	runGitTest(t, dir, "clone", "--branch", branch, origin, work)
	runGitTest(t, work, "config", "user.email", "test@example.com")
	runGitTest(t, work, "config", "user.name", "Test")
	writeBranchSyncFile(t, filepath.Join(work, file), content)
	commitAllTest(t, work, message)
	runGitTest(t, work, "push", "origin", branch)
	return strings.TrimSpace(runGitTest(t, work, "rev-parse", "HEAD"))
}

func TestSyncBranchRestrictedRefspecUsesRemoteHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	oldMain := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "refs/remotes/origin/main"))
	runGitTest(t, f.cfg.Root, "config", "--replace-all", "remote.origin.fetch", "+refs/heads/other:refs/remotes/origin/other")
	runGitTest(t, f.cfg.Root, "update-ref", "refs/remotes/origin/main", oldMain)
	beforeConfig := strings.TrimSpace(runGitTest(t, f.cfg.Root, "config", "--get-all", "remote.origin.fetch"))
	newMain := advanceOriginBranchFile(t, f.origin, "main", "remote-change.txt", "remote main\n", "advance main")
	if newMain == oldMain {
		t.Fatal("novo commit de main deveria diferir do antigo")
	}
	if got := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "refs/remotes/origin/main")); got != oldMain {
		t.Fatalf("ref de rastreamento deveria começar velha: %q, esperado %q", got, oldMain)
	}

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Result != "synced" || !res.Pushed {
		t.Fatalf("result = %+v", res)
	}
	if res.BaseCommit != newMain {
		t.Fatalf("BaseCommit = %q, esperado head remoto atual %q", res.BaseCommit, newMain)
	}
	contains, err := f.wt.Contains(ctx, newMain)
	if err != nil || !contains {
		t.Fatalf("new head não contém %q: %v", newMain, err)
	}
	if data, err := os.ReadFile(filepath.Join(f.wt.Path, "remote-change.txt")); err != nil || string(data) != "remote main\n" {
		t.Fatalf("remote-change.txt = %q, err=%v", data, err)
	}
	if afterConfig := strings.TrimSpace(runGitTest(t, f.cfg.Root, "config", "--get-all", "remote.origin.fetch")); afterConfig != beforeConfig {
		t.Fatalf("remote.origin.fetch mudou: %q -> %q", beforeConfig, afterConfig)
	}
}

func TestSyncBranchMergeCleanUpdatesStateAndDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	mainCommit := f.advanceMain(t, "change.txt", "main change\n")

	oldHead, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Result != "synced" || !res.Pushed || res.AlreadyMerged {
		t.Fatalf("result = %+v", res)
	}
	if res.NewHead == oldHead {
		t.Fatal("new head não mudou")
	}
	contains, err := f.wt.Contains(ctx, mainCommit)
	if err != nil || !contains {
		t.Fatalf("new head não contém origin/main: %v", err)
	}
	run := f.reload(t)
	if run.BaseCommit != mainCommit || res.BaseCommit != mainCommit {
		t.Fatalf("BaseCommit = %q res = %q, esperado %q", run.BaseCommit, res.BaseCommit, mainCommit)
	}
	if run.CIFix == nil || run.CIFix.LastHead != res.NewHead || run.CIFix.LastHeadSource != "branch_sync" {
		t.Fatalf("CIFix = %+v, NewHead = %s", run.CIFix, res.NewHead)
	}
	if run.Delivery == nil || run.Delivery.Status != "waiting_ci" {
		t.Fatalf("Delivery = %+v", run.Delivery)
	}
	if run.BranchSync == nil || run.BranchSync.Status != "synced" || run.BranchSync.FromHead != oldHead || run.BranchSync.ToHead != res.NewHead {
		t.Fatalf("BranchSync = %+v", run.BranchSync)
	}
	if f.remoteHead(t) != res.NewHead {
		t.Fatalf("remote = %s, esperado %s", f.remoteHead(t), res.NewHead)
	}

	events := readEvents(t, f.cfg, f.run.ID)
	if indexOfEvent(events, "branch.sync.start") < 0 || indexOfEvent(events, "branch.synced") < 0 {
		t.Fatalf("eventos = %+v", events)
	}
	if indexOfEvent(events, "branch.sync.start") > indexOfEvent(events, "branch.synced") {
		t.Fatalf("branch.sync.start deveria vir antes de branch.synced: %+v", events)
	}
	if staleHead(prStatus{State: "OPEN", HeadRefOid: res.NewHead}, run.CIFix.LastHead) {
		t.Fatalf("fixedHead ainda stale após sync")
	}
	if !staleHead(prStatus{State: "OPEN", HeadRefOid: oldHead}, run.CIFix.LastHead) {
		t.Fatalf("head antigo deveria ser stale")
	}
}

func TestSyncBranchAlreadyCurrentIsIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	oldHead, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := f.reload(t)
	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Result != "already_current" || res.NewHead != oldHead || res.Pushed {
		t.Fatalf("result = %+v", res)
	}
	after := f.reload(t)
	if after.BaseCommit != before.BaseCommit || after.CIFix != nil {
		t.Fatalf("estado mudou: antes=%+v depois=%+v", before, after)
	}
	if after.Delivery.Status != before.Delivery.Status {
		t.Fatalf("Delivery mudou: %s -> %s", before.Delivery.Status, after.Delivery.Status)
	}
	if after.BranchSync == nil || after.BranchSync.Status != "already_current" {
		t.Fatalf("BranchSync = %+v", after.BranchSync)
	}
	if indexOfEvent(readEvents(t, f.cfg, f.run.ID), "branch.sync.noop") < 0 {
		t.Fatal("evento branch.sync.noop ausente")
	}
}

func TestSyncBranchConflictFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	f.cfg.Delivery.ResolveConflicts = "off"
	writeBranchSyncFile(t, filepath.Join(f.wt.Path, "conflict.txt"), "feature\n")
	commitAllTest(t, f.wt.Path, "feature change")
	oldHead, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := f.reload(t)
	f.advanceMain(t, "conflict.txt", "main\n")
	remoteBefore := f.remoteHead(t)

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err == nil {
		t.Fatal("conflito deveria retornar erro")
	}
	if res.Result != "conflict" || len(res.ConflictFiles) == 0 {
		t.Fatalf("result = %+v", res)
	}
	head, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if head != oldHead {
		t.Fatalf("HEAD = %s, esperado oldHead %s", head, oldHead)
	}
	after := f.reload(t)
	if after.BaseCommit != before.BaseCommit || after.CIFix != nil {
		t.Fatalf("estado mudou em conflito: %+v", after)
	}
	if after.BranchSync == nil || after.BranchSync.Status != "conflict" {
		t.Fatalf("BranchSync = %+v", after.BranchSync)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("remoto mudou em conflito: %s -> %s", remoteBefore, f.remoteHead(t))
	}
	if indexOfEvent(readEvents(t, f.cfg, f.run.ID), "branch.sync.conflict") < 0 {
		t.Fatal("evento branch.sync.conflict ausente")
	}
}

func TestSyncBranchTestsFailBeforePush(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	if err := f.wt.Push(ctx); err != nil {
		t.Fatal(err)
	}
	oldHead, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.Codebase.TestCommands = []string{"false"}
	f.advanceMain(t, "change.txt", "main change\n")
	before := f.reload(t)
	remoteBefore := f.remoteHead(t)

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err == nil {
		t.Fatal("testes falhando deveriam retornar erro")
	}
	if res.Result != "failed" {
		t.Fatalf("result = %+v", res)
	}
	head, err := f.wt.Head(ctx)
	if err != nil || head != oldHead {
		t.Fatalf("HEAD = %s err=%v, esperado %s", head, err, oldHead)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("push deveria ter sido bloqueado: %s -> %s", remoteBefore, f.remoteHead(t))
	}
	after := f.reload(t)
	if after.BaseCommit != before.BaseCommit || after.CIFix != nil {
		t.Fatalf("estado sincronizado não deveria mudar: %+v", after)
	}
	if after.BranchSync == nil || after.BranchSync.Status != "failed" {
		t.Fatalf("BranchSync = %+v", after.BranchSync)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if indexOfEvent(events, "branch.sync.failed") < 0 {
		t.Fatalf("evento branch.sync.failed ausente: %+v", events)
	}
}

func TestSyncBranchAlreadyMerged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("succeeded com PRMerged", func(t *testing.T) {
		f := newBranchSyncFixture(t, nil)
		f.run.Status = "succeeded"
		f.run.PRMerged = true
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		head, _ := f.wt.Head(ctx)
		res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
		if err != nil {
			t.Fatalf("sync: %v", err)
		}
		if res.Result != "already_merged" || !res.AlreadyMerged {
			t.Fatalf("result = %+v", res)
		}
		after := f.reload(t)
		if after.BranchSync == nil || after.BranchSync.Status != "already_merged" {
			t.Fatalf("BranchSync = %+v", after.BranchSync)
		}
		newHead, _ := f.wt.Head(ctx)
		if newHead != head {
			t.Fatalf("worktree alterada: %s -> %s", head, newHead)
		}
		events := readEvents(t, f.cfg, f.run.ID)
		if indexOfEvent(events, "branch.sync.already_merged") < 0 {
			t.Fatalf("evento branch.sync.already_merged ausente: %+v", events)
		}
	})

	t.Run("paused com delivery merged", func(t *testing.T) {
		f := newBranchSyncFixture(t, nil)
		f.run.Delivery.Status = "merged"
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
		if err != nil || res.Result != "already_merged" {
			t.Fatalf("result = %+v err=%v", res, err)
		}
		if f.reload(t).Delivery.Status != "merged" {
			t.Fatalf("Delivery foi alterado")
		}
	})

	t.Run("worktree ausente", func(t *testing.T) {
		f := newBranchSyncFixture(t, nil)
		missing := filepath.Join(f.cfg.Root, "worktree-ausente")
		f.run.Worktree = missing
		f.run.PRMerged = true
		f.run.Delivery.Status = "merged"
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		before := f.reload(t)
		res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
		if err != nil {
			t.Fatalf("already_merged sem worktree não deveria falhar: %v", err)
		}
		if res.Result != "already_merged" || !res.AlreadyMerged {
			t.Fatalf("result = %+v", res)
		}
		if res.OldHead != "" || res.NewHead != "" {
			t.Fatalf("head lido de worktree ausente: OldHead=%q NewHead=%q", res.OldHead, res.NewHead)
		}
		if _, statErr := os.Stat(missing); !os.IsNotExist(statErr) {
			t.Fatalf("worktree não deveria ser criado: %v", statErr)
		}
		after := f.reload(t)
		if after.BranchSync == nil || after.BranchSync.Status != "already_merged" {
			t.Fatalf("BranchSync = %+v", after.BranchSync)
		}
		if after.BaseCommit != before.BaseCommit || after.CIFix != nil {
			t.Fatalf("estado de sincronização mudou: antes=%+v depois=%+v", before, after)
		}
		if after.Delivery == nil || after.Delivery.Status != "merged" {
			t.Fatalf("Delivery foi alterado: %+v", after.Delivery)
		}
		events := readEvents(t, f.cfg, f.run.ID)
		if indexOfEvent(events, "branch.sync.already_merged") < 0 {
			t.Fatalf("evento branch.sync.already_merged ausente: %+v", events)
		}
	})
}

func TestSyncBranchGuardsDoNotMutateRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(t *testing.T, f *branchSyncFixture)
	}{
		{
			name: "worktree ausente",
			setup: func(t *testing.T, f *branchSyncFixture) {
				f.run.Worktree = filepath.Join(f.cfg.Root, "does-not-exist")
			},
		},
		{
			name: "worktree sujo",
			setup: func(t *testing.T, f *branchSyncFixture) {
				writeBranchSyncFile(t, filepath.Join(f.wt.Path, "untracked.txt"), "dirty\n")
			},
		},
		{
			name: "run não pausada",
			setup: func(t *testing.T, f *branchSyncFixture) {
				f.run.Status = "running"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBranchSyncFixture(t, nil)
			tc.setup(t, f)
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			before := f.reload(t)
			res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
			if err == nil || res.Result != "failed" {
				t.Fatalf("result = %+v err=%v", res, err)
			}
			after := f.reload(t)
			if after.BaseCommit != before.BaseCommit || after.BranchSync != nil || after.CIFix != nil {
				t.Fatalf("run.json mudou em %s: %+v", tc.name, after)
			}
			if f.remoteHead(t) != "" {
				t.Fatalf("não deveria ter push em %s", tc.name)
			}
		})
	}
}

func TestSyncBranchDeliveryLocalAndPreDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("local limpa review", func(t *testing.T) {
		f := newBranchSyncFixture(t, nil)
		f.run.Delivery = &DeliveryState{
			Provider:       "local",
			Kind:           "local",
			Branch:         f.wt.Branch,
			Status:         "manual_review",
			ReviewMain:     "abc",
			ReviewDiffHash: "def",
		}
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		f.advanceMain(t, "change.txt", "main change\n")
		if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge}); err != nil {
			t.Fatal(err)
		}
		delivery := f.reload(t).Delivery
		if delivery.Status != "manual_review" || delivery.ReviewMain != "" || delivery.ReviewDiffHash != "" {
			t.Fatalf("delivery = %+v", delivery)
		}
	})

	t.Run("pré-delivery mantém delivery", func(t *testing.T) {
		f := newBranchSyncFixture(t, nil)
		f.run.Stage = "architect"
		f.run.Status = "paused"
		f.run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", Status: "manual_review", Branch: f.wt.Branch}
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		f.advanceMain(t, "change.txt", "main change\n")
		if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge}); err != nil {
			t.Fatal(err)
		}
		delivery := f.reload(t).Delivery
		if delivery.Status != "manual_review" {
			t.Fatalf("delivery = %+v", delivery)
		}
	})
}

func TestSyncBranchRebase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	writeBranchSyncFile(t, filepath.Join(f.wt.Path, "feature.txt"), "feature\n")
	commitAllTest(t, f.wt.Path, "feature")
	mainCommit := f.advanceMain(t, "main.txt", "main\n")

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchRebase, Force: true})
	if err != nil {
		t.Fatalf("rebase sync: %v", err)
	}
	if res.Result != "synced" || !res.Pushed {
		t.Fatalf("result = %+v", res)
	}
	contains, err := f.wt.Contains(ctx, mainCommit)
	if err != nil || !contains {
		t.Fatalf("rebase não incluiu main: %v", err)
	}
	if f.remoteHead(t) != res.NewHead {
		t.Fatalf("remote não reescrito: %s != %s", f.remoteHead(t), res.NewHead)
	}
}

func TestSyncBranchValidation(t *testing.T) {
	t.Parallel()
	if _, err := NormalizeSyncBranchStrategy(""); err != nil {
		t.Fatal(err)
	}
	if strategy, err := NormalizeSyncBranchStrategy("rebase"); err != nil || strategy != SyncBranchRebase {
		t.Fatalf("strategy = %q err=%v", strategy, err)
	}
	if _, err := NormalizeSyncBranchStrategy("squash"); err == nil {
		t.Fatal("strategy inválido deveria falhar")
	}
	if err := ValidateSyncBranchOptions(SyncBranchRebase, false); err == nil || !strings.Contains(err.Error(), "force") {
		t.Fatalf("rebase sem force: %v", err)
	}
	if err := ValidateSyncBranchOptions(SyncBranchMerge, true); err == nil || !strings.Contains(err.Error(), "force") {
		t.Fatalf("merge com force: %v", err)
	}
	if err := ValidateSyncBranchOptions(SyncBranchMerge, false); err != nil {
		t.Fatal(err)
	}
}

func readEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "events.jsonl"))
	if err != nil {
		t.Fatalf("lendo eventos: %v", err)
	}
	var events []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("evento inválido %q: %v", line, err)
		}
		events = append(events, entry)
	}
	return events
}

func indexOfEvent(events []map[string]any, name string) int {
	for i, event := range events {
		if event["name"] == name {
			return i
		}
	}
	return -1
}

func installFakeGH(t *testing.T, payload string, fail bool) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(dir, "status.json")
	if err := os.WriteFile(fixture, []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	exit := "0"
	if fail {
		exit = "1"
	}
	script := "#!/bin/sh\ncat \"$GH_FIXTURE\"\nexit " + exit + "\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GH_FIXTURE", fixture)
}

func TestSyncBranchAlreadyMergedRemoteGitHub(t *testing.T) {
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	f.cfg.Sources["github"] = config.SourceConfig{Driver: "github"}
	f.run.Source = "github"
	f.run.PRURL = "https://example.test/pr/9"
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	installFakeGH(t, `{"state":"MERGED"}`, false)
	head, _ := f.wt.Head(ctx)
	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Result != "already_merged" || !res.AlreadyMerged {
		t.Fatalf("result = %+v", res)
	}
	if newHead, _ := f.wt.Head(ctx); newHead != head {
		t.Fatalf("worktree alterada: %s -> %s", head, newHead)
	}
	if f.reload(t).BranchSync == nil || f.reload(t).BranchSync.Status != "already_merged" {
		t.Fatalf("BranchSync = %+v", f.reload(t).BranchSync)
	}
}

func TestSyncBranchRemoteGitHubFailureIsClosed(t *testing.T) {
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	f.cfg.Sources["github"] = config.SourceConfig{Driver: "github"}
	f.run.Source = "github"
	f.run.PRURL = "https://example.test/pr/9"
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	installFakeGH(t, `{"state":"OPEN"}`, true)
	before := f.reload(t)
	head, _ := f.wt.Head(ctx)
	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err == nil || res.Result != "failed" {
		t.Fatalf("result = %+v err=%v", res, err)
	}
	if newHead, _ := f.wt.Head(ctx); newHead != head {
		t.Fatalf("worktree alterada em falha do gh: %s -> %s", head, newHead)
	}
	after := f.reload(t)
	if after.BranchSync != nil || after.BaseCommit != before.BaseCommit || after.CIFix != nil {
		t.Fatalf("estado mudou em falha do gh: %+v", after)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if indexOfEvent(events, "branch.sync.failed") < 0 {
		t.Fatalf("evento branch.sync.failed ausente: %+v", events)
	}
}

func installConflictResolver(t *testing.T, f *branchSyncFixture, file, content string) {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "resolve.sh")
	quoted := "'" + strings.ReplaceAll(content, "'", `'\''`) + "'"
	body := "#!/bin/sh\nprintf '%s\\n' " + quoted + " > \"$PWD/" + file + "\"\nprintf 'DECISION: RESOLVED\\n'\n"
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

func (f *branchSyncFixture) causeConflict(t *testing.T, feature, main string) string {
	t.Helper()
	writeBranchSyncFile(t, filepath.Join(f.wt.Path, "conflict.txt"), feature)
	commitAllTest(t, f.wt.Path, "feature change")
	head, err := f.wt.Head(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.advanceMain(t, "conflict.txt", main)
	return head
}

func TestSyncBranchBudgetPropagation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	setup := func(t *testing.T) *branchSyncFixture {
		f := newBranchSyncFixture(t, func(repo string) {
			writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
		})
		installConflictResolver(t, f, "conflict.txt", "resolved\n")
		return f
	}

	t.Run("budget excedido chega à resolução de conflito", func(t *testing.T) {
		f := setup(t)
		f.causeConflict(t, "feature\n", "main\n")
		f.run.Usage.CostUSD = 5
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, BudgetUSD: 1})
		if err == nil {
			t.Fatal("budget excedido deveria falhar")
		}
		if !strings.Contains(err.Error(), "orçamento") {
			t.Fatalf("erro = %v; esperado erro de orçamento (BudgetUSD não propagado)", err)
		}
		if res.Result != "conflict" {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("budget zero não limita", func(t *testing.T) {
		f := setup(t)
		f.causeConflict(t, "feature\n", "main\n")
		f.run.Usage.CostUSD = 5
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, BudgetUSD: 0})
		if err != nil {
			t.Fatalf("budget 0 não deveria limitar: %v", err)
		}
		if res.Result != "synced" || !res.Pushed {
			t.Fatalf("result = %+v", res)
		}
		called := false
		for _, event := range readEvents(t, f.cfg, f.run.ID) {
			if event["name"] == "engine.call" && event["step"] == "conflict" {
				called = true
			}
		}
		if !called {
			t.Fatal("engine de resolução não foi chamado com budget 0")
		}
	})
}

func TestSyncBranchConflictResolvedTestsFailBeforePush(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved\n")
	oldHead := f.causeConflict(t, "feature\n", "main\n")
	f.cfg.Codebase.TestCommands = []string{"false"}
	remoteBefore := f.remoteHead(t)
	before := f.reload(t)

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err == nil {
		t.Fatal("testes falhando deveriam retornar erro")
	}
	if res.Result != "failed" {
		t.Fatalf("result = %+v", res)
	}
	head, err := f.wt.Head(ctx)
	if err != nil || head != oldHead {
		t.Fatalf("HEAD = %s err=%v, esperado oldHead %s", head, err, oldHead)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("push deveria ter sido bloqueado: %s -> %s", remoteBefore, f.remoteHead(t))
	}
	after := f.reload(t)
	if after.BaseCommit != before.BaseCommit || after.CIFix != nil {
		t.Fatalf("estado sincronizado não deveria mudar: %+v", after)
	}
	if after.BranchSync == nil || after.BranchSync.Status != "failed" {
		t.Fatalf("BranchSync = %+v", after.BranchSync)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if indexOfEvent(events, "branch.sync.failed") < 0 {
		t.Fatalf("evento branch.sync.failed ausente: %+v", events)
	}
}

func TestSyncBranchRebaseConflictFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	oldHead := f.causeConflict(t, "feature\n", "main\n")
	remoteBefore := f.remoteHead(t)
	before := f.reload(t)

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchRebase, Force: true})
	if err == nil {
		t.Fatal("conflito de rebase deveria retornar erro")
	}
	if res.Result != "conflict" || len(res.ConflictFiles) == 0 {
		t.Fatalf("result = %+v", res)
	}
	head, err := f.wt.Head(ctx)
	if err != nil || head != oldHead {
		t.Fatalf("HEAD = %s err=%v, esperado oldHead %s", head, err, oldHead)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("remoto mudou em conflito de rebase: %s -> %s", remoteBefore, f.remoteHead(t))
	}
	after := f.reload(t)
	if after.BaseCommit != before.BaseCommit || after.CIFix != nil {
		t.Fatalf("estado mudou em conflito de rebase: %+v", after)
	}
	if after.BranchSync == nil || after.BranchSync.Status != "conflict" {
		t.Fatalf("BranchSync = %+v", after.BranchSync)
	}
	if indexOfEvent(readEvents(t, f.cfg, f.run.ID), "branch.sync.conflict") < 0 {
		t.Fatal("evento branch.sync.conflict ausente")
	}
}

func TestSyncBranchAwaitAndMergePRUsesSyncedHead(t *testing.T) {
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	newHead, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	no := false
	f.cfg.Delivery.RequireCI = &no
	f.cfg.Delivery.CITimeout = config.Duration(50 * time.Millisecond)
	f.cfg.Delivery.CIPollInterval = config.Duration(time.Millisecond)
	f.run.CIFix = &CIFixState{LastHead: newHead}
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	payload := `{"state":"OPEN","mergeable":"MERGEABLE","headRefOid":"` + newHead + `"}`
	installFakeGH(t, payload, false)

	if err := f.pipeline.awaitAndMergePR(ctx, f.run, nil, 0, false); err != nil {
		t.Fatalf("awaitAndMergePR travou no fixedHead ou falhou: %v", err)
	}
	if !f.run.PRMerged {
		t.Fatal("PR não foi mergeado")
	}
}
