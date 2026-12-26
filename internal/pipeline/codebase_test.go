package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

func addBareRemote(t *testing.T, repo, name string) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), name+".git")
	runTestGit(t, repo, "init", "--bare", remote)
	runTestGit(t, repo, "remote", "add", name, remote)
	runTestGit(t, repo, "push", "-u", name, "main")
	runTestGit(t, repo, "fetch", name)
	runTestGit(t, repo, "symbolic-ref", "refs/remotes/"+name+"/HEAD", "refs/remotes/"+name+"/main")
	return remote
}

func addRejectingRemote(t *testing.T, repo, name string) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), name+".git")
	runTestGit(t, repo, "init", "--bare", remote)
	hook := filepath.Join(remote, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "remote", "add", name, remote)
	return remote
}

// addGitHubRemoteMappedToBare cria um bare local e faz o remote GitHub
// apontar para ele via url.<bare>.insteadOf: o push e o ls-remote nunca tocam a
// rede e codebase.Resolve continua detectando provider github pela URL.
func addGitHubRemoteMappedToBare(t *testing.T, repo, name string) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), name+".git")
	runTestGit(t, repo, "init", "--bare", bare)
	githubURL := "https://github.com/owner/repo.git"
	runTestGit(t, repo, "config", "url."+bare+".insteadOf", githubURL)
	runTestGit(t, repo, "remote", "add", name, githubURL)
	runTestGit(t, repo, "push", "-u", name, "main")
	runTestGit(t, repo, "fetch", name)
	runTestGit(t, repo, "remote", "set-head", name, "main")
	return bare
}

// addGitHubRejectingRemote monta o mesmo mapeamento GitHub->bare, publica a
// main inicial e então instala um pre-receive que rejeita pushes.
func addGitHubRejectingRemote(t *testing.T, repo, name string) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), name+".git")
	runTestGit(t, repo, "init", "--bare", bare)
	githubURL := "https://github.com/owner/repo.git"
	runTestGit(t, repo, "config", "url."+bare+".insteadOf", githubURL)
	runTestGit(t, repo, "remote", "add", name, githubURL)
	runTestGit(t, repo, "push", "-u", name, "main")
	hook := filepath.Join(bare, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "fetch", name)
	runTestGit(t, repo, "remote", "set-head", name, "main")
	return bare
}

func codebaseWarningsEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	var warnings []map[string]any
	for _, event := range readCIFixEvents(t, cfg.Root, runID) {
		if event["name"] == "codebase.warning" {
			warnings = append(warnings, event)
		}
	}
	return warnings
}

func TestRunPersistsCodebaseState(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: true\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "auto"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{})
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("Run = %+v, %v; esperado pausa no gate", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Repo != repo {
		t.Fatalf("Repo = %q, esperado %q", run.Repo, repo)
	}
	if run.BaseBranch != "main" {
		t.Fatalf("BaseBranch = %q", run.BaseBranch)
	}
	if want := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); run.BaseCommit != want {
		t.Fatalf("BaseCommit = %q, esperado %q", run.BaseCommit, want)
	}
	if run.CodebaseProvider != "local" {
		t.Fatalf("CodebaseProvider = %q", run.CodebaseProvider)
	}
	if run.CodebaseRemote != "" {
		t.Fatalf("CodebaseRemote = %q", run.CodebaseRemote)
	}
	if len(run.CodebaseWarnings) != 0 {
		t.Fatalf("CodebaseWarnings = %v", run.CodebaseWarnings)
	}
	for _, event := range readCIFixEvents(t, cfg.Root, res.RunID) {
		if name, _ := event["name"].(string); strings.HasPrefix(name, "base.fetch.") {
			t.Fatalf("evento inesperado sem remote: %s", name)
		}
	}
}

func TestRunRepoOverrideWinsOverCodebasePath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		override string
	}{
		{name: "absoluto"},
		{name: "relativo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
			override := filepath.Join(root, "override")
			runTestGit(t, root, "init", "-b", "main", override)
			runTestGit(t, override, "config", "user.email", "test@example.com")
			runTestGit(t, override, "config", "user.name", "Test")
			writeTestFile(t, filepath.Join(override, "override.txt"), "override\n")
			runTestGit(t, override, "add", "-A")
			runTestGit(t, override, "commit", "-m", "override initial")
			if tc.name == "relativo" {
				tc.override = "override"
			} else {
				tc.override = override
			}
			if task.RepoHint == "" {
				task.RepoHint = "./other"
			}
			wantBase := strings.TrimSpace(runTestGit(t, override, "rev-parse", "main"))
			cfg.Delivery.Merge = "auto"
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()

			res, err := p.Run(context.Background(), task, ref, tc.override, Options{AutoApprove: true})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			run, err := LoadRun(cfg, res.RunID)
			if err != nil {
				t.Fatal(err)
			}
			absOverride, err := filepath.Abs(override)
			if err != nil {
				t.Fatal(err)
			}
			if run.Repo != absOverride {
				t.Fatalf("Repo = %q, esperado %q", run.Repo, absOverride)
			}
			top := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "--path-format=absolute", "--git-common-dir"))
			if canonicalTestPath(t, top) != canonicalTestPath(t, filepath.Join(absOverride, ".git")) {
				t.Fatalf("git-common-dir da worktree = %q, esperado %q", top, filepath.Join(absOverride, ".git"))
			}
			if run.BaseCommit != wantBase {
				t.Fatalf("BaseCommit = %q, esperado %q", run.BaseCommit, wantBase)
			}
			if _, err := os.Stat(filepath.Join(run.Worktree, "override.txt")); err != nil {
				t.Fatalf("worktree não partiu do repo de override: %v", err)
			}
			found := false
			for _, warning := range run.CodebaseWarnings {
				if strings.Contains(warning, "Task.RepoHint") && strings.Contains(warning, "diverge do codebase") {
					found = true
				}
			}
			if !found {
				t.Fatalf("CodebaseWarnings = %v", run.CodebaseWarnings)
			}
		})
	}
}

func TestRunUsesCodebaseBase(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: true\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	runTestGit(t, repo, "checkout", "-b", "feature")
	writeTestFile(t, filepath.Join(repo, "feature.txt"), "feature\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "feature commit")
	runTestGit(t, repo, "checkout", "main")
	writeTestFile(t, filepath.Join(repo, "base.txt"), "base\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "main commit")
	runTestGit(t, repo, "checkout", "feature")

	cfg.Codebase.Branch = "main"
	cfg.Delivery.Merge = "auto"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{})
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("Run = %+v, %v; esperado pausa no gate", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.BaseBranch != "main" {
		t.Fatalf("BaseBranch = %q", run.BaseBranch)
	}
	if want := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); run.BaseCommit != want {
		t.Fatalf("BaseCommit = %q, esperado %q", run.BaseCommit, want)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, "base.txt")); err != nil {
		t.Fatalf("worktree não partiu de main: %v", err)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, "feature.txt")); !os.IsNotExist(err) {
		t.Fatalf("worktree deveria excluir conteúdo de feature: %v", err)
	}
	if branch := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "--abbrev-ref", "HEAD")); branch != "feature" {
		t.Fatalf("HEAD do repo principal = %q, esperado feature", branch)
	}
}

func TestRunEmitsCodebaseWarning(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: true\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	task.RepoHint = "./other"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{})
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("Run = %+v, %v; esperado pausa no gate", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.CodebaseWarnings) != 1 || !strings.Contains(run.CodebaseWarnings[0], "Task.RepoHint") {
		t.Fatalf("CodebaseWarnings = %v", run.CodebaseWarnings)
	}
	if events := codebaseWarningsEvents(t, cfg, res.RunID); len(events) != 1 {
		t.Fatalf("eventos codebase.warning = %+v", events)
	}
	if run.Repo != repo {
		t.Fatalf("Repo = %q", run.Repo)
	}
}

func TestResumeDoesNotReemitCodebaseWarning(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: true\n    plan: auto\n")
	task.RepoHint = "./other"
	cfg.Delivery.Merge = "auto"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{})
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("Run = %+v, %v; esperado pausa no gate", res, err)
	}
	if events := codebaseWarningsEvents(t, cfg, res.RunID); len(events) != 1 {
		t.Fatalf("eventos antes do resume = %+v", events)
	}
	if _, err := p.Resume(context.Background(), res.RunID, Options{AutoApprove: true}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if events := codebaseWarningsEvents(t, cfg, res.RunID); len(events) != 1 {
		t.Fatalf("resume duplicou codebase.warning: %+v", events)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.CodebaseWarnings) != 1 {
		t.Fatalf("CodebaseWarnings = %v", run.CodebaseWarnings)
	}
}

func TestResumeBackfillsCodebaseState(t *testing.T) {
	t.Parallel()
	root, cfg, _, _ := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	now := time.Now().UTC()
	run := &RunState{
		ID:        "run-old",
		Task:      source.Task{RepoHint: "./other"},
		Source:    "folder",
		Repo:      repo,
		Worktree:  filepath.Join(cfg.WorktreesDir(), "run-old"),
		Branch:    "aiw/run-old",
		Status:    "paused",
		Stage:     "spec",
		Gates:     map[string]string{"spec": "pending", "plan": "pending"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	dir := filepath.Join(cfg.RunsDir(), run.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveRun(run, dir); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	if err := p.ensureCodebaseState(context.Background(), run, dir); err != nil {
		t.Fatalf("ensureCodebaseState: %v", err)
	}
	reloaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.BaseBranch == "" || reloaded.CodebaseProvider == "" {
		t.Fatalf("campos não preenchidos: %+v", reloaded)
	}
	if events := codebaseWarningsEvents(t, cfg, run.ID); len(events) != 1 {
		t.Fatalf("eventos codebase.warning = %+v", events)
	}
	if err := p.ensureCodebaseState(context.Background(), reloaded, dir); err != nil {
		t.Fatalf("ensureCodebaseState (idempotente): %v", err)
	}
	if events := codebaseWarningsEvents(t, cfg, run.ID); len(events) != 1 {
		t.Fatalf("backfill reemitiu warning: %+v", events)
	}
}

func TestLocalModeWithoutRemote(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.Merge = "auto"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("status = %q", res.Status)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModeLocal {
		t.Fatalf("DeliveryMode = %q", run.DeliveryMode)
	}
	if run.CreatePR {
		t.Fatal("modo local não deveria espelhar CreatePR")
	}
	if run.PRURL != "" {
		t.Fatalf("modo local criou PR %q", run.PRURL)
	}
	if run.Delivery == nil || run.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	found := false
	for _, event := range readCIFixEvents(t, cfg.Root, res.RunID) {
		if event["name"] == "delivery.local_merged" {
			found = true
			if event["pushed"] != false {
				t.Fatalf("pushed = %v, esperado false", event["pushed"])
			}
		}
	}
	if !found {
		t.Fatal("evento delivery.local_merged ausente")
	}
	if head := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); head == "" {
		t.Fatal("main local não avançou")
	}
}

func TestLocalModeWithNonGitHubRemotePushes(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addBareRemote(t, repo, "upstream")
	cfg.Codebase.Remote = "upstream"
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.Merge = "auto"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModeLocal {
		t.Fatalf("DeliveryMode = %q", run.DeliveryMode)
	}
	if run.CodebaseRemote != "upstream" {
		t.Fatalf("CodebaseRemote = %q", run.CodebaseRemote)
	}
	if run.CodebaseProvider != "unsupported" {
		t.Fatalf("CodebaseProvider = %q", run.CodebaseProvider)
	}
	if len(run.CodebaseWarnings) == 0 || !strings.Contains(strings.Join(run.CodebaseWarnings, "\n"), "não suportado") {
		t.Fatalf("CodebaseWarnings = %v", run.CodebaseWarnings)
	}
	if run.Delivery == nil || run.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	if run.Delivery.Provider != "unsupported" {
		t.Fatalf("Delivery.Provider = %q", run.Delivery.Provider)
	}
	localHead := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	remoteSHA, err := worktreeRemoteSHA(t, repo, "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteSHA) != localHead {
		t.Fatalf("main remoto = %q, esperado %q", remoteSHA, localHead)
	}
	found := false
	for _, event := range readCIFixEvents(t, cfg.Root, res.RunID) {
		if event["name"] == "delivery.local_merged" && event["pushed"] == true {
			found = true
		}
	}
	if !found {
		t.Fatal("evento delivery.local_merged pushed=true ausente")
	}
}

func TestLocalPushFailureNonGitHubRemoteKeepsTaskPending(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addRejectingRemote(t, repo, "upstream")
	cfg.Codebase.Remote = "upstream"
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.Merge = "auto"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if res.Status != "paused" {
		t.Fatalf("status = %q", res.Status)
	}
	for _, want := range []string{"push de main", `remote "upstream"`, "task não foi concluída"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Delivery == nil || run.Delivery.Status != "push_failed" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	if run.Delivery.Provider != "unsupported" {
		t.Fatalf("Delivery.Provider = %q", run.Delivery.Provider)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "done", "001.md")); !os.IsNotExist(err) {
		t.Fatalf("task não deveria ir para done sem push: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "001.md")); err != nil {
		t.Fatalf("task deveria continuar no inbox: %v", err)
	}
}

func worktreeRemoteSHA(t *testing.T, repo, remote, branch string) (string, error) {
	t.Helper()
	out, err := runGitTestErr(repo, "ls-remote", remote, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}

func canonicalTestPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", path, err)
	}
	return resolved
}
