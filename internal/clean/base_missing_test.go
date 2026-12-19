package clean

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

// setupRemoteOnlyBase cria a base apenas em refs/remotes/<remote>/<base>,
// sem branch local correspondente, e persiste a configuração na run.
func setupRemoteOnlyBase(t *testing.T, cfg *config.Config, run *pipeline.RunState, remote, base, baseSHA string) {
	t.Helper()
	if baseSHA == "" {
		baseSHA = strings.TrimSpace(runGit(t, cfg.Root, "rev-parse", "main"))
	}
	runGit(t, cfg.Root, "update-ref", "refs/remotes/"+remote+"/"+base, baseSHA)
	run.BaseBranch = base
	run.CodebaseRemote = remote
	run.CodebaseProvider = "github"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
}

func TestRunSquashDeliveredWithoutLocalBase(t *testing.T) {
	cases := []struct {
		name     string
		delivery *pipeline.DeliveryState
		prMerged bool
	}{
		{name: "pr_merged", prMerged: true},
		{name: "delivery_merged", delivery: &pipeline.DeliveryState{Status: "merged"}},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/run", func(t *testing.T) {
			cfg, store := newCleanProject(t)
			ctx := context.Background()
			run := addRun(t, cfg, store, "run-remote-squash", "task-remote-squash", "succeeded", runOptions{commit: true})
			baseSHA := strings.TrimSpace(runGit(t, cfg.Root, "rev-parse", "main"))
			setupRemoteOnlyBase(t, cfg, run, "upstream", "release", baseSHA)
			squashMerge(t, cfg.Root, run.Branch, "squash remote")
			markDelivered(t, cfg, run, tc.delivery, tc.prMerged)

			result, err := Run(ctx, cfg, store, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if result.Summary.BranchesDeleted != 1 || result.Summary.Errors != 0 {
				t.Fatalf("resumo inesperado: %+v %v", result.Summary, result.Errors)
			}
			action := findAction(t, result, run.ID)
			if action.BranchAction != "delete" || action.Error != "" || !strings.Contains(action.Reason, "entregue (squash)") {
				t.Fatalf("ação inesperada: %+v", action)
			}
			if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || ok {
				t.Fatalf("branch entregue ainda existe: %v %v", ok, err)
			}
		})
		t.Run(tc.name+"/dry-run", func(t *testing.T) {
			cfg, store := newCleanProject(t)
			ctx := context.Background()
			run := addRun(t, cfg, store, "run-remote-squash-dry", "task-remote-squash-dry", "succeeded", runOptions{commit: true})
			baseSHA := strings.TrimSpace(runGit(t, cfg.Root, "rev-parse", "main"))
			setupRemoteOnlyBase(t, cfg, run, "upstream", "release", baseSHA)
			squashMerge(t, cfg.Root, run.Branch, "squash remote dry")
			markDelivered(t, cfg, run, tc.delivery, tc.prMerged)

			result, err := Run(ctx, cfg, store, Options{DryRun: true})
			if err != nil {
				t.Fatal(err)
			}
			if result.Summary.Errors != 0 {
				t.Fatalf("dry-run com erro: %+v %v", result.Summary, result.Errors)
			}
			action := findAction(t, result, run.ID)
			if action.BranchAction != "delete" || action.Error != "" {
				t.Fatalf("ação dry-run inesperada: %+v", action)
			}
			if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
				t.Fatalf("dry-run removeu branch: %v %v", ok, err)
			}
		})
	}
}

func TestRunMergedRemoteBaseWithoutLocalBase(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	run := addRun(t, cfg, store, "run-remote-merged", "task-remote-merged", "succeeded", runOptions{commit: true})
	runGit(t, cfg.Root, "merge", "--no-ff", run.Branch, "-m", "merge remote base")
	mergeSHA := strings.TrimSpace(runGit(t, cfg.Root, "rev-parse", "main"))
	setupRemoteOnlyBase(t, cfg, run, "upstream", "release", mergeSHA)

	result, err := Run(ctx, cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.BranchesDeleted != 1 || result.Summary.Errors != 0 {
		t.Fatalf("resumo inesperado: %+v %v", result.Summary, result.Errors)
	}
	action := findAction(t, result, run.ID)
	if action.BranchAction != "delete" || action.Error != "" {
		t.Fatalf("ação inesperada: %+v", action)
	}
	if strings.Contains(action.Reason, "entregue (squash)") {
		t.Fatalf("merge commit não deveria ser tratado como squash: %+v", action)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || ok {
		t.Fatalf("branch merged ainda existe: %v %v", ok, err)
	}
}

func TestRunMissingBaseNotDelivered(t *testing.T) {
	newRun := func(t *testing.T) (*config.Config, *state.Store, *pipeline.RunState, context.Context) {
		t.Helper()
		cfg, store := newCleanProject(t)
		run := addRun(t, cfg, store, "run-missing-base", "task-missing-base", "failed", runOptions{commit: true})
		run.BaseBranch = "release"
		run.CodebaseRemote = "upstream"
		run.CodebaseProvider = "github"
		if err := pipeline.SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		return cfg, store, run, context.Background()
	}

	t.Run("skip", func(t *testing.T) {
		cfg, store, run, ctx := newRun(t)
		result, err := Run(ctx, cfg, store, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if result.Summary.Errors != 0 || result.Summary.BranchesSkipped != 1 || result.Summary.BranchesDeleted != 0 {
			t.Fatalf("resumo inesperado: %+v %v", result.Summary, result.Errors)
		}
		action := findAction(t, result, run.ID)
		if action.BranchAction != "skip" || action.Error != "" || !strings.Contains(action.Reason, "base release não encontrada; use --force") {
			t.Fatalf("ação inesperada: %+v", action)
		}
		if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
			t.Fatalf("branch não entregue deveria permanecer: %v %v", ok, err)
		}
	})

	t.Run("dry-run", func(t *testing.T) {
		cfg, store, run, ctx := newRun(t)
		result, err := Run(ctx, cfg, store, Options{DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		if result.Summary.Errors != 0 || result.Summary.BranchesSkipped != 1 {
			t.Fatalf("resumo dry-run inesperado: %+v %v", result.Summary, result.Errors)
		}
		action := findAction(t, result, run.ID)
		if action.BranchAction != "skip" || action.Error != "" || !strings.Contains(action.Reason, "base release não encontrada; use --force") {
			t.Fatalf("ação dry-run inesperada: %+v", action)
		}
		if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
			t.Fatalf("branch deveria permanecer no dry-run: %v %v", ok, err)
		}
	})

	t.Run("force", func(t *testing.T) {
		cfg, store, run, ctx := newRun(t)
		result, err := Run(ctx, cfg, store, Options{Force: true})
		if err != nil {
			t.Fatal(err)
		}
		if result.Summary.Errors != 0 || result.Summary.BranchesDeleted != 1 {
			t.Fatalf("resumo force inesperado: %+v %v", result.Summary, result.Errors)
		}
		action := findAction(t, result, run.ID)
		if action.BranchAction != "delete" || action.Error != "" {
			t.Fatalf("ação force inesperada: %+v", action)
		}
		if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || ok {
			t.Fatalf("branch deveria ser apagada com force: %v %v", ok, err)
		}
	})
}

func TestRunMissingBaseDelivered(t *testing.T) {
	cases := []struct {
		name     string
		delivery *pipeline.DeliveryState
		prMerged bool
	}{
		{name: "pr_merged", prMerged: true},
		{name: "delivery_merged", delivery: &pipeline.DeliveryState{Status: "merged"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, store := newCleanProject(t)
			ctx := context.Background()
			run := addRun(t, cfg, store, "run-missing-delivered", "task-missing-delivered", "succeeded", runOptions{commit: true})
			run.BaseBranch = "release"
			run.CodebaseRemote = "upstream"
			run.CodebaseProvider = "github"
			markDelivered(t, cfg, run, tc.delivery, tc.prMerged)

			result, err := Run(ctx, cfg, store, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if result.Summary.BranchesDeleted != 1 || result.Summary.Errors != 0 {
				t.Fatalf("resumo inesperado: %+v %v", result.Summary, result.Errors)
			}
			action := findAction(t, result, run.ID)
			if action.BranchAction != "delete" || action.Error != "" || !strings.Contains(action.Reason, "entregue (squash)") {
				t.Fatalf("ação inesperada: %+v", action)
			}
			if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || ok {
				t.Fatalf("branch entregue ainda existe: %v %v", ok, err)
			}
		})
		t.Run(tc.name+"/dry-run", func(t *testing.T) {
			cfg, store := newCleanProject(t)
			ctx := context.Background()
			run := addRun(t, cfg, store, "run-missing-delivered-dry", "task-missing-delivered-dry", "succeeded", runOptions{commit: true})
			run.BaseBranch = "release"
			run.CodebaseRemote = "upstream"
			run.CodebaseProvider = "github"
			markDelivered(t, cfg, run, tc.delivery, tc.prMerged)

			result, err := Run(ctx, cfg, store, Options{DryRun: true})
			if err != nil {
				t.Fatal(err)
			}
			if result.Summary.Errors != 0 {
				t.Fatalf("dry-run com erro: %+v %v", result.Summary, result.Errors)
			}
			action := findAction(t, result, run.ID)
			if action.BranchAction != "delete" || action.Error != "" {
				t.Fatalf("ação dry-run inesperada: %+v", action)
			}
			if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
				t.Fatalf("dry-run removeu branch: %v %v", ok, err)
			}
		})
	}
}

func TestRunRealMergeBaseErrorStillErrors(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	run := addRun(t, cfg, store, "run-broken-base", "task-broken-base", "succeeded", runOptions{commit: true})
	blob := strings.TrimSpace(runGit(t, cfg.Root, "hash-object", "-w", "README.md"))
	if err := os.WriteFile(filepath.Join(cfg.Root, ".git", "refs", "heads", "brokenbase"), []byte(blob+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.BaseBranch = "brokenbase"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	result, err := Run(ctx, cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.Errors != 1 {
		t.Fatalf("erro real deveria contar em Summary.Errors: %+v", result.Summary)
	}
	action := findAction(t, result, run.ID)
	if action.BranchAction != "skip" || action.Error == "" {
		t.Fatalf("ação de erro inesperada: %+v", action)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
		t.Fatalf("branch deveria permanecer após erro: %v %v", ok, err)
	}
}
