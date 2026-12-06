package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/internal/worktree"
)

func canonicalPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", path, err)
	}
	return resolved
}

func newMainRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runRootGit(t, dir, "init", "-b", "main")
	runRootGit(t, dir, "config", "user.email", "test@example.com")
	runRootGit(t, dir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRootGit(t, dir, "add", "-A")
	runRootGit(t, dir, "commit", "-m", "initial")
	if err := os.MkdirAll(filepath.Join(dir, ".aiw"), 0o755); err != nil {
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
  github:
    driver: github
    repo: owner/repo
default_source: github
`
	if err := os.WriteFile(filepath.Join(dir, ".aiw", "config.yaml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoadUsesMainRootFromAIWWorktree(t *testing.T) {
	repo := newMainRepo(t, t.TempDir())
	wt, err := worktree.Create(context.Background(), repo, filepath.Join(repo, ".aiw"), "run-root")
	if err != nil {
		t.Fatal(err)
	}
	worktreeConfig := filepath.Join(wt.Path, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(worktreeConfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(worktreeConfig, []byte("engines:\n  fake:\n    driver: fake\ndefaults:\n  engine: fake\nsources:\n  folder:\n    driver: folder\n    path: ./tasks\ndefault_source: folder\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := (&rootOptions{root: wt.Path, configPath: worktreeConfig}).load()
	if err != nil {
		t.Fatal(err)
	}
	if canonicalPath(t, cfg.Root) != canonicalPath(t, repo) {
		t.Fatalf("root = %q, esperado %q", cfg.Root, repo)
	}
	wantConfig := filepath.Join(repo, ".aiw", "config.yaml")
	if canonicalPath(t, cfg.Path) != canonicalPath(t, wantConfig) {
		t.Fatalf("config = %q, esperado %q", cfg.Path, wantConfig)
	}
	if cfg.DefaultSource != "github" {
		t.Fatalf("source = %q, esperado github do config principal", cfg.DefaultSource)
	}
}

func TestLoadCanonicalizesSymlinkedRoot(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	newMainRepo(t, real)

	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if canonicalPath(t, link) != canonicalPath(t, real) {
		t.Fatalf("symlink não aponta para o repo real: %q", link)
	}

	wt, err := worktree.Create(context.Background(), link, filepath.Join(link, ".aiw"), "run-symlink")
	if err != nil {
		t.Fatal(err)
	}
	worktreeConfig := filepath.Join(wt.Path, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(worktreeConfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(worktreeConfig, []byte("engines:\n  fake:\n    driver: fake\ndefaults:\n  engine: fake\nsources:\n  folder:\n    driver: folder\n    path: ./tasks\ndefault_source: folder\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := (&rootOptions{root: wt.Path, configPath: worktreeConfig}).load()
	if err != nil {
		t.Fatal(err)
	}

	wantRoot := canonicalPath(t, real)
	wantConfig := canonicalPath(t, filepath.Join(real, ".aiw", "config.yaml"))
	if cfg.Root != wantRoot {
		t.Fatalf("root = %q, esperado canônico %q", cfg.Root, wantRoot)
	}
	if cfg.Path != wantConfig {
		t.Fatalf("config = %q, esperado canônico %q", cfg.Path, wantConfig)
	}
	if cfg.DefaultSource != "github" {
		t.Fatalf("source = %q, esperado github do config principal", cfg.DefaultSource)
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
