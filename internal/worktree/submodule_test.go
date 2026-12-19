package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWorktreeFileAndCommit(t *testing.T, dir, name, content, message string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "--", name)
	runGit(t, dir, "commit", "-m", message)
	return strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
}

func addSubmodule(t *testing.T, repo, subRepo, subPath string) {
	t.Helper()
	runGit(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", subRepo, subPath)
}

func syncSubmodulePin(t *testing.T, repo, subPath, sha string) {
	t.Helper()
	runGit(t, filepath.Join(repo, subPath), "-c", "protocol.file.allow=always", "fetch", "origin")
	runGit(t, filepath.Join(repo, subPath), "checkout", "--detach", sha)
	runGit(t, repo, "add", subPath)
	runGit(t, repo, "commit", "-m", "bump pin "+sha)
}

func setupSubmoduleBase(t *testing.T) (repo, subRepo, shaA string) {
	t.Helper()
	subRepo = newRepo(t)
	shaA = strings.TrimSpace(runGit(t, subRepo, "rev-parse", "HEAD"))
	repo = newRepo(t)
	addSubmodule(t, repo, subRepo, "sub")
	runGit(t, repo, "commit", "-m", "add submodule")
	return repo, subRepo, shaA
}

func TestSyncBaseAlignsSubmodulePinAndCommitPreserves(t *testing.T) {
	ctx := context.Background()
	repo, subRepo, _ := setupSubmoduleBase(t)
	shaB := writeWorktreeFileAndCommit(t, subRepo, "b.txt", "b\n", "B")

	wt, err := Create(ctx, repo, t.TempDir(), "run-align", "")
	if err != nil {
		t.Fatal(err)
	}
	writeWorktreeFileAndCommit(t, wt.Path, "feature.txt", "feature\n", "feature")
	runGit(t, wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	syncSubmodulePin(t, repo, "sub", shaB)

	result, err := wt.SyncBase(ctx, "main")
	if err != nil {
		t.Fatalf("SyncBase: %v", err)
	}
	if !result.Merged {
		t.Fatalf("result = %+v", result)
	}
	if got := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "HEAD:sub")); got != shaB {
		t.Fatalf("gitlink no merge = %s, esperado %s", got, shaB)
	}
	if got := strings.TrimSpace(runGit(t, filepath.Join(wt.Path, "sub"), "rev-parse", "HEAD")); got != shaB {
		t.Fatalf("checkout do submódulo = %s, esperado %s", got, shaB)
	}

	if err := os.WriteFile(filepath.Join(wt.Path, "after.txt"), []byte("after\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	committed, err := wt.Commit(ctx, "commit após sync")
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if !committed {
		t.Fatal("esperava commit criado")
	}
	if got := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "HEAD:sub")); got != shaB {
		t.Fatalf("gitlink após Commit = %s, esperado %s", got, shaB)
	}
	if got := strings.TrimSpace(runGit(t, filepath.Join(wt.Path, "sub"), "rev-parse", "HEAD")); got != shaB {
		t.Fatalf("checkout após Commit = %s, esperado %s", got, shaB)
	}
}

func TestCommitPreservesIntentionalSubmoduleBump(t *testing.T) {
	ctx := context.Background()
	repo, subRepo, _ := setupSubmoduleBase(t)
	shaB := writeWorktreeFileAndCommit(t, subRepo, "b.txt", "b\n", "B")
	shaC := writeWorktreeFileAndCommit(t, subRepo, "c.txt", "c\n", "C")

	wt, err := Create(ctx, repo, t.TempDir(), "run-bump", "")
	if err != nil {
		t.Fatal(err)
	}
	writeWorktreeFileAndCommit(t, wt.Path, "feature.txt", "feature\n", "feature")
	runGit(t, wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	syncSubmodulePin(t, repo, "sub", shaB)
	if _, err := wt.SyncBase(ctx, "main"); err != nil {
		t.Fatalf("SyncBase: %v", err)
	}
	// Bump intencional: C nunca foi pin da base.
	runGit(t, filepath.Join(wt.Path, "sub"), "-c", "protocol.file.allow=always", "fetch", "origin")
	runGit(t, filepath.Join(wt.Path, "sub"), "checkout", "--detach", shaC)
	if err := os.WriteFile(filepath.Join(wt.Path, "feature2.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	committed, err := wt.Commit(ctx, "bump intencional")
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if !committed {
		t.Fatal("esperava commit")
	}
	if got := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "HEAD:sub")); got != shaC {
		t.Fatalf("gitlink = %s, esperado %s", got, shaC)
	}
}

func TestSyncBaseSubmoduleAlignmentFailureCreatesNoCommit(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := setupSubmoduleBase(t)

	wt, err := Create(ctx, repo, t.TempDir(), "run-fail", "")
	if err != nil {
		t.Fatal(err)
	}
	writeWorktreeFileAndCommit(t, wt.Path, "feature.txt", "feature\n", "feature")
	runGit(t, wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")

	extra := newRepo(t)
	shaB := writeWorktreeFileAndCommit(t, extra, "missing.txt", "missing\n", "commit inexistente no remoto")
	runGit(t, repo, "update-index", "--cacheinfo", "160000", shaB, "sub")
	runGit(t, repo, "commit", "-m", "pin inexistente")

	oldHead, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	countBefore := strings.TrimSpace(runGit(t, wt.Path, "rev-list", "--count", "HEAD"))

	_, err = wt.SyncBase(ctx, "main")
	if err == nil {
		t.Fatal("SuaBase deveria falhar no alinhamento")
	}
	if !errors.Is(err, ErrSubmoduleAlignment) {
		t.Fatalf("errors.Is(ErrSubmoduleAlignment) = false: %v", err)
	}
	var alignErr *SubmoduleAlignmentError
	if !errors.As(err, &alignErr) {
		t.Fatalf("errors.As(*SubmoduleAlignmentError) = false: %v", err)
	}
	if alignErr.Path != "sub" || alignErr.Expected != shaB {
		t.Fatalf("alignErr = %+v", alignErr)
	}
	msg := err.Error()
	for _, want := range []string{"sub", shaB} {
		if !strings.Contains(msg, want) {
			t.Fatalf("erro %q não contém %q", msg, want)
		}
	}
	if strings.TrimSpace(alignErr.Reason) == "" {
		t.Fatalf("Reason vazio: %+v", alignErr)
	}
	head, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if head != oldHead {
		t.Fatalf("HEAD = %s, esperado %s", head, oldHead)
	}
	if countAfter := strings.TrimSpace(runGit(t, wt.Path, "rev-list", "--count", "HEAD")); countAfter != countBefore {
		t.Fatalf("commits = %s, esperado %s", countAfter, countBefore)
	}
	merging, err := wt.HasMergeHead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if merging {
		t.Fatal("MERGE_HEAD não deveria existir após falha")
	}
}

func TestAlignSubmodulesContextCanceled(t *testing.T) {
	repo, _, _ := setupSubmoduleBase(t)
	w := &Worktree{Path: repo}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := w.AlignSubmodules(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, esperado context.Canceled", err)
	}
}

func TestAbortMergeAndReset(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	runGit(t, repo, "checkout", "-b", "feature")
	writeWorktreeFileAndCommit(t, repo, "conflict.txt", "feature\n", "feature")
	runGit(t, repo, "checkout", "main")
	writeWorktreeFileAndCommit(t, repo, "conflict.txt", "main\n", "main")
	oldHead := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	if _, err := runGitTestErr(repo, "merge", "--no-ff", "--no-commit", "feature"); err == nil {
		t.Fatal("merge deveria conflitar")
	}
	w := &Worktree{Path: repo}
	if err := w.AbortMergeAndReset(ctx, oldHead); err != nil {
		t.Fatalf("AbortMergeAndReset: %v", err)
	}
	head, err := w.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if head != oldHead {
		t.Fatalf("HEAD = %s, esperado %s", head, oldHead)
	}
	if merging, err := w.HasMergeHead(ctx); err != nil || merging {
		t.Fatalf("HasMergeHead = %v, %v", merging, err)
	}
	status, err := w.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(status) != "" {
		t.Fatalf("status = %q, esperado limpo", status)
	}
}

func runGitTestErr(dir string, args ...string) (string, error) {
	out, stderr, err := gitOutput(context.Background(), dir, args...)
	return out + stderr, err
}

func TestCommitMergePreservesIndexGitlinks(t *testing.T) {
	ctx := context.Background()
	repo, subRepo, shaA := setupSubmoduleBase(t)
	shaB := writeWorktreeFileAndCommit(t, subRepo, "b.txt", "b\n", "B")

	runGit(t, repo, "checkout", "-b", "feature")
	writeWorktreeFileAndCommit(t, repo, "feature.txt", "feature\n", "feature")
	runGit(t, repo, "checkout", "main")

	wt, err := Create(ctx, repo, t.TempDir(), "run-commitmerge", "main")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	conflicts, err := wt.MergeNoCommit(ctx, "feature")
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("MergeNoCommit: conflicts=%v err=%v", conflicts, err)
	}
	// Índice tem o pin B; checkout local permanece em A.
	runGit(t, wt.Path, "update-index", "--cacheinfo", "160000", shaB, "sub")
	if got := strings.TrimSpace(runGit(t, wt.Path, "-C", "sub", "rev-parse", "HEAD")); got != shaA {
		t.Fatalf("checkout local = %s, esperado %s", got, shaA)
	}
	if err := wt.CommitMerge(ctx); err != nil {
		t.Fatalf("CommitMerge: %v", err)
	}
	if got := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "HEAD:sub")); got != shaB {
		t.Fatalf("gitlink = %s, esperado %s", got, shaB)
	}
}

func TestCommitMergeDoesNotOverwriteConflictSubmodule(t *testing.T) {
	ctx := context.Background()
	repo, subRepo, _ := setupSubmoduleBase(t)
	shaB := writeWorktreeFileAndCommit(t, subRepo, "b.txt", "b\n", "B")
	shaC := writeWorktreeFileAndCommit(t, subRepo, "c.txt", "c\n", "C")

	runGit(t, repo, "checkout", "-b", "feature")
	writeWorktreeFileAndCommit(t, repo, "feature.txt", "feature\n", "feature")
	runGit(t, repo, "checkout", "main")

	wt, err := Create(ctx, repo, t.TempDir(), "run-commitmerge-conflict", "main")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	conflicts, err := wt.MergeNoCommit(ctx, "feature")
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("MergeNoCommit: conflicts=%v err=%v", conflicts, err)
	}
	// Índice tem B; checkout/resolução do caminho em conflito está em C.
	runGit(t, wt.Path, "update-index", "--cacheinfo", "160000", shaB, "sub")
	runGit(t, filepath.Join(wt.Path, "sub"), "-c", "protocol.file.allow=always", "fetch", "origin")
	runGit(t, filepath.Join(wt.Path, "sub"), "checkout", "--detach", shaC)
	if err := wt.CommitMerge(ctx, "sub"); err != nil {
		t.Fatalf("CommitMerge: %v", err)
	}
	if got := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "HEAD:sub")); got != shaC {
		t.Fatalf("gitlink = %s, esperado resolução %s", got, shaC)
	}
}

func TestCheckPushGitlinks(t *testing.T) {
	ctx := context.Background()
	subRepo := newRepo(t)
	shaA := strings.TrimSpace(runGit(t, subRepo, "rev-parse", "HEAD"))
	shaB := writeWorktreeFileAndCommit(t, subRepo, "b.txt", "b\n", "B")
	shaC := writeWorktreeFileAndCommit(t, subRepo, "c.txt", "c\n", "C")

	newRepoWithGitlink := func(t *testing.T) string {
		t.Helper()
		repo := newRepo(t)
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaA, "sub")
		runGit(t, repo, "commit", "-m", "pin A")
		return repo
	}

	t.Run("bloqueia pos-merge", func(t *testing.T) {
		repo := newRepoWithGitlink(t)
		runGit(t, repo, "checkout", "-b", "feature")
		writeWorktreeFileAndCommit(t, repo, "feature.txt", "f\n", "feature")
		runGit(t, repo, "checkout", "main")
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaB, "sub")
		runGit(t, repo, "commit", "-m", "pin B")
		runGit(t, repo, "checkout", "feature")
		if _, err := runGitTestErr(repo, "merge", "--no-ff", "--no-commit", "main"); err != nil {
			t.Fatalf("merge: %v", err)
		}
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaA, "sub")
		runGit(t, repo, "commit", "-m", "merge revertendo pin")
		err := CheckPushGitlinks(ctx, repo, "", "main")
		if err == nil {
			t.Fatal("esperava bloqueio")
		}
		for _, want := range []string{"sub", shaA, shaB} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("erro %q não contém %q", err, want)
			}
		}
	})

	t.Run("sem falso positivo branch atrasada", func(t *testing.T) {
		repo := newRepoWithGitlink(t)
		runGit(t, repo, "checkout", "-b", "feature")
		writeWorktreeFileAndCommit(t, repo, "feature.txt", "f\n", "feature")
		runGit(t, repo, "checkout", "main")
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaB, "sub")
		runGit(t, repo, "commit", "-m", "pin B")
		runGit(t, repo, "checkout", "feature")
		if err := CheckPushGitlinks(ctx, repo, "", "main"); err != nil {
			t.Fatalf("não deveria bloquear: %v", err)
		}
	})

	t.Run("sem falso positivo bump intencional", func(t *testing.T) {
		repo := newRepoWithGitlink(t)
		runGit(t, repo, "checkout", "-b", "feature")
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaC, "sub")
		runGit(t, repo, "commit", "-m", "bump C")
		runGit(t, repo, "checkout", "main")
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaB, "sub")
		runGit(t, repo, "commit", "-m", "pin B")
		runGit(t, repo, "checkout", "feature")
		if err := CheckPushGitlinks(ctx, repo, "", "main"); err != nil {
			t.Fatalf("não deveria bloquear: %v", err)
		}
	})

	t.Run("bloqueia pin historico", func(t *testing.T) {
		repo := newRepoWithGitlink(t) // pin A
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaC, "sub")
		runGit(t, repo, "commit", "-m", "pin C")
		runGit(t, repo, "checkout", "-b", "feature")
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaA, "sub")
		runGit(t, repo, "commit", "-m", "volta pin A")
		runGit(t, repo, "checkout", "main")
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaB, "sub")
		runGit(t, repo, "commit", "-m", "pin B")
		runGit(t, repo, "checkout", "feature")
		err := CheckPushGitlinks(ctx, repo, "", "main")
		if err == nil {
			t.Fatal("esperava bloqueio de pin histórico")
		}
		for _, want := range []string{"sub", shaA, shaB} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("erro %q não contém %q", err, want)
			}
		}
	})

	t.Run("resolve base remota", func(t *testing.T) {
		base := t.TempDir()
		origin := filepath.Join(base, "origin.git")
		runGit(t, base, "init", "--bare", origin)
		repo := newRepo(t)
		runGit(t, repo, "remote", "add", "origin", origin)
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaA, "sub")
		runGit(t, repo, "commit", "-m", "pin A")
		m1 := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaB, "sub")
		runGit(t, repo, "commit", "-m", "pin B")
		m2 := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
		runGit(t, repo, "push", "-u", "origin", "main")
		// origin/main em pin B (m2), branch local main atrasada em pin A (m1).
		runGit(t, repo, "checkout", "-b", "feature", m2)
		runGit(t, repo, "branch", "-f", "main", m1)
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaA, "sub")
		runGit(t, repo, "commit", "-m", "reverte pin")
		err := CheckPushGitlinks(ctx, repo, "origin", "main")
		if err == nil {
			t.Fatal("esperava bloqueio usando origin/main")
		}
		for _, want := range []string{"sub", shaA, shaB} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("erro %q não contém %q", err, want)
			}
		}
	})

	t.Run("resolve base remota com refspec restrito e ref velha", func(t *testing.T) {
		base := t.TempDir()
		origin := filepath.Join(base, "origin.git")
		runGit(t, base, "init", "--bare", origin)
		repo := newRepo(t)
		runGit(t, repo, "remote", "add", "origin", origin)
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaA, "sub")
		runGit(t, repo, "commit", "-m", "pin A")
		runGit(t, repo, "push", "-u", "origin", "main")
		oldMain := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaB, "sub")
		runGit(t, repo, "commit", "-m", "pin B")
		newMain := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
		runGit(t, repo, "push", "origin", "main")
		runGit(t, repo, "checkout", "-b", "feature")
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000", shaA, "sub")
		runGit(t, repo, "commit", "-m", "feature reverte pin")
		runGit(t, repo, "config", "--replace-all", "remote.origin.fetch", "+refs/heads/other:refs/remotes/origin/other")
		runGit(t, repo, "update-ref", "refs/remotes/origin/main", oldMain)
		beforeConfig := strings.TrimSpace(runGit(t, repo, "config", "--get-all", "remote.origin.fetch"))

		err := CheckPushGitlinks(context.Background(), repo, "origin", "main")
		if err == nil {
			t.Fatal("esperava bloqueio usando head remoto atual")
		}
		for _, want := range []string{"sub", shaA, shaB} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("erro %q não contém %q", err, want)
			}
		}
		if got := strings.TrimSpace(runGit(t, repo, "rev-parse", "refs/remotes/origin/main")); got != newMain {
			t.Fatalf("refs/remotes/origin/main = %q, esperado %q", got, newMain)
		}
		if afterConfig := strings.TrimSpace(runGit(t, repo, "config", "--get-all", "remote.origin.fetch")); afterConfig != beforeConfig {
			t.Fatalf("remote.origin.fetch mudou: %q -> %q", beforeConfig, afterConfig)
		}
	})

	t.Run("base inexistente", func(t *testing.T) {
		repo := newRepoWithGitlink(t)
		if err := CheckPushGitlinks(ctx, repo, "", "nao-existe"); err == nil {
			t.Fatal("esperava erro de base indisponível")
		}
	})

	t.Run("historias nao relacionadas", func(t *testing.T) {
		repo := newRepo(t)
		runGit(t, repo, "checkout", "--orphan", "orphan")
		runGit(t, repo, "rm", "-rf", ".")
		writeWorktreeFileAndCommit(t, repo, "orphan.txt", "o\n", "orphan")
		if err := CheckPushGitlinks(ctx, repo, "", "main"); err == nil {
			t.Fatal("esperava erro sem merge-base")
		}
	})
}

func TestAlignSubmodulesNested(t *testing.T) {
	ctx := context.Background()

	t.Run("SyncBase alinha submódulos aninhados", func(t *testing.T) {
		nestedRepo := newRepo(t)
		nA := strings.TrimSpace(runGit(t, nestedRepo, "rev-parse", "HEAD"))

		outerRepo := newRepo(t)
		addSubmodule(t, outerRepo, nestedRepo, "nested")
		runGit(t, outerRepo, "commit", "-m", "add nested")
		sA := strings.TrimSpace(runGit(t, outerRepo, "rev-parse", "HEAD"))

		repo := newRepo(t)
		addSubmodule(t, repo, outerRepo, "sub")
		runGit(t, repo, "commit", "-m", "add sub at A")

		nB := writeWorktreeFileAndCommit(t, nestedRepo, "nested-b.txt", "b\n", "nested B")
		syncSubmodulePin(t, outerRepo, "nested", nB)
		sB := strings.TrimSpace(runGit(t, outerRepo, "rev-parse", "HEAD"))

		wt, err := Create(ctx, repo, t.TempDir(), "run-nested-align", "")
		if err != nil {
			t.Fatal(err)
		}
		writeWorktreeFileAndCommit(t, wt.Path, "feature.txt", "feature\n", "feature")
		runGit(t, wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
		if got := strings.TrimSpace(runGit(t, filepath.Join(wt.Path, "sub"), "rev-parse", "HEAD")); got != sA {
			t.Fatalf("checkout inicial de sub = %s, esperado %s", got, sA)
		}
		if got := strings.TrimSpace(runGit(t, filepath.Join(wt.Path, "sub", "nested"), "rev-parse", "HEAD")); got != nA {
			t.Fatalf("checkout inicial de sub/nested = %s, esperado %s", got, nA)
		}

		// A base atualiza o pin de sub para sB, que aponta nested para nB.
		runGit(t, filepath.Join(repo, "sub"), "-c", "protocol.file.allow=always", "fetch", "origin")
		runGit(t, filepath.Join(repo, "sub"), "checkout", "--detach", sB)
		runGit(t, repo, "add", "sub")
		runGit(t, repo, "commit", "-m", "pin sub B")

		result, err := wt.SyncBase(ctx, "main")
		if err != nil {
			t.Fatalf("SyncBase: %v", err)
		}
		if !result.Merged {
			t.Fatalf("result = %+v", result)
		}
		if got := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "HEAD:sub")); got != sB {
			t.Fatalf("gitlink de sub no merge = %s, esperado %s", got, sB)
		}
		if got := strings.TrimSpace(runGit(t, filepath.Join(wt.Path, "sub"), "rev-parse", "HEAD")); got != sB {
			t.Fatalf("checkout de sub = %s, esperado %s", got, sB)
		}
		if got := strings.Fields(runGit(t, wt.Path, "ls-files", "-s", "--", "sub"))[1]; got != sB {
			t.Fatalf("índice do worktree para sub = %s, esperado %s", got, sB)
		}
		if got := strings.TrimSpace(runGit(t, wt.Path, "-C", "sub", "rev-parse", "HEAD:nested")); got != nB {
			t.Fatalf("gitlink de sub/nested no HEAD de sub = %s, esperado %s", got, nB)
		}
		if got := strings.Fields(runGit(t, filepath.Join(wt.Path, "sub"), "ls-files", "-s", "--", "nested"))[1]; got != nB {
			t.Fatalf("índice do submódulo sub para nested = %s, esperado %s", got, nB)
		}
		if got := strings.TrimSpace(runGit(t, filepath.Join(wt.Path, "sub", "nested"), "rev-parse", "HEAD")); got != nB {
			t.Fatalf("checkout de sub/nested = %s, esperado %s", got, nB)
		}
	})

	t.Run("erro de alinhamento aninhado informa caminho combinado", func(t *testing.T) {
		nestedRepo := newRepo(t)
		outerRepo := newRepo(t)
		addSubmodule(t, outerRepo, nestedRepo, "nested")
		runGit(t, outerRepo, "commit", "-m", "add nested")

		repo := newRepo(t)
		addSubmodule(t, repo, outerRepo, "sub")
		runGit(t, repo, "commit", "-m", "add sub at A")

		extra := newRepo(t)
		missing := writeWorktreeFileAndCommit(t, extra, "missing.txt", "missing\n", "ausente no remoto do aninhado")
		runGit(t, outerRepo, "update-index", "--cacheinfo", "160000", missing, "nested")
		runGit(t, outerRepo, "commit", "-m", "pin aninhado ausente")
		sBad := strings.TrimSpace(runGit(t, outerRepo, "rev-parse", "HEAD"))

		wt, err := Create(ctx, repo, t.TempDir(), "run-nested-fail", "")
		if err != nil {
			t.Fatal(err)
		}
		writeWorktreeFileAndCommit(t, wt.Path, "feature.txt", "feature\n", "feature")
		runGit(t, wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")

		runGit(t, filepath.Join(repo, "sub"), "-c", "protocol.file.allow=always", "fetch", "origin")
		runGit(t, filepath.Join(repo, "sub"), "checkout", "--detach", sBad)
		runGit(t, repo, "add", "sub")
		runGit(t, repo, "commit", "-m", "pin sub com aninhado ausente")

		oldHead, err := wt.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = wt.SyncBase(ctx, "main")
		if err == nil {
			t.Fatal("SyncBase deveria falhar no alinhamento do submódulo aninhado")
		}
		if !errors.Is(err, ErrSubmoduleAlignment) {
			t.Fatalf("errors.Is(ErrSubmoduleAlignment) = false: %v", err)
		}
		var alignErr *SubmoduleAlignmentError
		if !errors.As(err, &alignErr) {
			t.Fatalf("errors.As(*SubmoduleAlignmentError) = false: %v", err)
		}
		if alignErr.Path != "sub/nested" || alignErr.Expected != missing {
			t.Fatalf("alignErr = %+v; esperado Path=sub/nested Expected=%s", alignErr, missing)
		}
		for _, want := range []string{"sub/nested", missing} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("erro %q não contém %q", err, want)
			}
		}
		if got := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "HEAD")); got != oldHead {
			t.Fatalf("HEAD = %s, esperado oldHead %s", got, oldHead)
		}
		if merging, mergeErr := wt.HasMergeHead(ctx); mergeErr != nil || merging {
			t.Fatalf("HasMergeHead = %v, %v", merging, mergeErr)
		}
	})
}
