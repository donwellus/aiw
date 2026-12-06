package daemonstart

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/worktree"
)

func testConfig() *config.Config {
	return &config.Config{
		Root:          "/tmp/bt-dualboot",
		Path:          "/tmp/bt-dualboot/.aiw/config.yaml",
		DefaultSource: "github",
		Defaults:      config.Defaults{Workers: 2, ControlWorkers: 1},
		Sources: map[string]config.SourceConfig{
			"github": {Driver: "github", Repo: "owner/repo"},
			"folder": {Driver: "folder", Path: "./tasks"},
		},
	}
}

func TestBuildSpecRejectsAIWWorktree(t *testing.T) {
	repo := t.TempDir()
	runGitTest(t, repo, "init", "-b", "main")
	runGitTest(t, repo, "config", "user.email", "test@example.com")
	runGitTest(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "-A")
	runGitTest(t, repo, "commit", "-m", "initial")
	wt, err := worktree.Create(context.Background(), repo, filepath.Join(repo, ".aiw"), "run-daemon")
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.Root = wt.Path
	cfg.Path = filepath.Join(wt.Path, ".aiw", "config.yaml")
	_, err = buildSpec(cfg, Options{})
	if err == nil || !strings.Contains(err.Error(), "worktree AIW") {
		t.Fatalf("err = %v", err)
	}
}

func runGitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
}

func TestBuildSpecDefault(t *testing.T) {
	cfg := testConfig()
	spec, err := buildSpec(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(spec.Args, " ")
	for _, want := range []string{
		"--root /tmp/bt-dualboot",
		"--config /tmp/bt-dualboot/.aiw/config.yaml",
		"daemon --workers 2 --control-workers 1 --interval 1m0s --source github",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args sem %q: %v", want, spec.Args)
		}
	}
}

func TestBuildSpecOptions(t *testing.T) {
	cfg := testConfig()
	spec, err := buildSpec(cfg, Options{
		Workers:        3,
		ControlWorkers: 4,
		Interval:       90 * time.Second,
		Source:         "github",
		Repo:           "/tmp/bt-dualboot",
		Engine:         "opencode",
		BudgetUSD:      3.5,
		MaxTasks:       5,
		AutoApprove:    true,
		NoWriteBack:    true,
		Force:          true,
		StatusAddr:     "127.0.0.1:8788",
		WebhookAddr:    "127.0.0.1:8789",
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(spec.Args, " ")
	for _, want := range []string{
		"--workers 3",
		"--control-workers 4",
		"--interval 1m30s",
		"--source github",
		"--repo /tmp/bt-dualboot",
		"--engine opencode",
		"--budget 3.5",
		"--max-tasks 5",
		"--auto",
		"--no-write-back",
		"--force",
		"--status-addr 127.0.0.1:8788",
		"--webhook-addr 127.0.0.1:8789",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args sem %q: %v", want, spec.Args)
		}
	}
}

func TestBuildSpecRejectsWebhookForFolder(t *testing.T) {
	cfg := testConfig()
	if _, err := buildSpec(cfg, Options{Source: "folder", WebhookAddr: "127.0.0.1:8789"}); err == nil {
		t.Fatal("webhook em folder deveria falhar")
	}
}

func TestBuildSpecControlWorkersValidates(t *testing.T) {
	cfg := testConfig()
	cfg.Defaults.ControlWorkers = 0
	if _, err := buildSpec(cfg, Options{}); err == nil || !strings.Contains(err.Error(), "--control-workers precisa ser >= 1") {
		t.Fatalf("err = %v", err)
	}
	cfg.Defaults.ControlWorkers = 2
	spec, err := buildSpec(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(spec.Args, " "), "--control-workers 2") {
		t.Fatalf("args sem control-workers: %v", spec.Args)
	}
}
