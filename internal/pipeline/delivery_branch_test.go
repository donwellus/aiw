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

func setupBranchRenameFixture(t *testing.T, runID string) (*Pipeline, *config.Config, *RunState, *worktree.Worktree) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "demo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "init", "-b", "main")
	runTestGit(t, repo, "config", "user.email", "test@example.com")
	runTestGit(t, repo, "config", "user.name", "Test")
	writeTestFile(t, filepath.Join(repo, "README.md"), "# demo\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "initial")
	bare := filepath.Join(root, "origin.git")
	runTestGit(t, root, "init", "--bare", bare)
	runTestGit(t, repo, "remote", "add", "origin", bare)

	cfg := &config.Config{Root: root}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	wt, err := worktree.CreateWithBranch(context.Background(), repo, cfg.DataDir(), runID, "", "aiw/"+runID)
	if err != nil {
		t.Fatal(err)
	}
	wt.Remote = "origin"
	run := &RunState{ID: runID, Repo: repo, Worktree: wt.Path, Branch: wt.Branch}
	if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
		t.Fatal(err)
	}
	return p, cfg, run, wt
}

func TestMaybeRenameRunBranchSafe(t *testing.T) {
	t.Parallel()
	p, cfg, run, wt := setupBranchRenameFixture(t, "run-1")
	if err := p.maybeRenameRunBranch(context.Background(), run, wt, "hotfix/run-1"); err != nil {
		t.Fatal(err)
	}
	if run.Branch != "hotfix/run-1" || wt.Branch != "hotfix/run-1" {
		t.Fatalf("branch = %q/%q", run.Branch, wt.Branch)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Branch != "hotfix/run-1" {
		t.Fatalf("run.json branch = %q", loaded.Branch)
	}
	event := lastPRMetaEvent(t, cfg, run.ID, "delivery.branch_renamed")
	if event == nil || event["from"] != "aiw/run-1" || event["to"] != "hotfix/run-1" {
		t.Fatalf("evento = %+v", event)
	}
}

func TestMaybeRenameRunBranchSkips(t *testing.T) {
	t.Parallel()
	t.Run("pr existente", func(t *testing.T) {
		p, cfg, run, wt := setupBranchRenameFixture(t, "run-2")
		run.PRURL = "https://github.com/o/r/pull/1"
		if err := p.maybeRenameRunBranch(context.Background(), run, wt, "fix/run-2"); err != nil {
			t.Fatal(err)
		}
		assertRenameSkipped(t, cfg, run, "pr_exists", "aiw/run-2")
	})
	t.Run("branch publicada", func(t *testing.T) {
		p, cfg, run, wt := setupBranchRenameFixture(t, "run-3")
		runTestGit(t, wt.Path, "push", "origin", "aiw/run-3")
		if err := p.maybeRenameRunBranch(context.Background(), run, wt, "fix/run-3"); err != nil {
			t.Fatal(err)
		}
		assertRenameSkipped(t, cfg, run, "branch_published", "aiw/run-3")
	})
	t.Run("destino existe", func(t *testing.T) {
		p, cfg, run, wt := setupBranchRenameFixture(t, "run-4")
		runTestGit(t, wt.Repo, "branch", "fix/run-4")
		if err := p.maybeRenameRunBranch(context.Background(), run, wt, "fix/run-4"); err != nil {
			t.Fatal(err)
		}
		assertRenameSkipped(t, cfg, run, "target_exists", "aiw/run-4")
	})
	t.Run("destino existe no remoto", func(t *testing.T) {
		p, cfg, run, wt := setupBranchRenameFixture(t, "run-4r")
		runTestGit(t, wt.Path, "push", "origin", "aiw/run-4r:fix/run-4r")
		if err := p.maybeRenameRunBranch(context.Background(), run, wt, "fix/run-4r"); err != nil {
			t.Fatal(err)
		}
		assertRenameSkipped(t, cfg, run, "target_exists", "aiw/run-4r")
	})
	t.Run("detached head", func(t *testing.T) {
		p, cfg, run, wt := setupBranchRenameFixture(t, "run-5")
		sha := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD"))
		runTestGit(t, wt.Path, "checkout", "--detach", sha)
		if err := p.maybeRenameRunBranch(context.Background(), run, wt, "fix/run-5"); err != nil {
			t.Fatal(err)
		}
		assertRenameSkipped(t, cfg, run, "detached_head", "aiw/run-5")
	})
	t.Run("branch fora do padrao", func(t *testing.T) {
		p, cfg, run, wt := setupBranchRenameFixture(t, "run-6")
		run.Branch = "feature/outra"
		wt.Branch = "feature/outra"
		if err := p.maybeRenameRunBranch(context.Background(), run, wt, "fix/run-6"); err != nil {
			t.Fatal(err)
		}
		assertRenameSkipped(t, cfg, run, "not_run_branch", "feature/outra")
	})
	t.Run("remote indisponivel", func(t *testing.T) {
		p, cfg, run, wt := setupBranchRenameFixture(t, "run-7")
		runTestGit(t, wt.Repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
		if err := p.maybeRenameRunBranch(context.Background(), run, wt, "fix/run-7"); err != nil {
			t.Fatal(err)
		}
		assertRenameSkipped(t, cfg, run, "remote_error", "aiw/run-7")
	})
}

func assertRenameSkipped(t *testing.T, cfg *config.Config, run *RunState, reason, wantBranch string) {
	t.Helper()
	if run.Branch != wantBranch {
		t.Fatalf("branch = %q, esperado %q", run.Branch, wantBranch)
	}
	event := lastPRMetaEvent(t, cfg, run.ID, "delivery.branch_rename_skipped")
	if event == nil || event["reason"] != reason {
		t.Fatalf("evento = %+v, esperado reason=%s", event, reason)
	}
}

func TestMaybeRenameRunBranchPersistRollback(t *testing.T) {
	t.Parallel()
	p, cfg, run, wt := setupBranchRenameFixture(t, "run-8")
	calls := 0
	p.saveRunFn = func(r *RunState, dir string) error {
		calls++
		if calls == 1 {
			return errors.New("disco cheio")
		}
		return saveRun(r, dir)
	}
	if err := p.maybeRenameRunBranch(context.Background(), run, wt, "fix/run-8"); err != nil {
		t.Fatal(err)
	}
	if run.Branch != "aiw/run-8" || wt.Branch != "aiw/run-8" {
		t.Fatalf("rollback não restaurou: %q/%q", run.Branch, wt.Branch)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Branch != "aiw/run-8" {
		t.Fatalf("run.json = %q", loaded.Branch)
	}
	event := lastPRMetaEvent(t, cfg, run.ID, "delivery.branch_rename_skipped")
	if event == nil || event["reason"] != "rename_error" || event["phase"] != "persist" {
		t.Fatalf("evento = %+v", event)
	}
}

func TestMaybeRenameRunBranchPersistRetryKeepsNewBranch(t *testing.T) {
	t.Parallel()
	p, cfg, run, wt := setupBranchRenameFixture(t, "run-9")
	saveCalls := 0
	p.saveRunFn = func(r *RunState, dir string) error {
		saveCalls++
		if saveCalls == 1 {
			return errors.New("falha transitória")
		}
		return saveRun(r, dir)
	}
	renameCalls := 0
	p.renameBranchFn = func(ctx context.Context, w *worktree.Worktree, branch string) error {
		renameCalls++
		if renameCalls == 2 {
			return errors.New("rollback falhou")
		}
		return w.RenameBranch(ctx, branch)
	}
	if err := p.maybeRenameRunBranch(context.Background(), run, wt, "fix/run-9"); err != nil {
		t.Fatal(err)
	}
	if run.Branch != "fix/run-9" || wt.Branch != "fix/run-9" {
		t.Fatalf("branch = %q/%q", run.Branch, wt.Branch)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Branch != "fix/run-9" {
		t.Fatalf("run.json = %q", loaded.Branch)
	}
	event := lastPRMetaEvent(t, cfg, run.ID, "delivery.branch_renamed")
	if event == nil || event["persist_retry"] != true {
		t.Fatalf("evento = %+v", event)
	}
}

func TestRunBranchPrefixTypeUsesTaskTitle(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		title string
		want  string
	}{
		{"fix", "fix(ethos): corrige fluxo", "fix/"},
		{"hotfix", "hotfix: corrige incidente", "hotfix/"},
		{"feat com bang", "feat(api)!: adiciona recurso", "feat/"},
		{"feat", "feat: adiciona recurso", "feat/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
			task.Title = tc.title
			cfg.Delivery.BranchPrefix = "type"
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()
			seam := installPRSeam(p, "https://github.com/owner/repo/pull/301")
			res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
			if !errors.Is(err, ErrDeliveryPending) || res == nil {
				t.Fatalf("Run = %+v, %v", res, err)
			}
			run, err := LoadRun(cfg, res.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if run.Branch != tc.want+run.ID {
				t.Fatalf("branch = %q, esperado %q", run.Branch, tc.want+run.ID)
			}
			if filepath.Base(run.Worktree) != run.ID {
				t.Fatalf("worktree = %q", run.Worktree)
			}
			if seam.Head != tc.want+run.ID {
				t.Fatalf("head = %q", seam.Head)
			}
		})
	}
}

func TestRunBranchPrefixTypeRenamesBeforePush(t *testing.T) {
	t.Setenv("AIW_FAKE_PR_PREEXISTING", "title: hotfix: corrige incidente\n\nCorpo.\n")
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	cfg.Delivery.PRMeta = "agent"
	cfg.Delivery.BranchPrefix = "type"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/300")
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	want := "hotfix/" + run.ID
	if run.Branch != want {
		t.Fatalf("branch = %q, esperado %q", run.Branch, want)
	}
	if seam.Head != want {
		t.Fatalf("head da seam = %q, esperado %q", seam.Head, want)
	}
	if event := lastPRMetaEvent(t, cfg, run.ID, "delivery.branch_renamed"); event == nil {
		t.Fatal("evento delivery.branch_renamed ausente")
	}
}

func TestRunBranchPrefixAiwNeverRenames(t *testing.T) {
	t.Setenv("AIW_FAKE_PR_PREEXISTING", "title: hotfix: corrige incidente\n\nCorpo.\n")
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	cfg.Delivery.PRMeta = "agent"
	cfg.Delivery.BranchPrefix = "aiw"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/302")
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Branch != "aiw/"+run.ID {
		t.Fatalf("branch = %q, esperado aiw/%s", run.Branch, run.ID)
	}
	if seam.Head != run.Branch {
		t.Fatalf("head = %q, esperado %q", seam.Head, run.Branch)
	}
	if lastPRMetaEvent(t, cfg, run.ID, "delivery.branch_renamed") != nil {
		t.Fatal("branch_prefix aiw não pode renomear")
	}
	if lastPRMetaEvent(t, cfg, run.ID, "delivery.branch_rename_skipped") != nil {
		t.Fatal("branch_prefix aiw não pode nem avaliar rename")
	}
}

func TestRunPRMetaFallbackDoesNotRenameBranch(t *testing.T) {
	t.Setenv("AIW_FAKE_PR_META", "-")
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	task.Title = "feat(api): adiciona recurso"
	cfg.Delivery.PRMeta = "agent"
	cfg.Delivery.BranchPrefix = "type"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/303")
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Branch != "feat/"+run.ID {
		t.Fatalf("fallback não pode renomear: branch = %q", run.Branch)
	}
	if seam.Head != run.Branch {
		t.Fatalf("head = %q, esperado %q", seam.Head, run.Branch)
	}
	if lastPRMetaEvent(t, cfg, run.ID, "delivery.branch_renamed") != nil {
		t.Fatal("fallback não pode emitir delivery.branch_renamed")
	}
	if lastPRMetaEvent(t, cfg, run.ID, "delivery.branch_rename_skipped") != nil {
		t.Fatal("fallback não pode emitir delivery.branch_rename_skipped")
	}
}

func TestResumeUsesPersistedBranchWithoutRecalculating(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	task.Title = "fix(ethos): corrige fluxo"
	cfg.Delivery.BranchPrefix = "type"
	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-resume-branch", DeliveryModeNone)
	persisted := "hotfix/" + run.ID
	runTestGit(t, wt.Path, "branch", "-m", persisted)
	run.Branch = persisted
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res == nil || res.Status != "succeeded" {
		t.Fatalf("resultado = %+v", res)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Branch != persisted {
		t.Fatalf("Resume recalculou a branch: %q, esperado %q", loaded.Branch, persisted)
	}
	current := strings.TrimSpace(runTestGit(t, loaded.Worktree, "branch", "--show-current"))
	if current != persisted {
		t.Fatalf("branch no worktree = %q, esperado %q", current, persisted)
	}
}
