package worktree

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSplitRunBranch(t *testing.T) {
	cases := []struct {
		branch string
		id     string
		ok     bool
	}{
		{"fix/x", "x", true},
		{"hotfix/x", "x", true},
		{"feature/foo", "foo", true},
		{"aiw/x", "x", true},
		{"aiw/", "", false},
		{"a/b/c", "", false},
		{"AIW/x", "", false},
		{"fix//x", "", false},
		{"fix/..", "", false},
		{"fix/ x", "", false},
	}
	for _, tc := range cases {
		id, ok := SplitRunBranch(tc.branch)
		if ok != tc.ok || id != tc.id {
			t.Fatalf("SplitRunBranch(%q) = (%q, %v), esperado (%q, %v)", tc.branch, id, ok, tc.id, tc.ok)
		}
	}
}

func TestIsRunBranchForID(t *testing.T) {
	if !IsRunBranchForID("fix/123", "123") {
		t.Fatal("fix/123 deveria casar com 123")
	}
	if IsRunBranchForID("fix/123", "124") {
		t.Fatal("fix/123 não deveria casar com 124")
	}
	if IsRunBranchForID("feat/123", "123") == false {
		t.Fatal("feat/123 deveria casar com 123")
	}
}

func TestBranchForRun(t *testing.T) {
	cases := []struct {
		title  string
		prefix string
		want   string
	}{
		{"fix(escopo): corrige", "type", "fix/run-1"},
		{"hotfix: corrige", "type", "hotfix/run-1"},
		{"feat(api)!: adiciona", "type", "feat/run-1"},
		{"feat!: adiciona", "type", "feat/run-1"},
		{"Delivery: adiciona", "type", "aiw/run-1"},
		{"FEAT: adiciona", "type", "aiw/run-1"},
		{"fix (escopo): corrige", "type", "aiw/run-1"},
		{"fix: corrige", "aiw", "aiw/run-1"},
	}
	for _, tc := range cases {
		if got := BranchForRun(tc.prefix, "run-1", tc.title); got != tc.want {
			t.Fatalf("BranchForRun(%q, %q) = %q, esperado %q", tc.prefix, tc.title, got, tc.want)
		}
	}
}

func TestCreateWithBranch(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	writeFile(t, filepath.Join(repo, "README.md"), "# demo\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "initial")

	dataDir := t.TempDir()
	wt, err := CreateWithBranch(context.Background(), repo, dataDir, "run-42", "", "fix/run-42")
	if err != nil {
		t.Fatal(err)
	}
	if wt.Branch != "fix/run-42" {
		t.Fatalf("branch = %q", wt.Branch)
	}
	if wt.Path != filepath.Join(dataDir, "worktrees", "run-42") {
		t.Fatalf("path = %q", wt.Path)
	}
	head, err := wt.HeadBranch(context.Background())
	if err != nil || head != "fix/run-42" {
		t.Fatalf("HeadBranch = %q, %v", head, err)
	}

	def, err := Create(context.Background(), repo, t.TempDir(), "run-43", "")
	if err != nil {
		t.Fatal(err)
	}
	if def.Branch != "aiw/run-43" {
		t.Fatalf("branch default = %q", def.Branch)
	}
}

func TestRenameBranch(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	writeFile(t, filepath.Join(repo, "README.md"), "# demo\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "initial")
	wt, err := CreateWithBranch(context.Background(), repo, t.TempDir(), "run-44", "", "aiw/run-44")
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.RenameBranch(context.Background(), "hotfix/run-44"); err != nil {
		t.Fatal(err)
	}
	if wt.Branch != "hotfix/run-44" {
		t.Fatalf("campo branch = %q", wt.Branch)
	}
	head, err := wt.HeadBranch(context.Background())
	if err != nil || head != "hotfix/run-44" {
		t.Fatalf("HeadBranch = %q, %v", head, err)
	}
	if !IsRunBranchForID(wt.Branch, "run-44") {
		t.Fatalf("branch renomeada não reconhecida: %q", wt.Branch)
	}
}

func TestHeadBranchDetached(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	writeFile(t, filepath.Join(repo, "README.md"), "# demo\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "initial")
	wt, err := CreateWithBranch(context.Background(), repo, t.TempDir(), "run-45", "", "aiw/run-45")
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.TrimSpace(runGit(t, wt.Path, "rev-parse", "HEAD"))
	runGit(t, wt.Path, "checkout", "--detach", sha)
	if _, err := wt.HeadBranch(context.Background()); err != ErrDetachedHead {
		t.Fatalf("HeadBranch = %v, esperado ErrDetachedHead", err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
