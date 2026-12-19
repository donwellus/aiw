package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMakeTreeWritablePreservesBitsAndIgnoresSymlinks(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	readOnly := filepath.Join(dir, "readonly.txt")
	if err := os.WriteFile(readOnly, []byte("ro\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	execFile := filepath.Join(dir, "exec.sh")
	if err := os.WriteFile(execFile, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	externalDir := t.TempDir()
	external := filepath.Join(externalDir, "external.txt")
	if err := os.WriteFile(external, []byte("externo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(external, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(external, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(readOnly, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(execFile, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o755)
		_ = os.Chmod(readOnly, 0o644)
		_ = os.Chmod(execFile, 0o700)
		_ = os.Chmod(external, 0o644)
	})

	makeTreeWritable(root)

	assertPerm := func(path string, want os.FileMode) {
		t.Helper()
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s perm = %o, esperado %o", path, got, want)
		}
	}
	assertPerm(dir, 0o755)
	assertPerm(readOnly, 0o644)
	assertPerm(execFile, 0o700)

	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink foi substituído: %s", link)
	}
	extInfo, err := os.Stat(external)
	if err != nil {
		t.Fatal(err)
	}
	if got := extInfo.Mode().Perm(); got != 0o444 {
		t.Fatalf("alvo do symlink perm = %o, esperado 444", got)
	}
	data, err := os.ReadFile(external)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "externo\n" {
		t.Fatalf("conteúdo do alvo alterado: %q", data)
	}
}

func TestRemoveReadOnlyDirectory(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("plz-out/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", ".gitignore")
	runGit(t, repo, "commit", "-m", "ignore plz-out")

	wt, err := Create(ctx, repo, t.TempDir(), "run-readonly", "")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(wt.Path, "plz-out", "go", "mod", "x@v1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "cache.go")
	if err := os.WriteFile(file, []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o444); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{
		dir,
		filepath.Dir(dir),
		filepath.Dir(filepath.Dir(dir)),
		filepath.Join(wt.Path, "plz-out"),
	} {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = filepath.Walk(wt.Path, func(path string, info os.FileInfo, err error) error {
			if err != nil || info == nil {
				return nil
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return nil
			}
			_ = os.Chmod(path, info.Mode().Perm()|0o200)
			return nil
		})
	})

	if err := wt.Remove(ctx, true); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(wt.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree permaneceu: %v", err)
	}
	if list := runGit(t, repo, "worktree", "list", "--porcelain"); strings.Contains(list, wt.Path) {
		t.Fatalf("worktree ainda registrada: %s", list)
	}
}

func TestRemoveWorktreeWithInitializedSubmodule(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := setupSubmoduleBase(t)
	dataDir := t.TempDir()

	safe, err := Create(ctx, repo, dataDir, "run-sub-safe", "")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, safe.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	if err := safe.Remove(ctx, false); err == nil {
		t.Fatal("Remove(false) deveria falhar com submódulo inicializado")
	}
	if _, err := os.Stat(safe.Path); err != nil {
		t.Fatalf("worktree deveria permanecer após falha segura: %v", err)
	}

	forced, err := Create(ctx, repo, dataDir, "run-sub-forced", "")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, forced.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	if err := forced.Remove(ctx, true); err != nil {
		t.Fatalf("Remove(true): %v", err)
	}
	if _, err := os.Stat(forced.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree permaneceu: %v", err)
	}
	if list := runGit(t, repo, "worktree", "list", "--porcelain"); strings.Contains(list, forced.Path) {
		t.Fatalf("worktree ainda registrada: %s", list)
	}
}

func TestRemoveReportsOrphanDirectory(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	wt, err := Create(ctx, repo, t.TempDir(), "run-orphan", "")
	if err != nil {
		t.Fatal(err)
	}
	gitDir := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "--absolute-git-dir"))
	if err := os.RemoveAll(gitDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt.Path); err != nil {
		t.Fatalf("precondição: worktree deveria existir: %v", err)
	}
	if list := runGit(t, repo, "worktree", "list", "--porcelain"); strings.Contains(list, wt.Path) {
		t.Fatalf("precondição: worktree ainda registrada: %s", list)
	}

	err = wt.Remove(ctx, true)
	if err == nil {
		t.Fatal("Remove deveria retornar erro de órfão")
	}
	msg := err.Error()
	for _, want := range []string{"órfão", wt.Path, "git worktree remove"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("erro %q não contém %q", msg, want)
		}
	}
	if _, statErr := os.Stat(wt.Path); statErr != nil {
		t.Fatalf("diretório órfão não deveria ser apagado: %v", statErr)
	}
}

func TestRemoveStillRegisteredErrorIsNotOrphan(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	dirty, err := Create(ctx, repo, t.TempDir(), "run-dirty-error", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirty.Path, "dirty.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = dirty.Remove(ctx, false)
	if err == nil {
		t.Fatal("Remove(false) deveria falhar com worktree suja")
	}
	if strings.Contains(err.Error(), "órfão") {
		t.Fatalf("worktree ainda registrada não deveria ser classificada órfã: %v", err)
	}
	if list := runGit(t, repo, "worktree", "list", "--porcelain"); !strings.Contains(list, dirty.Path) {
		t.Fatalf("worktree deveria continuar registrada: %s", list)
	}
}
