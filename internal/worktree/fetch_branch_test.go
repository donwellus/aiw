package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitRefExists(dir, ref string) bool {
	cmd := exec.Command("git", "show-ref", "--verify", "--quiet", ref)
	cmd.Dir = dir
	return cmd.Run() == nil
}

func remoteFetchConfig(t *testing.T, dir, remote string) string {
	t.Helper()
	return strings.TrimSpace(runGit(t, dir, "config", "--get-all", "remote."+remote+".fetch"))
}

func bareBranchSHA(t *testing.T, bare, branch string) string {
	t.Helper()
	return strings.TrimSpace(runGit(t, bare, "rev-parse", "refs/heads/"+branch))
}

// newRestrictedClone cria um bare com main e feat e devolve um clone
// --single-branch de main, cujo remote.origin.fetch cobre apenas main.
func newRestrictedClone(t *testing.T) (clone, bare string) {
	t.Helper()
	base := t.TempDir()
	bare = filepath.Join(base, "origin.git")
	runGit(t, base, "init", "--bare", bare)
	seed := newRepo(t)
	runGit(t, seed, "remote", "add", "origin", bare)
	runGit(t, seed, "push", "-u", "origin", "main")
	runGit(t, seed, "checkout", "-b", "feat")
	writeWorktreeFileAndCommit(t, seed, "feat.txt", "feat\n", "feat commit")
	runGit(t, seed, "push", "-u", "origin", "feat")
	runGit(t, seed, "checkout", "main")
	clone = filepath.Join(base, "clone")
	runGit(t, base, "clone", "--single-branch", "--branch", "main", bare, clone)
	return clone, bare
}

func pushBranchCommit(t *testing.T, bare, branch, file, content, message string) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	runGit(t, t.TempDir(), "clone", "--branch", branch, bare, work)
	runGit(t, work, "config", "user.email", "test@example.com")
	runGit(t, work, "config", "user.name", "Test")
	writeWorktreeFileAndCommit(t, work, file, content, message)
	runGit(t, work, "push", "origin", branch)
	return strings.TrimSpace(runGit(t, work, "rev-parse", "HEAD"))
}

func forceRewriteBranch(t *testing.T, bare, branch, file, content, message string) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	runGit(t, t.TempDir(), "clone", "--branch", branch, bare, work)
	runGit(t, work, "config", "user.email", "test@example.com")
	runGit(t, work, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(work, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, "add", "-A")
	runGit(t, work, "commit", "--amend", "-m", message)
	runGit(t, work, "push", "--force", "origin", branch)
	return strings.TrimSpace(runGit(t, work, "rev-parse", "HEAD"))
}

func TestFetchBranchRestrictedRefspecCreatesTrackingRef(t *testing.T) {
	ctx := context.Background()
	clone, bare := newRestrictedClone(t)
	if gitRefExists(clone, "refs/remotes/origin/feat") {
		t.Fatal("clone restrito não deveria ter refs/remotes/origin/feat antes do fetch")
	}
	beforeConfig := remoteFetchConfig(t, clone, "origin")
	want := bareBranchSHA(t, bare, "feat")

	if err := FetchBranch(ctx, clone, "origin", "feat"); err != nil {
		t.Fatalf("FetchBranch: %v", err)
	}
	got := strings.TrimSpace(runGit(t, clone, "rev-parse", "refs/remotes/origin/feat"))
	if got != want {
		t.Fatalf("refs/remotes/origin/feat = %q, esperado %q", got, want)
	}
	if afterConfig := remoteFetchConfig(t, clone, "origin"); afterConfig != beforeConfig {
		t.Fatalf("remote.origin.fetch mudou: %q -> %q", beforeConfig, afterConfig)
	}
}

func TestFetchBranchRestrictedRefspecUpdatesStaleTrackingRef(t *testing.T) {
	ctx := context.Background()
	clone, bare := newRestrictedClone(t)
	stale := strings.TrimSpace(runGit(t, clone, "rev-parse", "refs/remotes/origin/main"))
	runGit(t, clone, "update-ref", "refs/remotes/origin/feat", stale)
	newHead := pushBranchCommit(t, bare, "feat", "advanced.txt", "advanced\n", "advance feat")
	if newHead == stale {
		t.Fatal("novo head deveria diferir da ref velha")
	}
	beforeConfig := remoteFetchConfig(t, clone, "origin")

	if err := FetchBranch(ctx, clone, "origin", "feat"); err != nil {
		t.Fatalf("FetchBranch: %v", err)
	}
	got := strings.TrimSpace(runGit(t, clone, "rev-parse", "refs/remotes/origin/feat"))
	if got != newHead {
		t.Fatalf("refs/remotes/origin/feat = %q, esperado %q (velha %q)", got, newHead, stale)
	}
	if afterConfig := remoteFetchConfig(t, clone, "origin"); afterConfig != beforeConfig {
		t.Fatalf("remote.origin.fetch mudou: %q -> %q", beforeConfig, afterConfig)
	}
}

func TestFetchBranchForcePushUpdatesTrackingRef(t *testing.T) {
	ctx := context.Background()
	clone, bare := newRestrictedClone(t)
	if err := FetchBranch(ctx, clone, "origin", "feat"); err != nil {
		t.Fatalf("FetchBranch inicial: %v", err)
	}
	oldHead := bareBranchSHA(t, bare, "feat")
	newHead := forceRewriteBranch(t, bare, "feat", "feat.txt", "feat rewritten\n", "feat rewritten")
	if newHead == oldHead {
		t.Fatal("head reescrito deveria diferir do anterior")
	}
	beforeConfig := remoteFetchConfig(t, clone, "origin")

	if err := FetchBranch(ctx, clone, "origin", "feat"); err != nil {
		t.Fatalf("FetchBranch após force-push: %v", err)
	}
	got := strings.TrimSpace(runGit(t, clone, "rev-parse", "refs/remotes/origin/feat"))
	if got != newHead {
		t.Fatalf("refs/remotes/origin/feat = %q, esperado %q", got, newHead)
	}
	if afterConfig := remoteFetchConfig(t, clone, "origin"); afterConfig != beforeConfig {
		t.Fatalf("remote.origin.fetch mudou: %q -> %q", beforeConfig, afterConfig)
	}
}

func TestWorktreeFetchRestrictedRefspecUpdatesTrackingRef(t *testing.T) {
	ctx := context.Background()
	clone, bare := newRestrictedClone(t)
	wt := &Worktree{Path: clone, Remote: "origin"}
	want := bareBranchSHA(t, bare, "feat")
	beforeConfig := remoteFetchConfig(t, clone, "origin")

	if err := wt.Fetch(ctx, "origin", "feat"); err != nil {
		t.Fatalf("Worktree.Fetch: %v", err)
	}
	got := strings.TrimSpace(runGit(t, clone, "rev-parse", "refs/remotes/origin/feat"))
	if got != want {
		t.Fatalf("refs/remotes/origin/feat = %q, esperado %q", got, want)
	}
	if afterConfig := remoteFetchConfig(t, clone, "origin"); afterConfig != beforeConfig {
		t.Fatalf("remote.origin.fetch mudou: %q -> %q", beforeConfig, afterConfig)
	}
}

func TestResolveBaseRestrictedRefspecUsesRemoteHead(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	bare := filepath.Join(base, "origin.git")
	runGit(t, base, "init", "--bare", bare)
	seed := newRepo(t)
	runGit(t, seed, "remote", "add", "origin", bare)
	runGit(t, seed, "push", "-u", "origin", "main")
	runGit(t, seed, "checkout", "-b", "other")
	writeWorktreeFileAndCommit(t, seed, "other.txt", "other\n", "other commit")
	runGit(t, seed, "push", "-u", "origin", "other")
	oldMain := bareBranchSHA(t, bare, "main")
	newMain := pushBranchCommit(t, bare, "main", "advance.txt", "advanced\n", "advance main")

	clone := filepath.Join(base, "clone")
	runGit(t, base, "clone", "--single-branch", "--branch", "other", bare, clone)
	runGit(t, clone, "update-ref", "refs/remotes/origin/main", oldMain)
	runGit(t, clone, "branch", "main", oldMain)
	beforeConfig := remoteFetchConfig(t, clone, "origin")
	wt := &Worktree{Repo: clone, Path: clone, Remote: "origin"}

	got, err := wt.resolveBase(ctx, "main")
	if err != nil {
		t.Fatalf("resolveBase: %v", err)
	}
	if got != newMain {
		t.Fatalf("resolveBase(main) = %q, esperado %q (velha %q)", got, newMain, oldMain)
	}
	if afterConfig := remoteFetchConfig(t, clone, "origin"); afterConfig != beforeConfig {
		t.Fatalf("remote.origin.fetch mudou: %q -> %q", beforeConfig, afterConfig)
	}
}
