package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/telemetry"
)

// advanceBareRemote avança a branch no remote bare via segundo clone e devolve
// o SHA antigo (ref de rastreamento do repo principal) e o novo SHA.
func advanceBareRemote(t *testing.T, repo, remote, branch string) (string, string) {
	t.Helper()
	oldSHA := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "refs/remotes/"+remote+"/"+branch))
	url := strings.TrimSpace(runTestGit(t, repo, "remote", "get-url", remote))
	clone := filepath.Join(t.TempDir(), "advance")
	runTestGit(t, t.TempDir(), "clone", "--branch", branch, url, clone)
	runTestGit(t, clone, "config", "user.email", "test@example.com")
	runTestGit(t, clone, "config", "user.name", "Test")
	writeTestFile(t, filepath.Join(clone, "remote-advance.txt"), "advanced\n")
	runTestGit(t, clone, "add", "-A")
	runTestGit(t, clone, "commit", "-m", "advance remote base")
	runTestGit(t, clone, "push", "origin", branch)
	newSHA := strings.TrimSpace(runTestGit(t, clone, "rev-parse", "HEAD"))
	return oldSHA, newSHA
}

func findBaseFetchEvent(t *testing.T, root, runID, name string) map[string]any {
	t.Helper()
	for _, event := range readCIFixEvents(t, root, runID) {
		if event["name"] == name {
			return event
		}
	}
	return nil
}

func hasBaseFetchEvent(t *testing.T, root, runID, name string) bool {
	t.Helper()
	for _, event := range readCIFixEvents(t, root, runID) {
		if eventName, _ := event["name"].(string); eventName == name {
			return true
		}
	}
	return false
}

func TestRunFetchesRemoteBaseBeforeWorktree(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: true\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addBareRemote(t, repo, "upstream")
	cfg.Codebase.Remote = "upstream"
	cfg.Delivery.Mode = DeliveryModeLocal
	oldSHA, newSHA := advanceBareRemote(t, repo, "upstream", "main")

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
	if run.BaseCommit != newSHA {
		t.Fatalf("BaseCommit = %q, esperado %q", run.BaseCommit, newSHA)
	}
	if run.BaseBranch != "main" {
		t.Fatalf("BaseBranch = %q", run.BaseBranch)
	}
	if data, err := os.ReadFile(filepath.Join(run.Worktree, "remote-advance.txt")); err != nil {
		t.Fatalf("worktree não partiu do commit novo: %v", err)
	} else if !strings.Contains(string(data), "advanced") {
		t.Fatalf("conteúdo inesperado: %q", data)
	}

	event := findBaseFetchEvent(t, cfg.Root, res.RunID, "base.fetched")
	if event == nil {
		t.Fatal("evento base.fetched ausente")
	}
	if event["base_ref"] != "refs/remotes/upstream/main" {
		t.Fatalf("base_ref = %v", event["base_ref"])
	}
	if event["from"] != oldSHA {
		t.Fatalf("from = %v, esperado %q", event["from"], oldSHA)
	}
	if event["to"] != newSHA {
		t.Fatalf("to = %v, esperado %q", event["to"], newSHA)
	}
	if event["to"] != run.BaseCommit {
		t.Fatalf("to = %v, BaseCommit = %q", event["to"], run.BaseCommit)
	}
	if hasBaseFetchEvent(t, cfg.Root, res.RunID, "base.fetch.failed") {
		t.Fatal("evento base.fetch.failed inesperado")
	}
}

func TestRunFetchFailureFallsBackAndEmitsEvent(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: true\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addBareRemote(t, repo, "upstream")
	cfg.Codebase.Remote = "upstream"
	cfg.Delivery.Mode = DeliveryModeLocal
	oldSHA := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "refs/remotes/upstream/main"))
	runTestGit(t, repo, "remote", "set-url", "upstream", filepath.Join(t.TempDir(), "missing.git"))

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
	if run.Status != "paused" {
		t.Fatalf("status = %q, esperado paused", run.Status)
	}
	if run.Network != nil {
		t.Fatalf("Network = %+v; fetch da base não deve criar estado de rede", run.Network)
	}
	if run.BaseCommit != oldSHA {
		t.Fatalf("BaseCommit = %q, esperado %q", run.BaseCommit, oldSHA)
	}

	event := findBaseFetchEvent(t, cfg.Root, res.RunID, "base.fetch.failed")
	if event == nil {
		t.Fatal("evento base.fetch.failed ausente")
	}
	if event["remote"] != "upstream" {
		t.Fatalf("remote = %v", event["remote"])
	}
	if event["branch"] != "main" {
		t.Fatalf("branch = %v", event["branch"])
	}
	if message, _ := event["error"].(string); strings.TrimSpace(message) == "" {
		t.Fatalf("error vazio: %v", event)
	}
	if event["commit"] != run.BaseCommit {
		t.Fatalf("commit = %v, BaseCommit = %q", event["commit"], run.BaseCommit)
	}
	if event["base_ref"] != "refs/remotes/upstream/main" {
		t.Fatalf("base_ref = %v", event["base_ref"])
	}
	if hasBaseFetchEvent(t, cfg.Root, res.RunID, "base.fetched") {
		t.Fatal("evento base.fetched inesperado")
	}
}

func TestRunWithoutRemoteDoesNotFetchBase(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: true\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Mode = DeliveryModeLocal
	localSHA := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))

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
	if run.BaseCommit != localSHA {
		t.Fatalf("BaseCommit = %q, esperado %q", run.BaseCommit, localSHA)
	}
	if run.CodebaseRemote != "" {
		t.Fatalf("CodebaseRemote = %q", run.CodebaseRemote)
	}
	for _, event := range readCIFixEvents(t, cfg.Root, res.RunID) {
		if name, _ := event["name"].(string); strings.HasPrefix(name, "base.fetch.") {
			t.Fatalf("evento inesperado sem remote: %s", name)
		}
	}
}

func TestParallelRunsFetchBaseWithoutLockConflict(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: true\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addBareRemote(t, repo, "upstream")
	cfg.Codebase.Remote = "upstream"
	cfg.Delivery.Mode = DeliveryModeLocal
	_, newSHA := advanceBareRemote(t, repo, "upstream", "main")

	type outcome struct {
		runID string
		res   *Result
		err   error
	}
	done := make(chan outcome, 2)
	for _, runID := range []string{"run-par-1", "run-par-2"} {
		go func(runID string) {
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()
			res, err := p.Run(context.Background(), task, ref, "", Options{RunID: runID})
			done <- outcome{runID: runID, res: res, err: err}
		}(runID)
	}

	outcomes := make([]outcome, 0, 2)
	for i := 0; i < 2; i++ {
		outcomes = append(outcomes, <-done)
	}
	for _, got := range outcomes {
		if !errors.Is(got.err, ErrPaused) {
			t.Fatalf("run %s: Run = %+v, %v; esperado pausa no gate", got.runID, got.res, got.err)
		}
		if got.res == nil {
			t.Fatalf("run %s: resultado nil", got.runID)
		}
		run, err := LoadRun(cfg, got.runID)
		if err != nil {
			t.Fatal(err)
		}
		if run.BaseCommit != newSHA {
			t.Fatalf("run %s: BaseCommit = %q, esperado %q", got.runID, run.BaseCommit, newSHA)
		}
		event := findBaseFetchEvent(t, cfg.Root, got.runID, "base.fetched")
		if event == nil {
			t.Fatalf("run %s: evento base.fetched ausente", got.runID)
		}
		if event["to"] != newSHA {
			t.Fatalf("run %s: to = %v, esperado %q", got.runID, event["to"], newSHA)
		}
		if hasBaseFetchEvent(t, cfg.Root, got.runID, "base.fetch.failed") {
			t.Fatalf("run %s: evento base.fetch.failed inesperado", got.runID)
		}
	}
}
