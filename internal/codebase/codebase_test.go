package codebase

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/worktree"
)

func runGitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func newGitRepo(t *testing.T) string {
	t.Helper()
	return newGitRepoAt(t, t.TempDir(), "main")
}

func newGitRepoAt(t *testing.T, dir, branch string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitT(t, dir, "init", "-b", branch)
	runGitT(t, dir, "config", "user.email", "test@example.com")
	runGitT(t, dir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, dir, "add", "-A")
	runGitT(t, dir, "commit", "-m", "initial")
	return dir
}

func addGitRemote(t *testing.T, repo, name, url string) {
	t.Helper()
	runGitT(t, repo, "remote", "add", name, url)
}

func newBareRemote(t *testing.T) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "remote.git")
	runGitT(t, t.TempDir(), "init", "--bare", remote)
	return remote
}

func testConfig(root, path, remote, branch string) *config.Config {
	return &config.Config{
		Root:     root,
		Codebase: config.CodebaseConfig{Path: path, Remote: remote, Branch: branch},
	}
}

func resolveOK(t *testing.T, cfg *config.Config, task *source.Task, override string) Resolved {
	t.Helper()
	resolved, err := Resolve(context.Background(), cfg, task, override)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return resolved
}

// canonicalTestPath resolve symlinks para comparar caminhos físicos: o Git
// devolve o top-level canônico (no macOS, /var é symlink para /private/var),
// enquanto t.TempDir preserva o caminho configurado.
func canonicalTestPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", path, err)
	}
	return resolved
}

func TestResolvePrecedence(t *testing.T) {
	root := newGitRepoAt(t, t.TempDir(), "main")
	demo := newGitRepoAt(t, filepath.Join(root, "demo"), "main")
	override := newGitRepoAt(t, filepath.Join(root, "override"), "main")

	tests := []struct {
		name     string
		cfg      *config.Config
		override string
		want     string
	}{
		{
			name: "codebase.path relativo",
			cfg:  testConfig(root, "demo", "", ""),
			want: demo,
		},
		{
			name: "codebase.path absoluto",
			cfg:  testConfig(root, demo, "", ""),
			want: demo,
		},
		{
			name: "fallback root sem codebase.path",
			cfg:  testConfig(root, "", "", ""),
			want: root,
		},
		{
			name:     "override absoluto vence codebase.path",
			cfg:      testConfig(root, "demo", "", ""),
			override: override,
			want:     override,
		},
		{
			name:     "override relativo resolve contra root",
			cfg:      testConfig(root, "demo", "", ""),
			override: "override",
			want:     override,
		},
		{
			name:     "override vence mesmo sem codebase.path",
			cfg:      testConfig(root, "", "", ""),
			override: override,
			want:     override,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resolved := resolveOK(t, test.cfg, nil, test.override)
			if resolved.Path != test.want {
				t.Fatalf("Path = %q, esperado %q", resolved.Path, test.want)
			}
			if resolved.Branch != "main" {
				t.Fatalf("Branch = %q", resolved.Branch)
			}
			if resolved.Provider != ProviderLocal || resolved.Remote != "" {
				t.Fatalf("provider/remote = %q/%q", resolved.Provider, resolved.Remote)
			}
			if resolved.BaseCommit == "" {
				t.Fatal("BaseCommit vazio")
			}
		})
	}
}

func TestResolveOverrideIgnoresRepoHintAndLabels(t *testing.T) {
	root := t.TempDir()
	newGitRepoAt(t, filepath.Join(root, "demo"), "main")
	override := newGitRepoAt(t, filepath.Join(root, "override"), "main")
	cfg := testConfig(root, "demo", "", "")
	cfg.Workspace.RepoMap = map[string]string{"app": "./mapped"}
	task := &source.Task{RepoHint: "./mapped", Labels: []string{"repo:app"}}

	resolved := resolveOK(t, cfg, task, override)
	if resolved.Path != override {
		t.Fatalf("Path = %q, esperado %q", resolved.Path, override)
	}
	if len(resolved.Warnings) != 2 {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
	for _, warning := range resolved.Warnings {
		if !strings.Contains(warning, "Task.RepoHint") && !strings.Contains(warning, "workspace.repo_map") {
			t.Fatalf("warning inesperado (override não deve avisar): %q", warning)
		}
	}
}

func TestResolveRejectsMissingPath(t *testing.T) {
	root := t.TempDir()
	_, err := Resolve(context.Background(), testConfig(root, "missing", "", ""), nil, "")
	if err == nil || !strings.Contains(err.Error(), "não existe") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveRejectsFile(t *testing.T) {
	root := newGitRepo(t)
	file := filepath.Join(root, "file.txt")
	if err := os.WriteFile(file, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Resolve(context.Background(), testConfig(root, file, "", ""), nil, "")
	if err == nil || !strings.Contains(err.Error(), "não é um diretório") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveRejectsNonGit(t *testing.T) {
	root := t.TempDir()
	_, err := Resolve(context.Background(), testConfig(root, "", "", ""), nil, "")
	if err == nil || !strings.Contains(err.Error(), "não é um repositório git") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveBranchConfiguredMissing(t *testing.T) {
	repo := newGitRepo(t)
	_, err := Resolve(context.Background(), testConfig(repo, "", "", "release"), nil, "")
	if err == nil || !strings.Contains(err.Error(), `codebase.branch "release" não existe`) {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveDefaultBranchDetected(t *testing.T) {
	repo := newGitRepoAt(t, filepath.Join(t.TempDir(), "trunk-repo"), "trunk")
	resolved := resolveOK(t, testConfig(repo, "", "", ""), nil, "")
	if resolved.Branch != "trunk" {
		t.Fatalf("Branch = %q", resolved.Branch)
	}
}

func TestResolveBaseRefPrefersRemote(t *testing.T) {
	repo := newGitRepo(t)
	remote := newBareRemote(t)
	addGitRemote(t, repo, "origin", remote)
	runGitT(t, repo, "push", "-u", "origin", "main")
	runGitT(t, repo, "fetch", "origin")
	runGitT(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	remoteSHA := strings.TrimSpace(runGitT(t, repo, "rev-parse", "refs/remotes/origin/main"))

	if err := os.WriteFile(filepath.Join(repo, "local.txt"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, repo, "add", "-A")
	runGitT(t, repo, "commit", "-m", "local ahead")
	localSHA := strings.TrimSpace(runGitT(t, repo, "rev-parse", "main"))
	if localSHA == remoteSHA {
		t.Fatal("fixture não divergiu local/remoto")
	}

	resolved := resolveOK(t, testConfig(repo, "", "origin", ""), nil, "")
	if resolved.BaseRef != "refs/remotes/origin/main" {
		t.Fatalf("BaseRef = %q", resolved.BaseRef)
	}
	if resolved.BaseCommit != remoteSHA {
		t.Fatalf("BaseCommit = %q, esperado %q", resolved.BaseCommit, remoteSHA)
	}
}

func TestResolveBaseRefFallsBackToLocal(t *testing.T) {
	repo := newGitRepo(t)
	remote := newBareRemote(t)
	addGitRemote(t, repo, "origin", remote)
	localSHA := strings.TrimSpace(runGitT(t, repo, "rev-parse", "main"))

	resolved := resolveOK(t, testConfig(repo, "", "origin", ""), nil, "")
	if resolved.BaseRef != "main" {
		t.Fatalf("BaseRef = %q", resolved.BaseRef)
	}
	if resolved.BaseCommit != localSHA {
		t.Fatalf("BaseCommit = %q, esperado %q", resolved.BaseCommit, localSHA)
	}
}

func TestResolveKeepsSubdirectoryPath(t *testing.T) {
	ctx := context.Background()
	repo := newGitRepo(t)
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "file.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, repo, "add", "-A")
	runGitT(t, repo, "commit", "-m", "sub")

	resolved := resolveOK(t, testConfig(repo, "sub", "", ""), nil, "")
	if resolved.Path != sub {
		t.Fatalf("Path = %q, esperado %q", resolved.Path, sub)
	}
	wt, err := worktree.Create(ctx, resolved.Path, t.TempDir(), "run-sub", resolved.BaseRef)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got, want := canonicalTestPath(t, wt.Repo), canonicalTestPath(t, repo); got != want {
		t.Fatalf("Repo = %q, esperado top-level %q", wt.Repo, repo)
	}
}

func TestProviderGitHubHTTPS(t *testing.T) {
	assertProvider(t, "https://github.com/owner/repo.git", ProviderGitHub)
}

func TestProviderGitHubScp(t *testing.T) {
	assertProvider(t, "git@github.com:owner/repo.git", ProviderGitHub)
}

func TestProviderGitHubSSH(t *testing.T) {
	assertProvider(t, "ssh://git@github.com/owner/repo.git", ProviderGitHub)
}

func TestProviderHostCaseInsensitive(t *testing.T) {
	assertProvider(t, "https://GitHub.com/owner/repo.git", ProviderGitHub)
}

func TestProviderGitLabUnsupported(t *testing.T) {
	resolved := assertProvider(t, "https://gitlab.com/owner/repo.git", ProviderUnsupported)
	if !hasWarning(resolved.Warnings, "não suportado") {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestProviderFileURLUnsupported(t *testing.T) {
	assertProvider(t, "file:///tmp/remote.git", ProviderUnsupported)
}

func TestProviderLocalPathUnsupported(t *testing.T) {
	assertProvider(t, "/tmp/remote.git", ProviderUnsupported)
}

func TestProviderNoRemote(t *testing.T) {
	repo := newGitRepo(t)
	resolved := resolveOK(t, testConfig(repo, "", "", ""), nil, "")
	if resolved.Provider != ProviderLocal || resolved.Remote != "" {
		t.Fatalf("provider/remote = %q/%q", resolved.Provider, resolved.Remote)
	}
	if len(resolved.Warnings) != 0 {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestProviderNone(t *testing.T) {
	repo := newGitRepo(t)
	resolved := resolveOK(t, testConfig(repo, "", "none", ""), nil, "")
	if resolved.Provider != ProviderLocal || resolved.Remote != "" {
		t.Fatalf("provider/remote = %q/%q", resolved.Provider, resolved.Remote)
	}
	if len(resolved.Warnings) != 0 {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestProviderUnreachableRemoteNoNetwork(t *testing.T) {
	repo := newGitRepo(t)
	addGitRemote(t, repo, "origin", "https://192.0.2.1/owner/repo.git")
	start := time.Now()
	resolved := resolveOK(t, testConfig(repo, "", "origin", ""), nil, "")
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("resolução demorou %s; deveria ser local", elapsed)
	}
	if resolved.Provider != ProviderUnsupported {
		t.Fatalf("Provider = %q", resolved.Provider)
	}
}

func TestRemoteMissing(t *testing.T) {
	repo := newGitRepo(t)
	resolved := resolveOK(t, testConfig(repo, "", "origin", ""), nil, "")
	if resolved.Remote != "" || resolved.Provider != ProviderLocal {
		t.Fatalf("remote/provider = %q/%q", resolved.Remote, resolved.Provider)
	}
	want := `codebase.remote "origin" não existe no repositório; usando entrega local`
	if !hasWarning(resolved.Warnings, want) {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestWarningsRepoHintDiverges(t *testing.T) {
	root := t.TempDir()
	repo := newGitRepoAt(t, filepath.Join(root, "demo"), "main")
	newGitRepoAt(t, filepath.Join(root, "other"), "main")
	task := &source.Task{RepoHint: "./other"}
	resolved := resolveOK(t, testConfig(root, "demo", "", ""), task, "")
	if resolved.Path != repo {
		t.Fatalf("Path = %q", resolved.Path)
	}
	if !hasWarning(resolved.Warnings, "Task.RepoHint") || !hasWarning(resolved.Warnings, "ignorado") {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestWarningsLabelDiverges(t *testing.T) {
	root := t.TempDir()
	newGitRepoAt(t, filepath.Join(root, "demo"), "main")
	newGitRepoAt(t, filepath.Join(root, "other"), "main")
	cfg := testConfig(root, "demo", "", "")
	cfg.Workspace.RepoMap = map[string]string{"app": "./other"}
	task := &source.Task{Labels: []string{"repo:app"}}

	resolved := resolveOK(t, cfg, task, "")
	if !hasWarning(resolved.Warnings, `label "repo:app" aponta para "./other"`) {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestWarningsRepoMapDeduplicates(t *testing.T) {
	root := t.TempDir()
	newGitRepoAt(t, filepath.Join(root, "demo"), "main")
	newGitRepoAt(t, filepath.Join(root, "other"), "main")
	cfg := testConfig(root, "demo", "", "")
	cfg.Workspace.RepoMap = map[string]string{"app": "./other"}
	task := &source.Task{Labels: []string{"repo:app", "repo:app"}}

	resolved := resolveOK(t, cfg, task, "")
	if len(resolved.Warnings) != 1 {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestWarningsCleanPaths(t *testing.T) {
	root := t.TempDir()
	newGitRepoAt(t, filepath.Join(root, "demo"), "main")
	cfg := testConfig(root, "demo", "", "")
	cfg.Workspace.RepoMap = map[string]string{"app": "./demo/."}
	task := &source.Task{RepoHint: "./demo/../demo", Labels: []string{"repo:app"}}

	resolved := resolveOK(t, cfg, task, "")
	if len(resolved.Warnings) != 0 {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestWarningsMultipleLabels(t *testing.T) {
	root := t.TempDir()
	newGitRepoAt(t, filepath.Join(root, "demo"), "main")
	newGitRepoAt(t, filepath.Join(root, "other1"), "main")
	newGitRepoAt(t, filepath.Join(root, "other2"), "main")
	cfg := testConfig(root, "demo", "", "")
	cfg.Workspace.RepoMap = map[string]string{"app": "./other1", "api": "./other2"}
	task := &source.Task{Labels: []string{"repo:app", "repo:api"}}

	resolved := resolveOK(t, cfg, task, "")
	if len(resolved.Warnings) != 2 {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestWarningsLabelWithoutRepoMap(t *testing.T) {
	root := t.TempDir()
	newGitRepoAt(t, filepath.Join(root, "demo"), "main")
	cfg := testConfig(root, "demo", "", "")
	task := &source.Task{Labels: []string{"repo:unknown"}}

	resolved := resolveOK(t, cfg, task, "")
	if len(resolved.Warnings) != 0 {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestWarningsRepoMapExactKey(t *testing.T) {
	root := t.TempDir()
	newGitRepoAt(t, filepath.Join(root, "demo"), "main")
	newGitRepoAt(t, filepath.Join(root, "other"), "main")
	cfg := testConfig(root, "demo", "", "")
	cfg.Workspace.RepoMap = map[string]string{"APP": "./other"}
	task := &source.Task{Labels: []string{"repo:app"}}

	resolved := resolveOK(t, cfg, task, "")
	if len(resolved.Warnings) != 0 {
		t.Fatalf("Warnings = %v", resolved.Warnings)
	}
}

func TestResolveEmptyPath(t *testing.T) {
	cfg := &config.Config{Root: ""}
	_, err := Resolve(context.Background(), cfg, nil, "")
	if err == nil || !strings.Contains(err.Error(), "codebase não resolvido") {
		t.Fatalf("err = %v", err)
	}
}

func TestSelectPathNilConfig(t *testing.T) {
	if got := SelectPath(nil, "x"); got != "" {
		t.Fatalf("SelectPath(nil) = %q", got)
	}
}

func assertProvider(t *testing.T, url, want string) Resolved {
	t.Helper()
	repo := newGitRepo(t)
	addGitRemote(t, repo, "origin", url)
	resolved := resolveOK(t, testConfig(repo, "", "origin", ""), nil, "")
	if resolved.Provider != want {
		t.Fatalf("Provider(%q) = %q, esperado %q (warnings=%v)", url, resolved.Provider, want, resolved.Warnings)
	}
	return resolved
}

func hasWarning(warnings []string, fragment string) bool {
	for _, warning := range warnings {
		if strings.Contains(warning, fragment) {
			return true
		}
	}
	return false
}

func TestExternalReviewMode(t *testing.T) {
	cases := map[string]string{
		"":         "ignore",
		"ignore":   "ignore",
		"consume":  "consume",
		" require": "require",
		"REQUIRE":  "require",
		"outro":    "ignore",
	}
	for value, want := range cases {
		cfg := &config.Config{Delivery: config.DeliveryConfig{ExternalReview: value}}
		if got := ExternalReviewMode(cfg); got != want {
			t.Fatalf("ExternalReviewMode(%q) = %q, esperado %q", value, got, want)
		}
	}
	if got := ExternalReviewMode(nil); got != "ignore" {
		t.Fatalf("ExternalReviewMode(nil) = %q", got)
	}
}

func TestValidateExternalReviewMode(t *testing.T) {
	cases := []struct {
		mode     string
		provider string
		wantErr  bool
	}{
		{mode: "ignore", provider: ProviderLocal},
		{mode: "", provider: ProviderLocal},
		{mode: "consume", provider: ProviderGitHub},
		{mode: "require", provider: "GITHUB"},
		{mode: "consume", provider: ProviderLocal, wantErr: true},
		{mode: "require", provider: ProviderUnsupported, wantErr: true},
		{mode: "consume", provider: "", wantErr: true},
	}
	for _, tc := range cases {
		cfg := &config.Config{Delivery: config.DeliveryConfig{ExternalReview: tc.mode}}
		err := ValidateExternalReviewMode(cfg, tc.provider)
		if !tc.wantErr {
			if err != nil {
				t.Fatalf("%s/%q: erro inesperado: %v", tc.mode, tc.provider, err)
			}
			continue
		}
		var externalErr *ExternalReviewError
		if !errors.As(err, &externalErr) {
			t.Fatalf("%s/%q: err = %v (%T); esperado *ExternalReviewError", tc.mode, tc.provider, err, err)
		}
		for _, fragment := range []string{"delivery.external_review", externalErr.Mode, "provider=" + tc.provider, "codebase.remote", "external_review: ignore"} {
			if fragment == "provider=" {
				continue
			}
			if !strings.Contains(err.Error(), fragment) {
				t.Fatalf("mensagem sem %q: %v", fragment, err)
			}
		}
	}
}

func TestResolveExternalReviewRequiresGitHubProvider(t *testing.T) {
	localRepo := newGitRepo(t)

	unsupportedRepo := newGitRepo(t)
	addGitRemote(t, unsupportedRepo, "origin", "https://gitlab.com/owner/repo.git")

	githubRepo := newGitRepo(t)
	addGitRemote(t, githubRepo, "origin", "https://github.com/owner/repo.git")

	cases := []struct {
		name     string
		repo     string
		remote   string
		mode     string
		wantErr  bool
		provider string
	}{
		{name: "local consume", repo: localRepo, mode: "consume", wantErr: true, provider: ProviderLocal},
		{name: "local require", repo: localRepo, mode: "require", wantErr: true, provider: ProviderLocal},
		{name: "unsupported consume", repo: unsupportedRepo, remote: "origin", mode: "consume", wantErr: true, provider: ProviderUnsupported},
		{name: "github consume", repo: githubRepo, remote: "origin", mode: "consume", provider: ProviderGitHub},
		{name: "github require", repo: githubRepo, remote: "origin", mode: "require", provider: ProviderGitHub},
		{name: "ignore local", repo: localRepo, mode: "ignore", provider: ProviderLocal},
		{name: "empty local", repo: localRepo, mode: "", provider: ProviderLocal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t.TempDir(), tc.repo, tc.remote, "")
			cfg.Delivery.ExternalReview = tc.mode
			resolved, err := Resolve(context.Background(), cfg, nil, "")
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("Resolve: %v", err)
				}
				if resolved.Provider != tc.provider {
					t.Fatalf("provider = %q, esperado %q", resolved.Provider, tc.provider)
				}
				return
			}
			var externalErr *ExternalReviewError
			if !errors.As(err, &externalErr) {
				t.Fatalf("err = %v (%T); esperado *ExternalReviewError", err, err)
			}
			for _, fragment := range []string{"delivery.external_review", strings.ToLower(tc.mode), tc.provider, "codebase.remote"} {
				if !strings.Contains(err.Error(), fragment) {
					t.Fatalf("mensagem sem %q: %v", fragment, err)
				}
			}
		})
	}
}
