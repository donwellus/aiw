package codebase

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// advanceBareMain avança a branch no remote bare usando um segundo clone e
// devolve o SHA antigo (ref de rastreamento do repo principal) e o novo SHA.
func advanceBareMain(t *testing.T, repo, remote, branch string) (string, string) {
	t.Helper()
	oldSHA := strings.TrimSpace(runGitT(t, repo, "rev-parse", "refs/remotes/"+remote+"/"+branch))
	url := strings.TrimSpace(runGitT(t, repo, "remote", "get-url", remote))
	clone := filepath.Join(t.TempDir(), "advance")
	runGitT(t, t.TempDir(), "clone", "--branch", branch, url, clone)
	runGitT(t, clone, "config", "user.email", "test@example.com")
	runGitT(t, clone, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(clone, "advanced.txt"), []byte("advanced\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, clone, "add", "-A")
	runGitT(t, clone, "commit", "-m", "advance remote base")
	runGitT(t, clone, "push", "origin", branch)
	newSHA := strings.TrimSpace(runGitT(t, clone, "rev-parse", "HEAD"))
	return oldSHA, newSHA
}

func TestResolveForRunFetchesRemoteBase(t *testing.T) {
	repo := newGitRepo(t)
	remote := newBareRemote(t)
	addGitRemote(t, repo, "origin", remote)
	runGitT(t, repo, "push", "-u", "origin", "main")
	runGitT(t, repo, "fetch", "origin")
	runGitT(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	oldSHA, newSHA := advanceBareMain(t, repo, "origin", "main")

	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(repo, "sub", "origin", "")

	resolved, fetch, err := ResolveForRun(context.Background(), cfg, nil, "")
	if err != nil {
		t.Fatalf("ResolveForRun: %v", err)
	}
	if resolved.BaseRef != "refs/remotes/origin/main" {
		t.Fatalf("BaseRef = %q", resolved.BaseRef)
	}
	if resolved.BaseCommit != newSHA {
		t.Fatalf("BaseCommit = %q, esperado %q", resolved.BaseCommit, newSHA)
	}
	if !fetch.Attempted {
		t.Fatal("Attempted = false")
	}
	if fetch.Before != oldSHA {
		t.Fatalf("Before = %q, esperado %q", fetch.Before, oldSHA)
	}
	if fetch.After != newSHA {
		t.Fatalf("After = %q, esperado %q", fetch.After, newSHA)
	}
	if fetch.After != resolved.BaseCommit {
		t.Fatalf("After = %q, BaseCommit = %q", fetch.After, resolved.BaseCommit)
	}
	if fetch.Err != nil {
		t.Fatalf("Err = %v", fetch.Err)
	}
}

func TestResolveForRunRestrictedRefspecFetchesBase(t *testing.T) {
	base := t.TempDir()
	remote := filepath.Join(base, "remote.git")
	runGitT(t, base, "init", "--bare", remote)
	seed := newGitRepo(t)
	addGitRemote(t, seed, "origin", remote)
	runGitT(t, seed, "push", "-u", "origin", "main")
	oldSHA := strings.TrimSpace(runGitT(t, seed, "rev-parse", "main"))
	runGitT(t, seed, "checkout", "-b", "other")
	if err := os.WriteFile(filepath.Join(seed, "other.txt"), []byte("other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, seed, "add", "-A")
	runGitT(t, seed, "commit", "-m", "other branch")
	runGitT(t, seed, "push", "-u", "origin", "other")

	repo := filepath.Join(base, "restricted")
	runGitT(t, base, "clone", "--single-branch", "--branch", "other", remote, repo)
	runGitT(t, repo, "update-ref", "refs/remotes/origin/main", oldSHA)
	beforeConfig := strings.TrimSpace(runGitT(t, repo, "config", "--get-all", "remote.origin.fetch"))

	advancedOld, newSHA := advanceBareMain(t, repo, "origin", "main")
	if advancedOld != oldSHA {
		t.Fatalf("Before = %q, esperado %q", advancedOld, oldSHA)
	}
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(repo, "sub", "origin", "main")

	resolved, fetch, err := ResolveForRun(context.Background(), cfg, nil, "")
	if err != nil {
		t.Fatalf("ResolveForRun: %v", err)
	}
	if resolved.BaseRef != "refs/remotes/origin/main" {
		t.Fatalf("BaseRef = %q", resolved.BaseRef)
	}
	if resolved.BaseCommit != newSHA {
		t.Fatalf("BaseCommit = %q, esperado %q", resolved.BaseCommit, newSHA)
	}
	if !fetch.Attempted {
		t.Fatal("Attempted = false")
	}
	if fetch.Before != oldSHA {
		t.Fatalf("Before = %q, esperado %q", fetch.Before, oldSHA)
	}
	if fetch.After != newSHA {
		t.Fatalf("After = %q, esperado %q", fetch.After, newSHA)
	}
	if fetch.Err != nil {
		t.Fatalf("Err = %v", fetch.Err)
	}
	if afterConfig := strings.TrimSpace(runGitT(t, repo, "config", "--get-all", "remote.origin.fetch")); afterConfig != beforeConfig {
		t.Fatalf("remote.origin.fetch mudou: %q -> %q", beforeConfig, afterConfig)
	}
}

func TestResolveForRunFetchFailureFallsBackToLocal(t *testing.T) {
	setup := func(t *testing.T) (repo, remote string) {
		t.Helper()
		repo = newGitRepo(t)
		remote = newBareRemote(t)
		addGitRemote(t, repo, "origin", remote)
		runGitT(t, repo, "push", "-u", "origin", "main")
		runGitT(t, repo, "fetch", "origin")
		runGitT(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
		return repo, remote
	}

	t.Run("com_ref_remota", func(t *testing.T) {
		repo, _ := setup(t)
		oldSHA := strings.TrimSpace(runGitT(t, repo, "rev-parse", "refs/remotes/origin/main"))
		runGitT(t, repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))

		resolved, fetch, err := ResolveForRun(context.Background(), testConfig(repo, "", "origin", ""), nil, "")
		if err != nil {
			t.Fatalf("ResolveForRun: %v", err)
		}
		if resolved.BaseCommit != oldSHA {
			t.Fatalf("BaseCommit = %q, esperado %q", resolved.BaseCommit, oldSHA)
		}
		if resolved.BaseRef != "refs/remotes/origin/main" {
			t.Fatalf("BaseRef = %q", resolved.BaseRef)
		}
		if !fetch.Attempted {
			t.Fatal("Attempted = false")
		}
		if fetch.Err == nil {
			t.Fatal("Err = nil; esperado erro do fetch")
		}
		if fetch.After != resolved.BaseCommit {
			t.Fatalf("After = %q, BaseCommit = %q", fetch.After, resolved.BaseCommit)
		}
	})

	t.Run("sem_ref_remota", func(t *testing.T) {
		repo, _ := setup(t)
		localSHA := strings.TrimSpace(runGitT(t, repo, "rev-parse", "main"))
		runGitT(t, repo, "update-ref", "-d", "refs/remotes/origin/main")
		runGitT(t, repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))

		resolved, fetch, err := ResolveForRun(context.Background(), testConfig(repo, "", "origin", ""), nil, "")
		if err != nil {
			t.Fatalf("ResolveForRun: %v", err)
		}
		if resolved.BaseRef != "main" {
			t.Fatalf("BaseRef = %q, esperado main", resolved.BaseRef)
		}
		if resolved.BaseCommit != localSHA {
			t.Fatalf("BaseCommit = %q, esperado %q", resolved.BaseCommit, localSHA)
		}
		if !fetch.Attempted {
			t.Fatal("Attempted = false")
		}
		if fetch.Err == nil {
			t.Fatal("Err = nil; esperado erro do fetch")
		}
		if fetch.After != resolved.BaseCommit {
			t.Fatalf("After = %q, BaseCommit = %q", fetch.After, resolved.BaseCommit)
		}
	})
}

func TestResolveForRunWithoutRemoteSkipsFetch(t *testing.T) {
	repo := newGitRepo(t)
	cfg := testConfig(repo, "", "", "")

	want, err := Resolve(context.Background(), cfg, nil, "")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	resolved, fetch, err := ResolveForRun(context.Background(), cfg, nil, "")
	if err != nil {
		t.Fatalf("ResolveForRun: %v", err)
	}
	if fetch.Attempted {
		t.Fatal("Attempted = true sem remote")
	}
	if fetch.Err != nil {
		t.Fatalf("Err = %v", fetch.Err)
	}
	if resolved.BaseRef != want.BaseRef || resolved.BaseCommit != want.BaseCommit {
		t.Fatalf("base = %q/%q, esperado %q/%q", resolved.BaseRef, resolved.BaseCommit, want.BaseRef, want.BaseCommit)
	}
}
