package clean

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/worktree"
)

func newGitRepo(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "initial")
	return dir
}

func addSubmoduleToRoot(t *testing.T, cfg *config.Config) {
	t.Helper()
	subRepo := newGitRepo(t, "subrepo")
	runGit(t, cfg.Root, "-c", "protocol.file.allow=always", "submodule", "add", subRepo, "sub")
	runGit(t, cfg.Root, "commit", "-m", "add submodule")
}

func initWorktreeSubmodule(t *testing.T, wtPath string) {
	t.Helper()
	runGit(t, wtPath, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
}

func actionForRun(t *testing.T, result *Result, runID string) Action {
	t.Helper()
	for _, action := range result.Actions {
		if action.RunID == runID {
			return action
		}
	}
	t.Fatalf("ação para run %s não encontrada: %+v", runID, result.Actions)
	return Action{}
}

func makePathTreeWritable(t *testing.T, root string) {
	t.Helper()
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		_ = os.Chmod(path, info.Mode().Perm()|0o200)
		return nil
	})
}

func TestRunRemovesCleanWorktreeWithSubmoduleWithoutForce(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	addSubmoduleToRoot(t, cfg)

	run := addRun(t, cfg, store, "run-sub", "task-sub", "succeeded", runOptions{commit: true})
	initWorktreeSubmodule(t, run.Worktree)
	runGit(t, cfg.Root, "merge", "--no-ff", run.Branch, "-m", "merge task-sub")

	dry, err := Run(ctx, cfg, store, Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	dryAction := actionForRun(t, dry, run.ID)
	if dryAction.WorktreeAction != "remove" || dryAction.BranchAction != "delete" {
		t.Fatalf("dry-run inesperado: %+v", dryAction)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("dry-run removeu worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, "sub")); err != nil {
		t.Fatalf("dry-run removeu submódulo: %v", err)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
		t.Fatalf("dry-run apagou branch: %v %v", ok, err)
	}

	result, err := Run(ctx, cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	action := actionForRun(t, result, run.ID)
	if action.WorktreeAction != "remove" || action.BranchAction != "delete" || action.Error != "" {
		t.Fatalf("ação inesperada: %+v", action)
	}
	if result.Summary.Errors != 0 {
		t.Fatalf("erros inesperados: %+v", result.Summary)
	}
	if _, err := os.Stat(run.Worktree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree permaneceu: %v", err)
	}
	if list := runGit(t, cfg.Root, "worktree", "list", "--porcelain"); strings.Contains(list, run.Worktree) {
		t.Fatalf("worktree ainda registrada: %s", list)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || ok {
		t.Fatalf("branch ainda existe: %v %v", ok, err)
	}
}

func TestRunSkipsDirtySubmoduleAndRemovesWithForce(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	addSubmoduleToRoot(t, cfg)

	run := addRun(t, cfg, store, "run-dirty-sub", "task-dirty-sub", "succeeded", runOptions{commit: true})
	initWorktreeSubmodule(t, run.Worktree)
	if err := os.WriteFile(filepath.Join(run.Worktree, "sub", "novo.txt"), []byte("novo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := Run(ctx, cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	action := actionForRun(t, result, run.ID)
	if action.WorktreeAction != "skip" || action.BranchAction != "skip" || action.Error != "" {
		t.Fatalf("submódulo sujo deveria ser pulado: %+v", action)
	}
	if !strings.Contains(action.Reason, "worktree sujo") {
		t.Fatalf("reason inesperada: %q", action.Reason)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("worktree removida sem force: %v", err)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, "sub")); err != nil {
		t.Fatalf("submódulo removido sem force: %v", err)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
		t.Fatalf("branch apagada sem force: %v %v", ok, err)
	}

	forced, err := Run(ctx, cfg, store, Options{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	forcedAction := actionForRun(t, forced, run.ID)
	if forcedAction.WorktreeAction != "remove" {
		t.Fatalf("force deveria remover worktree: %+v", forcedAction)
	}
	if _, err := os.Stat(run.Worktree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree permaneceu após force: %v", err)
	}
	if list := runGit(t, cfg.Root, "worktree", "list", "--porcelain"); strings.Contains(list, run.Worktree) {
		t.Fatalf("worktree ainda registrada: %s", list)
	}
}

func TestRunRemovesReadOnlyDirectoryWithoutForce(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(cfg.Root, ".gitignore"), []byte(".aiw/\nplz-out/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, cfg.Root, "add", ".gitignore")
	runGit(t, cfg.Root, "commit", "-m", "ignore plz-out")

	run := addRun(t, cfg, store, "run-ro", "task-ro", "succeeded", runOptions{commit: true})
	runGit(t, cfg.Root, "merge", "--no-ff", run.Branch, "-m", "merge task-ro")

	readOnlyFile := filepath.Join(run.Worktree, "plz-out", "go", "mod", "x@v1", "cache.go")
	if err := os.MkdirAll(filepath.Dir(readOnlyFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readOnlyFile, []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(readOnlyFile, 0o444); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{
		filepath.Dir(readOnlyFile),
		filepath.Dir(filepath.Dir(readOnlyFile)),
		filepath.Dir(filepath.Dir(filepath.Dir(readOnlyFile))),
		filepath.Join(run.Worktree, "plz-out"),
	} {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { makePathTreeWritable(t, run.Worktree) })

	dry, err := Run(ctx, cfg, store, Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	dryAction := actionForRun(t, dry, run.ID)
	if dryAction.WorktreeAction != "remove" || dryAction.BranchAction != "delete" {
		t.Fatalf("dry-run inesperado: %+v", dryAction)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("dry-run removeu worktree: %v", err)
	}
	if info, err := os.Stat(filepath.Dir(readOnlyFile)); err != nil || info.Mode().Perm() != 0o555 {
		t.Fatalf("dry-run alterou permissão do diretório: %v %v", info, err)
	}
	if info, err := os.Stat(readOnlyFile); err != nil || info.Mode().Perm() != 0o444 {
		t.Fatalf("dry-run alterou permissão do arquivo: %v %v", info, err)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
		t.Fatalf("dry-run apagou branch: %v %v", ok, err)
	}

	result, err := Run(ctx, cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	action := actionForRun(t, result, run.ID)
	if action.WorktreeAction != "remove" || action.BranchAction != "delete" || action.Error != "" {
		t.Fatalf("ação inesperada: %+v", action)
	}
	if result.Summary.Errors != 0 {
		t.Fatalf("erros inesperados: %+v", result.Summary)
	}
	if _, err := os.Stat(run.Worktree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree permaneceu: %v", err)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || ok {
		t.Fatalf("branch ainda existe: %v %v", ok, err)
	}
}

func TestRunReportsOrphanWorktreeError(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	run := addRun(t, cfg, store, "run-orphan", "task-orphan", "succeeded", runOptions{commit: true})
	run.PRMerged = true
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(t.TempDir(), "git.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$AIW_TEST_GIT_LOG"
if [ "$1" = "worktree" ] && [ "$2" = "remove" ] && [ "$3" = "--force" ] && [ "$4" = "$AIW_TEST_ORPHAN_WT" ]; then
  gd="$("$AIW_TEST_REAL_GIT" -C "$4" rev-parse --absolute-git-dir)"
  case "$gd" in
    *"/worktrees/"*) rm -rf "$gd" ;;
    *) exit 99 ;;
  esac
  printf "fatal: unable to remove '%s': Permission denied\n" "$4" >&2
  exit 128
fi
exec "$AIW_TEST_REAL_GIT" "$@"
`
	wrapper := filepath.Join(binDir, "git")
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIW_TEST_REAL_GIT", realGit)
	t.Setenv("AIW_TEST_ORPHAN_WT", run.Worktree)
	t.Setenv("AIW_TEST_GIT_LOG", logFile)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	result, err := Run(ctx, cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	action := actionForRun(t, result, run.ID)
	if action.WorktreeAction != "skip" || action.BranchAction != "skip" {
		t.Fatalf("ação inesperada: %+v", action)
	}
	if !strings.Contains(action.Reason, "falha ao remover worktree") {
		t.Fatalf("reason inesperada: %q", action.Reason)
	}
	for _, want := range []string{"órfão", run.Worktree, "Permission denied"} {
		if !strings.Contains(action.Error, want) {
			t.Fatalf("error %q não contém %q", action.Error, want)
		}
	}
	if result.Summary.Errors < 1 {
		t.Fatalf("Summary.Errors = %d, esperado >= 1", result.Summary.Errors)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("diretório órfão não deveria ser apagado: %v", err)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
		t.Fatalf("branch não deveria ser apagada: %v %v", ok, err)
	}
	if list := runGit(t, cfg.Root, "worktree", "list", "--porcelain"); strings.Contains(list, run.Worktree) {
		t.Fatalf("worktree ainda registrada: %s", list)
	}
	logs, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(logs)
	statusIdx := strings.Index(logText, "status --porcelain")
	removeIdx := strings.Index(logText, "worktree remove --force "+run.Worktree)
	if statusIdx < 0 || removeIdx < 0 || statusIdx > removeIdx {
		t.Fatalf("log do git inesperado:\n%s", logText)
	}
}
