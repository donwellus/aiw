package worktree

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
	return stdout.String()
}

func newRepo(t *testing.T) string {
	t.Helper()
	return newRepoAt(t, t.TempDir())
}

func newRepoAt(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "initial")
	return dir
}

func canonicalPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", path, err)
	}
	return resolved
}

func assertIdentity(t *testing.T, dir string) {
	t.Helper()
	for _, format := range []string{"%an <%ae>", "%cn <%ce>"} {
		if got := strings.TrimSpace(runGit(t, dir, "log", "-1", "--format="+format)); got != "Test <test@example.com>" {
			t.Fatalf("identidade %s = %q", format, got)
		}
	}
}

func TestCanonicalProjectRootFromAIWWorktree(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	wt, err := Create(ctx, repo, filepath.Join(repo, ".aiw"), "run-root", "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := CanonicalProjectRoot(ctx, wt.Path)
	if err != nil {
		t.Fatal(err)
	}
	if canonicalPath(t, got) != canonicalPath(t, repo) {
		t.Fatalf("root = %q, esperado %q", got, repo)
	}
	got, err = CanonicalProjectRoot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("root do repo principal = %q, esperado vazio", got)
	}
}

func TestCanonicalProjectRootFromSymlinkedRepo(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	real := filepath.Join(base, "real")
	newRepoAt(t, real)

	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	wantRoot := canonicalPath(t, real)
	if canonicalPath(t, link) != wantRoot {
		t.Fatalf("symlink não aponta para o repo real: %q", link)
	}

	wt, err := Create(ctx, link, filepath.Join(link, ".aiw"), "run-symlink", "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := CanonicalProjectRoot(ctx, wt.Path)
	if err != nil {
		t.Fatal(err)
	}
	if got != wantRoot {
		t.Fatalf("root = %q, esperado canônico %q", got, wantRoot)
	}

	got, err = CanonicalProjectRoot(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("root do repo principal via symlink = %q, esperado vazio", got)
	}
}

func TestCreateDiffCommitRemove(t *testing.T) {
	repo := newRepo(t)
	dataDir := t.TempDir()
	ctx := context.Background()

	wt, err := Create(ctx, repo, dataDir, "run-1", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if wt.Branch != "aiw/run-1" {
		t.Fatalf("branch = %q", wt.Branch)
	}
	if _, err := os.Stat(wt.Path); err != nil {
		t.Fatalf("worktree não existe: %v", err)
	}

	if err := os.WriteFile(filepath.Join(wt.Path, "feature.txt"), []byte("conteúdo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wt.Path, ".aiw-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, ".aiw-run", "spec.md"), []byte("spec\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	diff, err := wt.Diff(ctx)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if !strings.Contains(diff, "feature.txt") {
		t.Fatalf("diff sem feature.txt:\n%s", diff)
	}
	if strings.Contains(diff, "spec.md") {
		t.Fatalf("diff não deveria conter .aiw-run:\n%s", diff)
	}

	committed, err := wt.Commit(ctx, "aiw: teste")
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if !committed {
		t.Fatal("esperava commit criado")
	}
	assertIdentity(t, wt.Path)
	ahead, err := wt.CommitsAhead(ctx)
	if err != nil {
		t.Fatalf("CommitsAhead: %v", err)
	}
	if ahead != 1 {
		t.Fatalf("CommitsAhead = %d", ahead)
	}

	files := runGit(t, wt.Path, "show", "--name-only", "--pretty=format:", "HEAD")
	if !strings.Contains(files, "feature.txt") {
		t.Fatalf("commit sem feature.txt: %q", files)
	}
	if strings.Contains(files, ".aiw-run") {
		t.Fatalf("commit incluiu .aiw-run: %q", files)
	}

	if got := DefaultBranch(ctx, repo, ""); got != "main" {
		t.Fatalf("DefaultBranch = %q", got)
	}

	if err := wt.Remove(ctx, false); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Fatalf("worktree ainda existe: %v", err)
	}
}

func TestCreateConcurrent(t *testing.T) {
	repo := newRepo(t)
	dataDir := t.TempDir()
	ctx := context.Background()
	var wg sync.WaitGroup
	var failures int32
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			if _, err := Create(ctx, repo, dataDir, "concurrent-"+string(rune('a'+index)), ""); err != nil {
				atomic.AddInt32(&failures, 1)
				t.Errorf("Create %d: %v", index, err)
			}
		}(i)
	}
	wg.Wait()
	if failures != 0 {
		t.Fatalf("falhas = %d", failures)
	}
	output := runGit(t, repo, "worktree", "list", "--porcelain")
	count := strings.Count(output, "worktree ")
	if count < 4 {
		t.Fatalf("worktrees = %d, esperado 4 (principal + 3)", count)
	}
}

func TestRemoveSafetyAndBranches(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	dataDir := t.TempDir()

	dirty, err := Create(ctx, repo, dataDir, "run-dirty", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirty.Path, "dirty.txt"), []byte("pendente\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dirty.Remove(ctx, false); err == nil {
		t.Fatal("remoção segura deveria falhar com worktree sujo")
	}
	if err := dirty.Remove(ctx, true); err != nil {
		t.Fatalf("remoção forçada: %v", err)
	}

	unmerged, err := Create(ctx, repo, dataDir, "run-unmerged", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unmerged.Path, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := unmerged.Commit(ctx, "aiw: unmerged"); err != nil {
		t.Fatal(err)
	}
	if ok, err := BranchExists(ctx, repo, unmerged.Branch); err != nil || !ok {
		t.Fatalf("BranchExists = %v, %v", ok, err)
	}
	if merged, err := BranchMerged(ctx, repo, unmerged.Branch, "main"); err != nil || merged {
		t.Fatalf("BranchMerged = %v, %v", merged, err)
	}
	if err := unmerged.Remove(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := DeleteBranch(ctx, repo, unmerged.Branch, false); err == nil {
		t.Fatal("branch não merged deveria falhar com -d")
	}
	if err := DeleteBranch(ctx, repo, unmerged.Branch, true); err != nil {
		t.Fatalf("delete forçado: %v", err)
	}

	merged, err := Create(ctx, repo, dataDir, "run-merged", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(merged.Path, "merged.txt"), []byte("merged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := merged.Commit(ctx, "aiw: merged"); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "merge", "--no-ff", merged.Branch, "-m", "merge run")
	if ok, err := BranchMerged(ctx, repo, merged.Branch, "main"); err != nil || !ok {
		t.Fatalf("BranchMerged após merge = %v, %v", ok, err)
	}
	if err := merged.Remove(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := DeleteBranch(ctx, repo, merged.Branch, false); err != nil {
		t.Fatalf("delete merged: %v", err)
	}
	if ok, err := BranchExists(ctx, repo, merged.Branch); err != nil || ok {
		t.Fatalf("branch ainda existe: %v, %v", ok, err)
	}
}

func TestResolveBaseRef(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)

	ref, ok, err := ResolveBaseRef(ctx, repo, "main", "origin")
	if err != nil || !ok || ref != "refs/heads/main" {
		t.Fatalf("base local = %q %v %v", ref, ok, err)
	}

	sha := strings.TrimSpace(runGit(t, repo, "rev-parse", "main"))
	runGit(t, repo, "update-ref", "refs/remotes/upstream/release", sha)
	ref, ok, err = ResolveBaseRef(ctx, repo, "release", " upstream ")
	if err != nil || !ok || ref != "refs/remotes/upstream/release" {
		t.Fatalf("base remota = %q %v %v", ref, ok, err)
	}

	runGit(t, repo, "branch", "release")
	ref, ok, err = ResolveBaseRef(ctx, repo, "release", "upstream")
	if err != nil || !ok || ref != "refs/heads/release" {
		t.Fatalf("local deveria vencer a remota = %q %v %v", ref, ok, err)
	}
	runGit(t, repo, "branch", "-D", "release")

	for _, remote := range []string{"", "none", " NONE "} {
		ref, ok, err = ResolveBaseRef(ctx, repo, "release", remote)
		if err != nil || ok || ref != "" {
			t.Fatalf("remote %q deveria ignorar remota: %q %v %v", remote, ref, ok, err)
		}
	}
	if ref, ok, err = ResolveBaseRef(ctx, repo, "ghost", "upstream"); err != nil || ok || ref != "" {
		t.Fatalf("base ausente = %q %v %v", ref, ok, err)
	}
	if ref, ok, err = ResolveBaseRef(ctx, repo, "  ", "upstream"); err != nil || ok || ref != "" {
		t.Fatalf("base vazia = %q %v %v", ref, ok, err)
	}
}

func TestBranchMergedInBase(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)

	runGit(t, repo, "checkout", "-b", "run-feature")
	if err := os.WriteFile(filepath.Join(repo, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "feature")
	runGit(t, repo, "checkout", "main")
	runGit(t, repo, "branch", "carrier", "main")
	runGit(t, repo, "checkout", "carrier")
	runGit(t, repo, "merge", "--no-ff", "run-feature", "-m", "merge feature")
	mergedSHA := strings.TrimSpace(runGit(t, repo, "rev-parse", "carrier"))
	runGit(t, repo, "checkout", "main")

	runGit(t, repo, "update-ref", "refs/remotes/origin/main", mergedSHA)
	merged, baseFound, err := BranchMergedInBase(ctx, repo, "run-feature", "main", "origin")
	if err != nil || !baseFound || merged {
		t.Fatalf("base local deveria vencer remota: merged=%v baseFound=%v err=%v", merged, baseFound, err)
	}

	runGit(t, repo, "update-ref", "refs/remotes/upstream/release", mergedSHA)
	merged, baseFound, err = BranchMergedInBase(ctx, repo, "run-feature", "release", "upstream")
	if err != nil || !baseFound || !merged {
		t.Fatalf("base remota merged = merged=%v baseFound=%v err=%v", merged, baseFound, err)
	}

	mainSHA := strings.TrimSpace(runGit(t, repo, "rev-parse", "main"))
	runGit(t, repo, "update-ref", "refs/remotes/upstream/release-open", mainSHA)
	merged, baseFound, err = BranchMergedInBase(ctx, repo, "run-feature", "release-open", "upstream")
	if err != nil || !baseFound || merged {
		t.Fatalf("base remota não merged = merged=%v baseFound=%v err=%v", merged, baseFound, err)
	}

	merged, baseFound, err = BranchMergedInBase(ctx, repo, "run-feature", "release", "none")
	if err != nil || baseFound || merged {
		t.Fatalf("remote none deveria tratar base como ausente: merged=%v baseFound=%v err=%v", merged, baseFound, err)
	}
	merged, baseFound, err = BranchMergedInBase(ctx, repo, "run-feature", "ghost", "upstream")
	if err != nil || baseFound || merged {
		t.Fatalf("base ausente = merged=%v baseFound=%v err=%v", merged, baseFound, err)
	}

	merged, baseFound, err = BranchMergedInBase(ctx, repo, "run-feature", "main", "")
	if err != nil || !baseFound || merged {
		t.Fatalf("main local deveria existir e não conter a branch: merged=%v baseFound=%v err=%v", merged, baseFound, err)
	}
	merged, baseFound, err = BranchMergedInBase(ctx, repo, "aiw/nao-existe", "main", "")
	if err == nil || !baseFound || merged {
		t.Fatalf("erro real do merge-base deveria propagar: merged=%v baseFound=%v err=%v", merged, baseFound, err)
	}
	if merged, baseFound, err = BranchMergedInBase(ctx, repo, "", "main", ""); err != nil || !baseFound || merged {
		t.Fatalf("branch vazia com base presente = merged=%v baseFound=%v err=%v", merged, baseFound, err)
	}
}

func TestSyncBaseBringsMainIntoWorktree(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	wt, err := Create(ctx, repo, t.TempDir(), "run-sync", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "main advance")

	behind, target, err := wt.BaseBehind(ctx, "main")
	if err != nil || !behind || target == "" {
		t.Fatalf("BaseBehind = %v %q %v", behind, target, err)
	}
	result, err := wt.SyncBase(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Merged || result.NewBase == "" {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "base.txt")); err != nil {
		t.Fatalf("main não foi trazida: %v", err)
	}
	behind, _, err = wt.BaseBehind(ctx, "main")
	if err != nil || behind {
		t.Fatalf("worktree continua atrás: %v %v", behind, err)
	}
	if result, err := wt.SyncBase(ctx, "main"); err != nil || result.Merged {
		t.Fatalf("sync repetido = %+v, %v", result, err)
	}
}

func TestSyncBaseReportsConflicts(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	wt, err := Create(ctx, repo, t.TempDir(), "run-sync-conflict", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "README.md"), []byte("branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(ctx, "aiw: branch"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "main change")
	result, err := wt.SyncBase(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Conflicts) != 1 || result.Conflicts[0] != "README.md" {
		t.Fatalf("conflicts = %+v", result.Conflicts)
	}
	if err := wt.AbortMerge(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMergeConflictResolveAndCommit(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	dataDir := t.TempDir()
	wt, err := Create(ctx, repo, dataDir, "run-conflict", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "README.md"), []byte("branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(ctx, "aiw: branch change"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "main change")

	conflicts, err := wt.Merge(ctx, "main")
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if len(conflicts) != 1 || conflicts[0] != "README.md" {
		t.Fatalf("conflicts = %+v", conflicts)
	}
	if files, err := wt.ConflictFiles(ctx); err != nil || len(files) != 1 {
		t.Fatalf("ConflictFiles = %+v, %v", files, err)
	}
	if err := wt.AbortMerge(ctx); err != nil {
		t.Fatalf("AbortMerge: %v", err)
	}
	if files, err := wt.ConflictFiles(ctx); err != nil || len(files) != 0 {
		t.Fatalf("conflitos após abort = %+v, %v", files, err)
	}

	conflicts, err = wt.Merge(ctx, "main")
	if err != nil || len(conflicts) != 1 {
		t.Fatalf("Merge 2 = %+v, %v", conflicts, err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "README.md"), []byte("resolved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wt.Add(ctx, "README.md"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := wt.CommitMerge(ctx); err != nil {
		t.Fatalf("CommitMerge: %v", err)
	}
	assertIdentity(t, wt.Path)
	if files, err := wt.ConflictFiles(ctx); err != nil || len(files) != 0 {
		t.Fatalf("conflitos finais = %+v, %v", files, err)
	}
	if _, err := wt.Head(ctx); err != nil {
		t.Fatalf("Head: %v", err)
	}
}

func TestMergeCommitUsesConfiguredIdentity(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	wt, err := Create(ctx, repo, t.TempDir(), "run-merge", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "branch.txt"), []byte("branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(ctx, "aiw: branch change"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "main.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "main change")

	conflicts, err := wt.Merge(ctx, "main")
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if len(conflicts) != 0 {
		t.Fatalf("conflicts = %+v", conflicts)
	}
	assertIdentity(t, wt.Path)
}

func TestCommitRejectsDependencySymlink(t *testing.T) {
	repo := newRepo(t)
	dataDir := t.TempDir()
	ctx := context.Background()
	wt, err := Create(ctx, repo, dataDir, "run-dep", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repo, "node_modules"), filepath.Join(wt.Path, "node_modules")); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(ctx, "aiw: não deveria commitar dependência"); err == nil {
		t.Fatal("commit com symlink node_modules deveria falhar")
	}
}

func TestWorktreeRebaseCleanAndReset(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	base := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	wtPath := filepath.Join(t.TempDir(), "wt-rebase")
	runGit(t, repo, "worktree", "add", "-b", "feature", wtPath, base)
	if err := os.WriteFile(filepath.Join(wtPath, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wtPath, "add", "-A")
	runGit(t, wtPath, "commit", "-m", "feature")
	if err := os.WriteFile(filepath.Join(repo, "main.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "main")

	wt := &Worktree{Repo: repo, Path: wtPath, Branch: "feature"}
	conflicts, err := wt.Rebase(ctx, "main")
	if err != nil {
		t.Fatalf("rebase: %v", err)
	}
	if len(conflicts) != 0 {
		t.Fatalf("conflicts = %+v", conflicts)
	}
	head, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	contains, err := wt.Contains(ctx, strings.TrimSpace(runGit(t, repo, "rev-parse", "main")))
	if err != nil || !contains {
		t.Fatalf("rebase não incluiu main: contains=%v err=%v", contains, err)
	}
	if err := wt.ResetHard(ctx, base); err != nil {
		t.Fatal(err)
	}
	resetHead, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resetHead != base || resetHead == head {
		t.Fatalf("reset head = %s, base = %s, rebased = %s", resetHead, base, head)
	}
}

func TestWorktreeRebaseConflictAbort(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "conflict.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "base conflict file")
	base := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	wtPath := filepath.Join(t.TempDir(), "wt-rebase-conflict")
	runGit(t, repo, "worktree", "add", "-b", "feature", wtPath, base)
	if err := os.WriteFile(filepath.Join(wtPath, "conflict.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wtPath, "add", "-A")
	runGit(t, wtPath, "commit", "-m", "feature change")
	if err := os.WriteFile(filepath.Join(repo, "conflict.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "main change")

	wt := &Worktree{Repo: repo, Path: wtPath, Branch: "feature"}
	conflicts, err := wt.Rebase(ctx, "main")
	if err != nil {
		t.Fatalf("rebase com conflito não deve retornar erro: %v", err)
	}
	if len(conflicts) == 0 || conflicts[0] != "conflict.txt" {
		t.Fatalf("conflicts = %+v", conflicts)
	}
	if err := wt.AbortRebase(ctx); err != nil {
		t.Fatalf("abort rebase: %v", err)
	}
	if err := wt.ResetHard(ctx, base); err != nil {
		t.Fatal(err)
	}
	if head, err := wt.Head(ctx); err != nil || head != base {
		t.Fatalf("head = %s err=%v, esperado %s", head, err, base)
	}
}

func TestWorktreePushForceWithLeaseAndLogOneline(t *testing.T) {
	ctx := context.Background()
	origin := filepath.Join(t.TempDir(), "origin.git")
	runGit(t, t.TempDir(), "init", "--bare", origin)
	repo := newRepo(t)
	runGit(t, repo, "remote", "add", "origin", origin)
	runGit(t, repo, "push", "-u", "origin", "main")
	base := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))

	wtPath := filepath.Join(t.TempDir(), "wt-push")
	runGit(t, repo, "worktree", "add", "-b", "feature", wtPath, base)
	wt := &Worktree{Repo: repo, Path: wtPath, Branch: "feature"}
	if err := wt.Push(ctx); err != nil {
		t.Fatalf("push inicial: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtPath, "one.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wtPath, "add", "-A")
	runGit(t, wtPath, "commit", "-m", "one")
	first, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtPath, "one.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wtPath, "add", "-A")
	runGit(t, wtPath, "commit", "--amend", "-m", "two")
	second, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("amend não reescreveu o commit")
	}
	if err := wt.PushForceWithLease(ctx); err != nil {
		t.Fatalf("force-with-lease: %v", err)
	}
	remote := strings.TrimSpace(runGit(t, repo, "ls-remote", "origin", "refs/heads/feature"))
	if fields := strings.Fields(remote); len(fields) == 0 || fields[0] != second {
		t.Fatalf("remote = %q, esperado %s", remote, second)
	}
	commits, err := wt.LogOneline(ctx, base, second, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 1 || !strings.Contains(commits[0], "two") {
		t.Fatalf("commits = %+v", commits)
	}
	limited, err := wt.LogOneline(ctx, base, second, 0)
	if err != nil || len(limited) != 1 {
		t.Fatalf("limited = %+v err=%v", limited, err)
	}
}

func TestCommitMergeIncludesNonConflictChanges(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	wt, err := Create(ctx, repo, t.TempDir(), "run-commit-merge", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "README.md"), []byte("branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(ctx, "branch"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "main")

	conflicts, err := wt.Merge(ctx, "main")
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if len(conflicts) != 1 || conflicts[0] != "README.md" {
		t.Fatalf("conflicts = %+v", conflicts)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "README.md"), []byte("resolved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "extra.txt"), []byte("extra-content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wt.Add(ctx, "README.md"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := wt.CommitMerge(ctx); err != nil {
		t.Fatalf("CommitMerge: %v", err)
	}

	if got := runGit(t, wt.Path, "show", "HEAD:extra.txt"); got != "extra-content\n" {
		t.Fatalf("HEAD:extra.txt = %q", got)
	}
	if got := runGit(t, wt.Path, "show", "HEAD:README.md"); got != "resolved\n" {
		t.Fatalf("HEAD:README.md = %q", got)
	}
	tree := runGit(t, wt.Path, "ls-tree", "-r", "--name-only", "HEAD")
	for _, name := range []string{"extra.txt", "README.md"} {
		if !strings.Contains(tree, name) {
			t.Fatalf("tree não contém %s:\n%s", name, tree)
		}
	}
	status, err := wt.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(status) != "" {
		t.Fatalf("status = %q, esperado limpo", status)
	}
}

func TestRequireCleanDetectsDirtyWorktree(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	wt, err := Create(ctx, repo, t.TempDir(), "run-require-clean", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.RequireClean(ctx); err != nil {
		t.Fatalf("worktree limpa: %v", err)
	}

	if err := os.WriteFile(filepath.Join(wt.Path, "extra.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = wt.RequireClean(ctx)
	if err == nil {
		t.Fatal("untracked deveria ser detectado")
	}
	if !strings.Contains(err.Error(), "extra.txt") || !strings.Contains(err.Error(), "alterações não commitadas") {
		t.Fatalf("erro = %v", err)
	}

	if err := os.Remove(filepath.Join(wt.Path, "extra.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wt.Path, ".aiw-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, ".aiw-run", "probe.md"), []byte("probe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wt.RequireClean(ctx); err != nil {
		t.Fatalf(".aiw-run/ não deveria contar como sujeira: %v", err)
	}

	if err := os.WriteFile(filepath.Join(wt.Path, "README.md"), []byte("modified\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = wt.RequireClean(ctx)
	if err == nil || !strings.Contains(err.Error(), "README.md") {
		t.Fatalf("erro = %v, esperado conter README.md", err)
	}
}

func newBareRemote(t *testing.T) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "remote.git")
	runGit(t, t.TempDir(), "init", "--bare", remote)
	return remote
}

func setRemoteHead(t *testing.T, repo, remote, branch string) {
	t.Helper()
	sha := strings.TrimSpace(runGit(t, repo, "rev-parse", branch))
	runGit(t, repo, "update-ref", "refs/remotes/"+remote+"/"+branch, sha)
	runGit(t, repo, "symbolic-ref", "refs/remotes/"+remote+"/HEAD", "refs/remotes/"+remote+"/"+branch)
}

func TestRemoteURLReadsConfig(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	remote := newBareRemote(t)
	runGit(t, repo, "remote", "add", "upstream", remote)

	url, ok, err := RemoteURL(ctx, repo, "upstream")
	if err != nil || !ok || url != remote {
		t.Fatalf("RemoteURL = %q, %v, %v", url, ok, err)
	}
}

func TestRemoteURLMissing(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	url, ok, err := RemoteURL(ctx, repo, "upstream")
	if err != nil || ok || url != "" {
		t.Fatalf("RemoteURL = %q, %v, %v", url, ok, err)
	}
}

func TestRemoteURLNone(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	for _, name := range []string{"", "none", "None", " NONE "} {
		url, ok, err := RemoteURL(ctx, repo, name)
		if err != nil || ok || url != "" {
			t.Fatalf("RemoteURL(%q) = %q, %v, %v", name, url, ok, err)
		}
	}
}

func TestDefaultBranchUpstream(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	runGit(t, repo, "checkout", "-b", "trunk")
	setRemoteHead(t, repo, "upstream", "trunk")

	if got := DefaultBranch(ctx, repo, "upstream"); got != "trunk" {
		t.Fatalf("DefaultBranch = %q, esperado trunk", got)
	}
}

func TestDefaultBranchEmptyRemoteIgnoresOrigin(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	runGit(t, repo, "checkout", "-b", "trunk")
	setRemoteHead(t, repo, "origin", "trunk")
	runGit(t, repo, "checkout", "main")

	if got := DefaultBranch(ctx, repo, ""); got != "main" {
		t.Fatalf("DefaultBranch = %q, esperado main", got)
	}
}

func TestDefaultBranchNoneRemoteIgnoresOrigin(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	runGit(t, repo, "checkout", "-b", "trunk")
	setRemoteHead(t, repo, "origin", "trunk")
	runGit(t, repo, "checkout", "main")

	for _, remote := range []string{"none", "None", " NONE "} {
		if got := DefaultBranch(ctx, repo, remote); got != "main" {
			t.Fatalf("DefaultBranch(%q) = %q, esperado main", remote, got)
		}
	}
}

func TestCreateUsesBase(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	runGit(t, repo, "checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(repo, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "feature")
	runGit(t, repo, "checkout", "main")
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "main")
	mainSHA := strings.TrimSpace(runGit(t, repo, "rev-parse", "main"))
	runGit(t, repo, "checkout", "feature")

	wt, err := Create(ctx, repo, t.TempDir(), "run-base", "main")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if wt.BaseCommit != mainSHA {
		t.Fatalf("BaseCommit = %q, esperado %q", wt.BaseCommit, mainSHA)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "base.txt")); err != nil {
		t.Fatalf("worktree não partiu de main: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "feature.txt")); !os.IsNotExist(err) {
		t.Fatalf("worktree não deveria conter feature.txt: %v", err)
	}
	if branch := strings.TrimSpace(runGit(t, repo, "rev-parse", "--abbrev-ref", "HEAD")); branch != "feature" {
		t.Fatalf("HEAD do repo principal = %q, esperado feature", branch)
	}
}

func TestCreateInvalidBase(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	dataDir := t.TempDir()
	if _, err := Create(ctx, repo, dataDir, "run-invalid-base", "does-not-exist"); err == nil {
		t.Fatal("Create com base inválida deveria falhar")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "worktrees", "run-invalid-base")); !os.IsNotExist(err) {
		t.Fatalf("worktree não deveria ser criada: %v", err)
	}
}

func TestPushUsesRemote(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	remote := newBareRemote(t)
	runGit(t, repo, "remote", "add", "upstream", remote)
	wt, err := Create(ctx, repo, t.TempDir(), "run-push", "")
	if err != nil {
		t.Fatal(err)
	}
	wt.Remote = "upstream"
	if err := wt.Push(ctx); err != nil {
		t.Fatalf("Push: %v", err)
	}
	head, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	remoteSHA, err := RemoteBranchSHA(ctx, repo, "upstream", wt.Branch)
	if err != nil || remoteSHA != head {
		t.Fatalf("remote = %q, esperado %q (%v)", remoteSHA, head, err)
	}
}

func TestPushForceWithLeaseUsesRemote(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	remote := newBareRemote(t)
	runGit(t, repo, "remote", "add", "upstream", remote)
	wt, err := Create(ctx, repo, t.TempDir(), "run-push-lease", "")
	if err != nil {
		t.Fatal(err)
	}
	wt.Remote = "upstream"
	if err := wt.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "one.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt.Path, "add", "-A")
	runGit(t, wt.Path, "commit", "-m", "one")
	first, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "one.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt.Path, "add", "-A")
	runGit(t, wt.Path, "commit", "--amend", "-m", "two")
	second, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("amend não reescreveu o commit")
	}
	if err := wt.PushForceWithLease(ctx); err != nil {
		t.Fatalf("PushForceWithLease: %v", err)
	}
	remoteSHA, err := RemoteBranchSHA(ctx, repo, "upstream", wt.Branch)
	if err != nil || remoteSHA != second {
		t.Fatalf("remote = %q, esperado %q (%v)", remoteSHA, second, err)
	}
}

func TestPushBranchUpstream(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	remote := newBareRemote(t)
	runGit(t, repo, "remote", "add", "upstream", remote)
	if err := PushBranch(ctx, repo, "upstream", "main"); err != nil {
		t.Fatalf("PushBranch: %v", err)
	}
	head := strings.TrimSpace(runGit(t, repo, "rev-parse", "main"))
	remoteSHA, err := RemoteBranchSHA(ctx, repo, "upstream", "main")
	if err != nil || remoteSHA != head {
		t.Fatalf("remote = %q, esperado %q (%v)", remoteSHA, head, err)
	}
}

func TestRemoteBranchSHAUpstream(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	remote := newBareRemote(t)
	runGit(t, repo, "remote", "add", "upstream", remote)
	if _, err := RemoteBranchSHA(ctx, repo, "upstream", "main"); err != nil {
		t.Fatalf("RemoteBranchSHA sem branch publicada: %v", err)
	}
	if err := PushBranch(ctx, repo, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(runGit(t, repo, "rev-parse", "main"))
	got, err := RemoteBranchSHA(ctx, repo, "upstream", "main")
	if err != nil || got != head {
		t.Fatalf("RemoteBranchSHA = %q, esperado %q (%v)", got, head, err)
	}
}

func TestRemoteHeadUpstream(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	remote := newBareRemote(t)
	runGit(t, repo, "remote", "add", "upstream", remote)
	if err := PushBranch(ctx, repo, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	wt := &Worktree{Repo: repo, Path: repo, Branch: "main", Remote: "upstream"}
	head, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := wt.RemoteHead(ctx, "upstream", "main")
	if err != nil || got != head {
		t.Fatalf("RemoteHead = %q, esperado %q (%v)", got, head, err)
	}
}

func TestSyncBaseUpstream(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	remote := newBareRemote(t)
	runGit(t, repo, "remote", "add", "upstream", remote)
	runGit(t, repo, "push", "-u", "upstream", "main")
	wt, err := Create(ctx, repo, t.TempDir(), "run-sync-upstream", "")
	if err != nil {
		t.Fatal(err)
	}
	wt.Remote = "upstream"
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "main advance")
	runGit(t, repo, "push", "upstream", "main")

	result, err := wt.SyncBase(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Merged || result.NewBase == "" {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "base.txt")); err != nil {
		t.Fatalf("base do upstream não foi trazida: %v", err)
	}
}

func TestSyncBaseEmptyRemoteDoesNotFetch(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	remote := newBareRemote(t)
	runGit(t, repo, "remote", "add", "origin", remote)
	runGit(t, repo, "push", "-u", "origin", "main")
	wt, err := Create(ctx, repo, t.TempDir(), "run-sync-local", "")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "checkout", "-b", "advance")
	if err := os.WriteFile(filepath.Join(repo, "advanced.txt"), []byte("advanced\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "advance")
	runGit(t, repo, "push", "origin", "advance:main")
	runGit(t, repo, "checkout", "main")

	result, err := wt.SyncBase(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if result.Merged {
		t.Fatalf("sync local não deveria mergear: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "advanced.txt")); !os.IsNotExist(err) {
		t.Fatalf("sync local não deveria buscar do origin: %v", err)
	}
}
