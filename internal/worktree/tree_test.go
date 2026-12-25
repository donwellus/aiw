package worktree

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readIndexFile(t *testing.T, wt *Worktree) []byte {
	t.Helper()
	indexPath := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "--git-path", "index"))
	if !filepath.IsAbs(indexPath) {
		indexPath = filepath.Join(wt.Path, indexPath)
	}
	data, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("lendo índice %s: %v", indexPath, err)
	}
	return data
}

func TestContentTreeRepresentsWorkingStateWithoutMutatingGit(t *testing.T) {
	ctx := context.Background()
	wt := newSnapshotWorktree(t)
	put(t, wt.Path, "a.txt", "a modificado\n")
	remove(t, wt.Path, "dir/c.txt")
	put(t, wt.Path, "novo.txt", "novo\n")
	put(t, wt.Path, "ignorado.log", "log\n")
	put(t, wt.Path, ".aiw-run/segredo.md", "artefato\n")
	put(t, wt.Path, ".aiw-run/novo.txt", "artefato\n")

	want := viewWorktree(t, wt.Path)
	wantBranch := runGit(t, wt.Path, "symbolic-ref", "--short", "HEAD")
	wantIndex := readIndexFile(t, wt)

	tree, err := wt.ContentTree(ctx)
	if err != nil {
		t.Fatalf("ContentTree: %v", err)
	}
	if strings.TrimSpace(tree) == "" {
		t.Fatal("ContentTree devolveu árvore vazia")
	}
	assertSameView(t, want, viewWorktree(t, wt.Path))
	if got := runGit(t, wt.Path, "symbolic-ref", "--short", "HEAD"); got != wantBranch {
		t.Fatalf("branch mudou: %q != %q", got, wantBranch)
	}
	if got := readIndexFile(t, wt); string(got) != string(wantIndex) {
		t.Fatal("bytes do índice real mudaram após ContentTree")
	}
	if !wt.HasTree(ctx, tree) {
		t.Fatalf("HasTree deveria encontrar %s", tree)
	}
	if wt.HasTree(ctx, "0000000000000000000000000000000000000000") {
		t.Fatal("HasTree não deveria encontrar árvore inexistente")
	}

	entries := strings.Fields(runGit(t, wt.Path, "ls-tree", "-r", "--name-only", tree))
	entrySet := map[string]bool{}
	for _, entry := range entries {
		entrySet[entry] = true
	}
	for _, want := range []string{"a.txt", "b.txt", "novo.txt"} {
		if !entrySet[want] {
			t.Fatalf("árvore sem %s: %v", want, entries)
		}
	}
	for _, notWant := range []string{"dir/c.txt", "ignorado.log", ".aiw-run/spec.md", ".aiw-run/novo.txt"} {
		if entrySet[notWant] || strings.Contains(strings.Join(entries, "\n"), notWant) {
			t.Fatalf("árvore não deveria conter %s: %v", notWant, entries)
		}
	}
	list, err := wt.ContentTree(ctx)
	if err != nil || list != tree {
		t.Fatalf("ContentTree não determinística: %q != %q (err=%v)", list, tree, err)
	}
}

func TestDiffTreesCreateModifyDelete(t *testing.T) {
	ctx := context.Background()
	wt := newSnapshotWorktree(t)
	from, err := wt.ContentTree(ctx)
	if err != nil {
		t.Fatalf("ContentTree inicial: %v", err)
	}
	put(t, wt.Path, "a.txt", strings.Repeat("z", 80)+"\n")
	remove(t, wt.Path, "b.txt")
	put(t, wt.Path, "novo.txt", strings.Repeat("n", 80)+"\n")
	to, err := wt.ContentTree(ctx)
	if err != nil {
		t.Fatalf("ContentTree final: %v", err)
	}
	want := viewWorktree(t, wt.Path)
	wantBranch := runGit(t, wt.Path, "symbolic-ref", "--short", "HEAD")
	wantIndex := readIndexFile(t, wt)

	diff, err := wt.DiffTrees(ctx, from, to)
	if err != nil {
		t.Fatalf("DiffTrees: %v", err)
	}
	for _, marker := range []string{
		"diff --git a/a.txt b/a.txt",
		"diff --git a/b.txt b/b.txt",
		"deleted file mode",
		"diff --git a/novo.txt b/novo.txt",
		"new file mode",
	} {
		if !strings.Contains(diff, marker) {
			t.Fatalf("diff sem %q:\n%s", marker, diff)
		}
	}
	if strings.Contains(diff, ".aiw-run") || strings.Contains(diff, "ignorado.log") {
		t.Fatalf("diff incluiu arquivos que deveriam ficar fora:\n%s", diff)
	}
	assertSameView(t, want, viewWorktree(t, wt.Path))
	if got := runGit(t, wt.Path, "symbolic-ref", "--short", "HEAD"); got != wantBranch {
		t.Fatalf("branch mudou após DiffTrees: %q != %q", got, wantBranch)
	}
	if got := readIndexFile(t, wt); string(got) != string(wantIndex) {
		t.Fatal("bytes do índice real mudaram após DiffTrees")
	}
	if !wt.HasTree(ctx, from) || !wt.HasTree(ctx, to) {
		t.Fatal("HasTree deveria encontrar as duas árvores")
	}
}
