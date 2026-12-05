package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/internal/worktree"
)

func TestLoadUsesMainRootFromAIWWorktree(t *testing.T) {
	repo := t.TempDir()
	runRootGit(t, repo, "init", "-b", "main")
	runRootGit(t, repo, "config", "user.email", "test@example.com")
	runRootGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRootGit(t, repo, "add", "-A")
	runRootGit(t, repo, "commit", "-m", "initial")
	if err := os.MkdirAll(filepath.Join(repo, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	config := `engines:
  fake:
    driver: fake
defaults:
  engine: fake
sources:
  folder:
    driver: folder
    path: ./tasks
default_source: folder
`
	if err := os.WriteFile(filepath.Join(repo, ".aiw", "config.yaml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := worktree.Create(context.Background(), repo, filepath.Join(repo, ".aiw"), "run-root")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := (&rootOptions{root: wt.Path}).load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Root != repo {
		t.Fatalf("root = %q, esperado %q", cfg.Root, repo)
	}
	if cfg.Path != filepath.Join(repo, ".aiw", "config.yaml") {
		t.Fatalf("config = %q", cfg.Path)
	}
}

func runRootGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}
