package worktree

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type worktreeView struct {
	head   string
	status string
	index  string
	files  map[string]string
}

func viewWorktree(t *testing.T, dir string) worktreeView {
	t.Helper()
	view := worktreeView{
		head:   runGit(t, dir, "rev-parse", "HEAD"),
		status: runGit(t, dir, "status", "--porcelain", "-uall"),
		index:  runGit(t, dir, "ls-files", "-s"),
		files:  map[string]string{},
	}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == ".git" {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		view.files[rel] = (info.Mode() &^ 0o022).String() + "\n" + string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func assertSameView(t *testing.T, want, got worktreeView) {
	t.Helper()
	if got.head != want.head {
		t.Errorf("HEAD = %s, esperado %s", got.head, want.head)
	}
	if got.status != want.status {
		t.Errorf("status =\n%s\nesperado\n%s", got.status, want.status)
	}
	if got.index != want.index {
		t.Errorf("índice =\n%s\nesperado\n%s", got.index, want.index)
	}
	for name, content := range want.files {
		if current, ok := got.files[name]; !ok {
			t.Errorf("arquivo %q sumiu", name)
		} else if current != content {
			t.Errorf("arquivo %q = %q, esperado %q", name, current, content)
		}
	}
	for name := range got.files {
		if _, ok := want.files[name]; !ok {
			t.Errorf("arquivo %q sobrou", name)
		}
	}
}

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o666); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func newSnapshotWorktree(t *testing.T) *Worktree {
	t.Helper()
	repo := newRepo(t)
	put(t, repo, "a.txt", "a\n")
	put(t, repo, "b.txt", "b\n")
	put(t, repo, "dir/c.txt", "c\n")
	put(t, repo, ".gitignore", "*.log\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "base")
	wt, err := Create(context.Background(), repo, t.TempDir(), "run-snap", "")
	if err != nil {
		t.Fatal(err)
	}
	put(t, wt.Path, ".aiw-run/spec.md", "spec\n")
	return wt
}

func TestSnapshotRestoresRound(t *testing.T) {
	none := func(*testing.T, *Worktree) {}
	cases := []struct {
		name   string
		before func(*testing.T, *Worktree)
		round  func(*testing.T, *Worktree)
	}{
		{"sem alteração", none, none},
		{"arquivos novos", none, func(t *testing.T, w *Worktree) {
			put(t, w.Path, "novo.txt", "x\n")
			put(t, w.Path, "pasta nova/ação é.txt", "x\n")
			put(t, w.Path, "[ab]*.txt", "x\n")
		}},
		{"arquivo novo com intent-to-add", none, func(t *testing.T, w *Worktree) {
			put(t, w.Path, "novo.txt", "x\n")
			if _, err := w.WorkingFiles(context.Background()); err != nil {
				t.Fatal(err)
			}
		}},
		{"modificação, remoção e modo", none, func(t *testing.T, w *Worktree) {
			put(t, w.Path, "a.txt", "z\n")
			remove(t, w.Path, "dir/c.txt")
			if err := os.Chmod(filepath.Join(w.Path, "b.txt"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"alterações anteriores preservadas", func(t *testing.T, w *Worktree) {
			put(t, w.Path, "a.txt", "antes\n")
			put(t, w.Path, "b.txt", "staged\n")
			runGit(t, w.Path, "add", "b.txt")
			put(t, w.Path, "b.txt", "staged e depois\n")
			put(t, w.Path, "ita.txt", "ita\n")
			runGit(t, w.Path, "add", "-N", "ita.txt")
			put(t, w.Path, "solto.txt", "solto\n")
			remove(t, w.Path, "dir/c.txt")
		}, func(t *testing.T, w *Worktree) {
			put(t, w.Path, "a.txt", "engine\n")
			put(t, w.Path, "b.txt", "engine\n")
			put(t, w.Path, "ita.txt", "engine\n")
			remove(t, w.Path, "solto.txt")
			put(t, w.Path, "dir/c.txt", "engine\n")
			put(t, w.Path, "novo.txt", "x\n")
			runGit(t, w.Path, "add", "-A")
		}},
		{"commit da engine", func(t *testing.T, w *Worktree) {
			put(t, w.Path, "solto.txt", "solto\n")
		}, func(t *testing.T, w *Worktree) {
			put(t, w.Path, "a.txt", "engine\n")
			put(t, w.Path, "novo.txt", "x\n")
			runGit(t, w.Path, "add", "-A")
			runGit(t, w.Path, "commit", "-m", "engine")
		}},
		{"gitignore esconde arquivo novo", none, func(t *testing.T, w *Worktree) {
			put(t, w.Path, ".gitignore", "*.log\n*.tmp\n")
			put(t, w.Path, "novo.tmp", "x\n")
		}},
		{"gitignore deixa de ignorar arquivo antigo", func(t *testing.T, w *Worktree) {
			put(t, w.Path, "antigo.log", "log\n")
			put(t, w.Path, "[ab].log", "log\n")
			put(t, w.Path, "a.log", "log\n")
		}, func(t *testing.T, w *Worktree) {
			put(t, w.Path, ".gitignore", "")
		}},
		{"ignorado adicionado à força", func(t *testing.T, w *Worktree) {
			put(t, w.Path, "antigo.log", "log\n")
		}, func(t *testing.T, w *Worktree) {
			runGit(t, w.Path, "add", "-f", "antigo.log")
		}},
		{"arquivo novo em pasta que só tinha ignorados", func(t *testing.T, w *Worktree) {
			put(t, w.Path, "onlylog/a.log", "log\n")
			put(t, w.Path, "fundo/x/y/b.log", "log\n")
		}, func(t *testing.T, w *Worktree) {
			put(t, w.Path, "onlylog/novo.txt", "x\n")
			put(t, w.Path, "fundo/x/y/novo.txt", "x\n")
			put(t, w.Path, "fundo/x/novo.txt", "x\n")
		}},
		{"pasta ignorada deixa de ser ignorada", func(t *testing.T, w *Worktree) {
			put(t, w.Path, ".gitignore", "*.log\nbuild/\n")
			put(t, w.Path, "build/sub/antigo.o", "o\n")
		}, func(t *testing.T, w *Worktree) {
			put(t, w.Path, ".gitignore", "")
			put(t, w.Path, "novo.txt", "x\n")
		}},
		{"arquivo rastreado em pasta ignorada", func(t *testing.T, w *Worktree) {
			put(t, w.Path, ".gitignore", "*.log\nbuild/\n")
			put(t, w.Path, "build/rastreado.txt", "antes\n")
			runGit(t, w.Path, "add", "-f", "build/rastreado.txt")
			put(t, w.Path, "build/antigo.o", "o\n")
			put(t, w.Path, "build/sub/antigo.o", "o\n")
		}, func(t *testing.T, w *Worktree) {
			put(t, w.Path, "build/rastreado.txt", "engine\n")
		}},
		{"renomeação no índice antes da rodada", func(t *testing.T, w *Worktree) {
			put(t, w.Path, "onlylog/a.log", "log\n")
			runGit(t, w.Path, "mv", "a.txt", "renomeado.txt")
		}, func(t *testing.T, w *Worktree) {
			put(t, w.Path, "renomeado.txt", "engine\n")
			put(t, w.Path, "onlylog/novo.txt", "x\n")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			wt := newSnapshotWorktree(t)
			tc.before(t, wt)
			want := viewWorktree(t, wt.Path)

			snap, err := wt.Snapshot(ctx)
			if err != nil {
				t.Fatalf("Snapshot: %v", err)
			}
			assertSameView(t, want, viewWorktree(t, wt.Path))

			tc.round(t, wt)
			if err := wt.RestoreSnapshot(ctx, snap); err != nil {
				t.Fatalf("RestoreSnapshot: %v", err)
			}
			assertSameView(t, want, viewWorktree(t, wt.Path))
			assertNoTemporaryIndex(t, wt)
		})
	}
}

func TestSnapshotPreservesExactFilePermissions(t *testing.T) {
	ctx := context.Background()
	wt := newSnapshotWorktree(t)
	path := filepath.Join(wt.Path, "a.txt")
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	want := viewWorktree(t, wt.Path)
	snap, err := wt.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	// Recria o arquivo como o checkout do git faria (modo sujeito ao umask).
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wt.RestoreSnapshot(ctx, snap); err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	assertSameView(t, want, viewWorktree(t, wt.Path))
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("permissões = %o; esperado 640", info.Mode().Perm())
	}
}

func TestRestoreFileModesSkipsSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink("target.txt", link); err != nil {
		t.Fatal(err)
	}
	if err := restoreFileModes(dir, map[string]fs.FileMode{"link.txt": 0o644}); err != nil {
		t.Fatalf("restoreFileModes: %v", err)
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("chmod seguiu symlink; permissões do alvo = %o", info.Mode().Perm())
	}
}

func assertNoTemporaryIndex(t *testing.T, wt *Worktree) {
	t.Helper()
	gitDir := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "--absolute-git-dir"))
	left, err := filepath.Glob(filepath.Join(gitDir, "aiw-index-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Fatalf("índices temporários não removidos: %v", left)
	}
}

func TestSnapshotKeepsRunArtifactsWithoutExclude(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	wt := &Worktree{Repo: repo, Path: repo, Branch: "main"}
	put(t, repo, ".aiw-run/spec.md", "spec\n")
	snap, err := wt.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	put(t, repo, ".aiw-run/spec.md", "spec 2\n")
	put(t, repo, ".aiw-run/novo.md", "novo\n")
	put(t, repo, "novo.txt", "x\n")
	if err := wt.RestoreSnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{".aiw-run/spec.md": "spec 2\n", ".aiw-run/novo.md": "novo\n"} {
		data, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil || string(data) != content {
			t.Errorf("%s = %q, %v", name, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(repo, "novo.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("novo.txt deveria sumir: %v", err)
	}
}

func TestRestoreSnapshotRejectsBranchChange(t *testing.T) {
	ctx := context.Background()
	wt := newSnapshotWorktree(t)
	snap, err := wt.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, wt.Path, "checkout", "-b", "outra")
	put(t, wt.Path, "novo.txt", "x\n")
	if err := wt.RestoreSnapshot(ctx, snap); err == nil || !strings.Contains(err.Error(), "branch") {
		t.Fatalf("esperava erro de branch trocada, obtido %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "novo.txt")); err != nil {
		t.Fatalf("worktree não deveria mudar: %v", err)
	}
}

func TestSnapshotRestoresSubmodulePin(t *testing.T) {
	ctx := context.Background()
	repo, subRepo, shaA := setupSubmoduleBase(t)
	shaB := writeWorktreeFileAndCommit(t, subRepo, "b.txt", "b\n", "B")
	wt, err := Create(ctx, repo, t.TempDir(), "run-sub", "")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, wt.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
	want := runGit(t, wt.Path, "status", "--porcelain")
	snap, err := wt.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(wt.Path, "sub")
	runGit(t, sub, "-c", "protocol.file.allow=always", "fetch", "origin")
	runGit(t, sub, "checkout", "--detach", shaB)
	runGit(t, wt.Path, "add", "sub")
	if err := wt.RestoreSnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runGit(t, sub, "rev-parse", "HEAD")); got != shaA {
		t.Fatalf("submódulo = %s, esperado %s", got, shaA)
	}
	if got := runGit(t, wt.Path, "status", "--porcelain"); got != want {
		t.Fatalf("status = %q, esperado %q", got, want)
	}
}
